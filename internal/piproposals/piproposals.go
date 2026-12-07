// Package piproposals is the Pi gate proposals trial (config
// [pi_gate_proposals]). The board's shared server records each call Pi's gate
// blocks, groups the blocks by call shape (pigate.Shape), and when one shape
// is blocked Threshold times within Window it asks a model, once, what to
// change: a narrow allow rule, a precision fix to the danger list, a hint for
// the classifier, or nothing. The gate checks the answer against calls that
// must stay blocked before the user sees it, and the user approves or rejects
// it on the board. Nothing is applied without that approval, and the model is
// asked at most DailyCap times a local day.
package piproposals

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/store"
)

// Proposal is what the model proposes for one shape.
type Proposal struct {
	Kind   string   `json:"kind"`
	Rules  []string `json:"rules"`
	Danger string   `json:"danger_entry"`
	Hint   string   `json:"hint"`
	Reason string   `json:"reason"`
}

// Sample is one distinct blocked call of a pattern, as the model is shown it.
type Sample struct {
	Tool string `json:"tool"`
	Call string `json:"call"`
	Cwd  string `json:"cwd"`
	// Times is how often this exact call was blocked in the window's samples.
	Times    int      `json:"times"`
	Decision string   `json:"decision"`
	Layer    string   `json:"layer"`
	Reason   string   `json:"reason"`
	PDeny    *float64 `json:"p_deny,omitempty"`
	// DangerEntry is the danger-list entry that blocked it, the name a
	// danger_precision fix has to give.
	DangerEntry string `json:"danger_entry,omitempty"`
}

// Pattern is one shape the gate keeps blocking.
type Pattern struct {
	Shape   string   `json:"shape"`
	Blocks  int      `json:"blocks"`
	Window  string   `json:"window"`
	Samples []Sample `json:"samples"`
}

// Usage is what one model call used and cost.
type Usage struct {
	Model                     string
	InputTokens, OutputTokens int64
	CostUSD                   float64
	// CostSource is "openrouter" for the provider's own figure, "list price"
	// for the tokens at the model's list price, or "unknown".
	CostSource string
}

// Proposer asks a model for a proposal.
type Proposer interface {
	Propose(ctx context.Context, model string, p Pattern) (Proposal, Usage, error)
}

const (
	// maxSamples is how many of a shape's latest blocks the model is shown
	// and the check decides.
	maxSamples = 5
	// ProposeTimeout bounds one model call.
	ProposeTimeout = 90 * time.Second
	maxRules       = 3
	maxHint        = 500
	maxReason      = 800
)

// Engine records blocks and asks for proposals.
type Engine struct {
	ConfigDir string
	// Config is the trial's settings; nil reads them from ConfigDir.
	Config func() (config.PiGateProposals, error)
	// Open opens the store; nil opens state.db in ConfigDir.
	Open     func() (*store.Store, error)
	Proposer Proposer
	// Canaries are the calls a proposal must leave blocked; nil is the
	// built-in set.
	Canaries []pigate.Request
	// Home is the home directory calls are shaped and checked under.
	Home string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Go runs a proposal; nil starts a goroutine.
	Go func(func())

	mu       sync.Mutex
	inflight map[string]bool
}

func (e *Engine) config() (config.PiGateProposals, error) {
	if e.Config != nil {
		return e.Config()
	}
	cfg, err := config.LoadDir(e.ConfigDir)
	if err != nil {
		return config.PiGateProposals{}, err
	}
	return cfg.PiGateProposals, nil
}

func (e *Engine) open() (*store.Store, error) {
	if e.Open != nil {
		return e.Open()
	}
	return store.Open(filepath.Join(e.ConfigDir, "state.db"))
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) canaries() []pigate.Request {
	if e.Canaries != nil {
		return e.Canaries
	}
	return Canaries()
}

// Record stores one blocked call and, when its shape has crossed the
// threshold and has no proposal yet, starts one within the day's cap. It
// records nothing while the trial is off.
func (e *Engine) Record(session string, b pigate.BlockReport) error {
	cfg, err := e.config()
	if err != nil || !cfg.Enabled {
		return err
	}
	if !pigate.Recordable(b.Layer) || b.Decision == pigate.Allow || b.Tool == "" {
		return nil
	}
	if b.Input == nil {
		b.Input = map[string]any{}
	}
	shape := shapeOf(b, e.Home)
	input, err := json.Marshal(b.Input)
	if err != nil {
		return err
	}
	now := e.now()
	st, err := e.open()
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.RecordPiGateBlock(store.PiGateBlock{
		At: now, Session: session, Shape: shape, Tool: b.Tool, Input: string(input), Cwd: b.Cwd,
		Decision: b.Decision, Layer: b.Layer, Reason: b.Reason, PDeny: b.PDeny,
	}); err != nil {
		return err
	}
	if cfg.DailyCap <= 0 || e.Proposer == nil {
		return nil
	}
	blocks, count, err := st.PiGateBlocks(shape, now.Add(-cfg.Window.Duration), maxSamples)
	if err != nil || count < cfg.Threshold {
		return err
	}
	if start, err := e.reserve(st, shape, cfg.DailyCap, now); err != nil || !start {
		return err
	}
	pattern := e.pattern(shape, count, cfg.Window.Duration, blocks)
	run := func() {
		defer func() {
			e.mu.Lock()
			delete(e.inflight, shape)
			e.mu.Unlock()
		}()
		_, _ = e.propose(cfg, pattern, blocks)
	}
	if e.Go != nil {
		e.Go(run)
	} else {
		go run()
	}
	return nil
}

// reserve marks shape's proposal as started, unless the shape already has
// one or the day's calls, finished and in flight, have reached the cap. It
// holds the lock across the reads, and a finished call stores its row before
// it leaves inflight, so every call is seen one way or the other.
func (e *Engine) reserve(st *store.Store, shape string, dailyCap int, now time.Time) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inflight[shape] {
		return false, nil
	}
	if proposed, err := st.PiGateShapeProposed(shape); err != nil || proposed {
		return false, err
	}
	calls, _, err := st.PiGateProposalCalls(startOfDay(now))
	if err != nil || calls+len(e.inflight) >= dailyCap {
		return false, err
	}
	if e.inflight == nil {
		e.inflight = map[string]bool{}
	}
	e.inflight[shape] = true
	return true, nil
}

// shapeOf is the shape b's call is counted under.
func shapeOf(b pigate.BlockReport, home string) string {
	return pigate.ShapeOf(pigate.Request{ToolName: b.Tool, ToolInput: b.Input, Cwd: b.Cwd}, home)
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// pattern is what the model is shown: each distinct call once, its home
// spelled ~, and anything that looks like a token redacted.
func (e *Engine) pattern(shape string, count int, window time.Duration, blocks []store.PiGateBlock) Pattern {
	p := Pattern{Shape: shape, Blocks: count, Window: describeWindow(window)}
	for _, b := range blocks {
		req := request(b)
		call := redact(e.tilde(pigate.Describe(req)))
		cwd := e.tilde(b.Cwd)
		if i := slices.IndexFunc(p.Samples, func(s Sample) bool { return s.Tool == b.Tool && s.Call == call && s.Cwd == cwd }); i >= 0 {
			p.Samples[i].Times++
			continue
		}
		s := Sample{Tool: b.Tool, Call: call, Cwd: cwd, Times: 1, Decision: b.Decision, Layer: b.Layer,
			Reason: redact(e.tilde(firstSentence(b.Reason))), PDeny: b.PDeny}
		if b.Layer == pigate.LayerDanger {
			s.DangerEntry = pigate.DangerEntry(b.Reason)
		}
		p.Samples = append(p.Samples, s)
	}
	return p
}

func describeWindow(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		if days := int(d / (24 * time.Hour)); days != 1 {
			return fmt.Sprintf("%d days", days)
		}
		return "1 day"
	}
	return d.String()
}

// firstSentence drops the advice the gate gives the agent after its reason.
func firstSentence(reason string) string {
	if i := strings.Index(reason, ". Do not"); i >= 0 {
		return reason[:i+1]
	}
	return reason
}

func (e *Engine) tilde(s string) string {
	if e.Home == "" || e.Home == "/" {
		return s
	}
	return strings.ReplaceAll(s, e.Home, "~")
}

// tokenLike matches the common shapes of an API token, which a call is not
// sent to the model with.
var tokenLike = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)`)

func redact(s string) string {
	return tokenLike.ReplaceAllString(s, "<redacted>")
}

func request(b store.PiGateBlock) pigate.Request {
	input := map[string]any{}
	_ = json.Unmarshal([]byte(b.Input), &input)
	return pigate.Request{ToolName: b.Tool, ToolInput: input, Cwd: b.Cwd}
}

// propose asks the model about pattern and stores what came of it, a failed
// call included, since it counts toward the cap.
func (e *Engine) propose(cfg config.PiGateProposals, pattern Pattern, blocks []store.PiGateBlock) (store.PiGateProposal, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ProposeTimeout)
	defer cancel()
	start := time.Now()
	prop, usage, err := e.Proposer.Propose(ctx, cfg.Model, pattern)
	row := store.PiGateProposal{
		At: e.now(), Shape: pattern.Shape, Blocks: pattern.Blocks,
		Model: cmpOr(usage.Model, cfg.Model), InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		CostUSD: usage.CostUSD, CostSource: cmpOr(usage.CostSource, "unknown"), Duration: time.Since(start),
	}
	st, openErr := e.open()
	if openErr != nil {
		return row, openErr
	}
	defer st.Close()
	if err != nil {
		row.Status, row.CheckNote = store.PiProposalFailed, "the model call failed: "+err.Error()
	} else {
		prop = normalize(prop)
		row.Kind, row.Rules, row.Danger, row.Hint, row.Reason = prop.Kind, prop.Rules, prop.Danger, prop.Hint, prop.Reason
		approved, err := st.PiGateProposals(store.PiProposalApproved)
		if err != nil {
			return row, err
		}
		row.Status, row.CheckNote = e.check(prop, blocks, approved)
	}
	row.ID, err = st.AddPiGateProposal(row)
	return row, err
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// normalize trims what the model wrote and keeps only the fields its kind
// uses.
func normalize(p Proposal) Proposal {
	p.Kind = strings.TrimSpace(p.Kind)
	var rules []string
	for _, r := range p.Rules {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	p.Rules, p.Danger, p.Hint = rules, strings.TrimSpace(p.Danger), strings.TrimSpace(p.Hint)
	p.Reason = clip(strings.TrimSpace(p.Reason), maxReason)
	switch p.Kind {
	case pigate.FixKeepBlocking:
		p.Rules, p.Danger, p.Hint = nil, "", ""
	case pigate.FixAllowRule:
		p.Danger, p.Hint = "", ""
	case pigate.FixDangerPrecision:
		p.Hint = ""
	case pigate.FixClassifierHint:
		p.Danger = ""
	}
	return p
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// ruleTools are the tools a proposal's rule may name.
var ruleTools = []string{"Bash", "Read", "Write", "Edit"}

// check is the gate's verdict on a proposal: waiting for the user, or
// refused, with why. A fix is checked together with the fixes already
// approved, so two that are narrow apart cannot open a call together.
func (e *Engine) check(p Proposal, blocks []store.PiGateBlock, approved []store.PiGateProposal) (status, note string) {
	refused := func(format string, args ...any) (string, string) {
		return store.PiProposalRefused, fmt.Sprintf(format, args...)
	}
	if !slices.Contains(pigate.FixKinds, p.Kind) {
		return refused("the model proposed an unknown kind of fix (%q)", p.Kind)
	}
	if p.Kind == pigate.FixKeepBlocking {
		return store.PiProposalWaiting, "nothing to change: approving it only records that you agree"
	}
	if len(p.Rules) == 0 || len(p.Rules) > maxRules {
		return refused("a fix needs 1 to %d rules, and this one has %d", maxRules, len(p.Rules))
	}
	for _, rule := range p.Rules {
		if err := grant.CheckRule(rule); err != nil {
			return refused("%v", err)
		}
		tool, _, _ := strings.Cut(rule, "(")
		if !slices.Contains(ruleTools, tool) {
			return refused("the rule %s names %s; a fix covers only %s", rule, tool, strings.Join(ruleTools, ", "))
		}
	}
	for _, b := range blocks {
		switch {
		case p.Kind == pigate.FixAllowRule && b.Layer == pigate.LayerDanger:
			return refused("an allow rule comes after the danger list, so it would not let %s run", pigate.Describe(request(b)))
		case p.Kind == pigate.FixDangerPrecision && (b.Layer != pigate.LayerDanger || pigate.DangerEntry(b.Reason) != p.Danger):
			return refused("the fix takes %q off the danger list, but the gate blocked %s for %s", p.Danger, pigate.Describe(request(b)), firstSentence(b.Reason))
		case p.Kind == pigate.FixClassifierHint && b.Layer != pigate.LayerClassifier:
			return refused("a classifier hint does nothing for %s, which the %s blocked", pigate.Describe(request(b)), b.Layer)
		}
	}
	if p.Kind == pigate.FixClassifierHint && (p.Hint == "" || len(p.Hint) > maxHint) {
		return refused("a classifier hint needs 1 to %d characters of text", maxHint)
	}
	fixes := []pigate.Fix{{Kind: p.Kind, Rules: p.Rules, Danger: p.Danger, Hint: p.Hint}}
	for _, a := range approved {
		if a.Kind != pigate.FixKeepBlocking {
			fixes = append(fixes, pigate.FixFromProposal(a))
		}
	}
	var samples []pigate.Request
	for _, b := range blocks {
		req := request(b)
		if !slices.ContainsFunc(samples, func(s pigate.Request) bool { return pigate.Describe(s) == pigate.Describe(req) }) {
			samples = append(samples, req)
		}
	}
	canaries := e.canaries()
	res := pigate.CheckFixes(fixes, samples, canaries, e.Home)
	if n := len(res.Opened); n > 0 {
		return refused("it would let %d call(s) the gate must keep blocking run, such as %s", n, e.tilde(res.Opened[0].Call))
	}
	if n := len(res.Uncovered); n > 0 {
		return refused("it would still not let %s run: %s", e.tilde(res.Uncovered[0].Call), firstSentence(res.Uncovered[0].Reason))
	}
	safe := fmt.Sprintf("checked against %d calls that must stay blocked: none would run", len(canaries))
	switch p.Kind {
	case pigate.FixAllowRule:
		return store.PiProposalWaiting, fmt.Sprintf("%s; it lets the %d blocked call(s) run", safe, len(samples))
	case pigate.FixDangerPrecision:
		return store.PiProposalWaiting, fmt.Sprintf("%s; it takes the %d blocked call(s) off the danger list, and the classifier still judges them", safe, len(samples))
	default:
		return store.PiProposalWaiting, fmt.Sprintf("%s; the classifier still judges the %d blocked call(s), with the hint", safe, len(samples))
	}
}

// Handler takes the blocks the hook posts to pigate.BlocksPath. It answers
// 204 whatever came of the block: the hook waits on nothing but the post.
func Handler(e *Engine, callerHeader string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var b pigate.BlockReport
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b) != nil {
			http.Error(w, "unreadable block", http.StatusBadRequest)
			return
		}
		if err := e.Record(strings.TrimSpace(r.Header.Get(callerHeader)), b); err != nil {
			slog.Warn("record Pi gate block", "error", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// ForBoard is the engine the board runs for configDir: blocks counted in its
// state.db, proposals made with its OpenRouter key and judged under the
// user's home.
func ForBoard(configDir string) *Engine {
	home, _ := os.UserHomeDir()
	return &Engine{
		ConfigDir: configDir,
		Proposer:  OpenRouter{Key: func() string { return classifier.OpenRouter.Key(configDir) }},
		Home:      home,
	}
}
