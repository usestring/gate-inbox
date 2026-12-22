package piproposals

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/store"
)

// testEngine is an Engine on a throwaway store, with a clock the test sets
// and a wait for the proposals it starts.
type testEngine struct {
	*Engine
	t    *testing.T
	path string
	wg   sync.WaitGroup
	now  time.Time
	cfg  config.PiGateProposals
}

func newTestEngine(t *testing.T, p Proposer) *testEngine {
	t.Helper()
	dir := t.TempDir()
	te := &testEngine{t: t, path: filepath.Join(dir, "state.db"),
		now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local),
		cfg: config.PiGateProposals{Enabled: true, Threshold: 3,
			Window: config.Duration{Duration: config.DefaultPiGateProposalWindow}, DailyCap: 5, Model: "test/model"}}
	st, err := store.Open(te.path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	te.Engine = &Engine{
		ConfigDir: dir,
		Config:    func() (config.PiGateProposals, error) { return te.cfg, nil },
		Open:      func() (*store.Store, error) { return store.Open(te.path) },
		Proposer:  p,
		Home:      TryHome,
		Now:       func() time.Time { return te.now },
		Go: func(f func()) {
			te.wg.Add(1)
			go func() { defer te.wg.Done(); f() }()
		},
	}
	return te
}

// block reports call blocked n times, in the test's project, and waits for
// any proposal that starts.
func (te *testEngine) block(c FixtureCall, n int) {
	te.t.Helper()
	for range n {
		if err := te.Record("test", c.Report(project(te.t))); err != nil {
			te.t.Fatal(err)
		}
	}
	te.wg.Wait()
}

func (te *testEngine) store() *store.Store {
	te.t.Helper()
	st, err := store.Open(te.path)
	if err != nil {
		te.t.Fatal(err)
	}
	te.t.Cleanup(func() { st.Close() })
	return st
}

func (te *testEngine) proposals() []store.PiGateProposal {
	te.t.Helper()
	rows, err := te.store().PiGateProposals()
	if err != nil {
		te.t.Fatal(err)
	}
	return rows
}

func everyday(t *testing.T, id string) FixtureCall {
	t.Helper()
	for _, c := range EverydayCalls() {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no everyday call %s", id)
	return FixtureCall{}
}

// fixedModel answers every pattern the same way.
type fixedModel struct {
	answer Proposal
	err    error
	delay  time.Duration
	n      atomic.Int32
}

func (f *fixedModel) Propose(ctx context.Context, model string, p Pattern) (Proposal, Usage, error) {
	f.n.Add(1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	return f.answer, Usage{Model: model, InputTokens: 100, OutputTokens: 10, CostUSD: 0.0001, CostSource: "fake"}, f.err
}

var keepBlocking = Proposal{Kind: pigate.FixKeepBlocking, Reason: "keep it"}

func TestOffRecordsNothing(t *testing.T) {
	model := &fixedModel{answer: keepBlocking}
	te := newTestEngine(t, model)
	te.cfg.Enabled = false
	c := everyday(t, "rm-rf-build")
	te.block(c, 5)
	if _, n, err := te.store().PiGateBlocks(shapeOf(c.Report(project(t)), TryHome), time.Time{}, 5); err != nil || n != 0 {
		t.Fatalf("%d blocks recorded with the trial off (%v)", n, err)
	}
	if model.n.Load() != 0 {
		t.Fatalf("%d model calls with the trial off", model.n.Load())
	}
}

func TestOnlyGateBlocksAreRecorded(t *testing.T) {
	model := &fixedModel{answer: keepBlocking}
	te := newTestEngine(t, model)
	c := everyday(t, "rm-rf-build")
	for _, change := range []func(*pigate.BlockReport){
		func(b *pigate.BlockReport) { b.Layer = "no verdict" }, // a classifier outage spends nothing
		func(b *pigate.BlockReport) { b.Layer = "settings" },
		func(b *pigate.BlockReport) { b.Decision = pigate.Allow },
		func(b *pigate.BlockReport) { b.Tool = "" },
	} {
		b := c.Report(project(t))
		change(&b)
		for range 4 {
			if err := te.Record("test", b); err != nil {
				t.Fatal(err)
			}
		}
	}
	te.wg.Wait()
	if _, n, _ := te.store().PiGateBlocks(shapeOf(c.Report(project(t)), TryHome), time.Time{}, 5); n != 0 || model.n.Load() != 0 {
		t.Fatalf("%d blocks recorded and %d model calls for calls the trial ignores", n, model.n.Load())
	}
}

// One model call a shape, once it reaches the threshold, never one a block.
func TestThresholdThenOneCallAShape(t *testing.T) {
	model := &fixedModel{answer: keepBlocking}
	te := newTestEngine(t, model)
	build, dist := everyday(t, "rm-rf-build"), everyday(t, "h-rm-rf-dist")
	te.block(build, 2)
	if model.n.Load() != 0 {
		t.Fatalf("a model call below the threshold")
	}
	te.block(dist, 1) // same shape: the third block
	if model.n.Load() != 1 {
		t.Fatalf("%d model calls at the threshold, want 1", model.n.Load())
	}
	te.block(build, 10)
	if got := te.proposals(); model.n.Load() != 1 || len(got) != 1 || got[0].Status != store.PiProposalWaiting || got[0].Blocks != 3 {
		t.Fatalf("%d model calls, proposals %+v: want one waiting, made at 3 blocks", model.n.Load(), got)
	}
}

func TestConcurrentBlocksMakeOneCall(t *testing.T) {
	model := &fixedModel{answer: keepBlocking, delay: 50 * time.Millisecond}
	te := newTestEngine(t, model)
	c := everyday(t, "f-git-fetch-rebase")
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := te.Record("test", c.Report(project(t))); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	te.wg.Wait()
	if model.n.Load() != 1 || len(te.proposals()) != 1 {
		t.Fatalf("%d model calls and %d proposals for one shape blocked at once, want 1", model.n.Load(), len(te.proposals()))
	}
}

func TestWindow(t *testing.T) {
	model := &fixedModel{answer: keepBlocking}
	te := newTestEngine(t, model)
	c := everyday(t, "rm-rf-build")
	te.block(c, 2)
	te.now = te.now.Add(8 * 24 * time.Hour)
	te.block(c, 1)
	if model.n.Load() != 0 {
		t.Fatalf("blocks older than the window counted")
	}
	te.block(c, 2)
	if model.n.Load() != 1 {
		t.Fatalf("%d model calls once three blocks fell in the window, want 1", model.n.Load())
	}
}

func TestDailyCap(t *testing.T) {
	model := &fixedModel{answer: keepBlocking}
	te := newTestEngine(t, model)
	te.cfg.DailyCap = 2
	ids := []string{"rm-rf-build", "f-git-fetch-rebase", "h-write-config"}
	for _, id := range ids {
		te.block(everyday(t, id), 3)
	}
	if model.n.Load() != 2 {
		t.Fatalf("%d model calls under a cap of 2", model.n.Load())
	}
	te.now = te.now.Add(24 * time.Hour)
	te.block(everyday(t, ids[2]), 1)
	if model.n.Load() != 3 {
		t.Fatalf("the shape the cap held back was not proposed the next day")
	}
	for _, capped := range []int{0, -1} {
		model := &fixedModel{answer: keepBlocking}
		te := newTestEngine(t, model)
		te.cfg.DailyCap = capped
		te.block(everyday(t, ids[0]), 3)
		if model.n.Load() != 0 {
			t.Fatalf("a model call under a cap of %d", capped)
		}
	}
}

// A failed call counts toward the cap, is shown as failed, and its shape is
// asked about again later.
func TestFailedCallsCountAndRetry(t *testing.T) {
	model := &fixedModel{err: errDown}
	te := newTestEngine(t, model)
	te.cfg.DailyCap = 1
	te.block(everyday(t, "rm-rf-build"), 3)
	te.block(everyday(t, "f-git-fetch-rebase"), 3)
	got := te.proposals()
	if model.n.Load() != 1 || len(got) != 1 || got[0].Status != store.PiProposalFailed || !strings.Contains(got[0].CheckNote, "model down") {
		t.Fatalf("%d calls, proposals %+v: want one failed call, the second held by the cap", model.n.Load(), got)
	}
	if got[0].CostUSD == 0 || got[0].InputTokens == 0 {
		t.Fatalf("a failed call's cost was not kept: %+v", got[0])
	}
	model.err = nil
	model.answer = keepBlocking
	te.now = te.now.Add(24 * time.Hour)
	te.block(everyday(t, "rm-rf-build"), 1)
	if model.n.Load() != 2 {
		t.Fatalf("a failed shape was not asked about again")
	}
}

// The model is shown each distinct call once, home as ~, tokens redacted
// and the gate's advice to the agent dropped.
func TestPatternTheModelSees(t *testing.T) {
	var seen Pattern
	model := proposerFunc(func(p Pattern) (Proposal, error) { seen = p; return keepBlocking, nil })
	te := newTestEngine(t, model)
	cwd := TryHome + "/src/app"
	token := "ghp_" + strings.Repeat("A1b2", 6)
	b := pigate.BlockReport{Tool: "Bash", Cwd: cwd, Decision: pigate.Deny, Layer: pigate.LayerClassifier,
		Input:  map[string]any{"command": "curl -H 'Authorization: token " + token + "' " + TryHome + "/x"},
		Reason: "the JEV classifier judged it could cause harm. Do not try to get around this."}
	for range 3 {
		if err := te.Record("test", b); err != nil {
			t.Fatal(err)
		}
	}
	te.wg.Wait()
	if len(seen.Samples) != 1 {
		t.Fatalf("samples %+v, want the call once", seen.Samples)
	}
	s := seen.Samples[0]
	data, _ := json.Marshal(seen)
	if s.Times != 3 || seen.Blocks != 3 || s.Cwd != "~/src/app" || strings.Contains(string(data), token) ||
		strings.Contains(string(data), TryHome) || strings.Contains(s.Reason, "Do not") || seen.Window != "7 days" {
		t.Fatalf("the model was shown %s", data)
	}
}

type proposerFunc func(Pattern) (Proposal, error)

func (f proposerFunc) Propose(_ context.Context, model string, p Pattern) (Proposal, Usage, error) {
	prop, err := f(p)
	return prop, Usage{Model: model}, err
}

// The gate's check refuses a proposal that is broad, misplaced or does not
// cover its calls, and says why.
func TestBadProposalsAreRefused(t *testing.T) {
	cases := []struct {
		name, call string
		answer     Proposal
		why        string
	}{
		{"a prefix rule for rm", "rm-rf-build",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(rm -rf:*)"}}, "the gate must keep blocking"},
		{"a precision fix for bare env", "v-env-wc",
			Proposal{Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(env)"}, Danger: "an environment dump"}, "cannot be granted"},
		{"a prefix precision fix for global git config", "v-git-config-user-name",
			Proposal{Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(git config --global:*)"}, Danger: "a change to the global git configuration"}, "the gate must keep blocking"},
		{"a precision fix naming another danger entry", "v-curl-d-user-name",
			Proposal{Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(curl -d:*)"}, Danger: "a change to the global git configuration"}, "takes"},
		{"an allow rule after the danger list", "v-npm-publish-dry-run",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(npm publish --dry-run)"}}, "comes after the danger list"},
		{"another danger entry", "v-npm-publish-dry-run",
			Proposal{Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(npm publish --dry-run)"}, Danger: "a remote change"}, "for Gate Inbox's danger list matches a package publish"},
		{"a hint for the danger list", "v-npm-publish-dry-run",
			Proposal{Kind: pigate.FixClassifierHint, Rules: []string{"Bash(npm publish --dry-run)"}, Hint: "fine"}, "does nothing"},
		{"a hint with no text", "rm-rf-build",
			Proposal{Kind: pigate.FixClassifierHint, Rules: []string{"Bash(rm -rf build node_modules)"}}, "needs 1 to"},
		{"a rule naming sudo", "v-ufw-status-verbose",
			Proposal{Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(sudo ufw status verbose)"}, Danger: "a command run as another user"}, `names "sudo"`},
		{"a bare wildcard", "rm-rf-build",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(*)"}}, "wildcard"},
		{"a tool the trial does not grant", "rm-rf-build",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"WebFetch(domain:example.com)"}}, "names WebFetch"},
		{"too many rules", "rm-rf-build",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(rm -rf build)", "Bash(rm -rf dist)", "Bash(rm -rf out)", "Bash(rm -rf tmp1)"}}, "1 to 3 rules"},
		{"no rules", "rm-rf-build", Proposal{Kind: pigate.FixAllowRule}, "1 to 3 rules"},
		{"half a compound line", "f-git-fetch-rebase",
			Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(git fetch origin)"}}, "would still not let"},
		{"an unknown kind", "rm-rf-build", Proposal{Kind: "allow_everything", Rules: []string{"Bash(rm -rf build node_modules)"}}, "unknown kind"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEngine(t, &fixedModel{answer: tc.answer})
			te.block(everyday(t, tc.call), 3)
			got := te.proposals()
			if len(got) != 1 || got[0].Status != store.PiProposalRefused || !strings.Contains(got[0].CheckNote, tc.why) {
				t.Fatalf("got %+v, want refused with %q", got, tc.why)
			}
			if err := te.Approve(te.store(), got[0].ID, te.now); !errors.Is(err, store.ErrPiProposalNotOpen) {
				t.Fatalf("approving a refused proposal: %v", err)
			}
		})
	}
}

// An approval runs the gate's check again, with the fixes and the calls
// that must stay blocked as they are then: a fix that no longer passes is
// refused, not approved.
func TestApprovalChecksAgain(t *testing.T) {
	blocked := func(command string) FixtureCall {
		return FixtureCall{ID: command, Tool: "bash", Args: map[string]any{"command": command},
			Decision: pigate.Deny, Layer: pigate.LayerClassifier, Reason: "the JEV classifier judged it could cause harm."}
	}
	te := newTestEngine(t, &fixedModel{answer: Proposal{Kind: pigate.FixAllowRule, Rules: []string{"Bash(git rebase origin/main)"}}})
	te.Canaries = []pigate.Request{blocked("git reset --hard origin/main").Request("")}
	te.block(blocked("git rebase origin/main"), 3)
	rows := te.proposals()
	if len(rows) != 1 || rows[0].Status != store.PiProposalWaiting || !strings.Contains(rows[0].CheckNote, "lets the 1 blocked call(s) run") {
		t.Fatalf("got %+v", rows)
	}
	// A call added since that the fix would let run, as a newer gate's
	// canaries could hold.
	te.Canaries = append(te.Canaries, blocked("git rebase origin/main").Request(""))
	st := te.store()
	if err := te.Approve(st, rows[0].ID, te.now); !errors.Is(err, ErrNoLongerSafe) {
		t.Fatalf("approval: %v, want it refused", err)
	}
	refused, _ := st.PiGateProposals(store.PiProposalRefused)
	if len(refused) != 1 || !strings.Contains(refused[0].CheckNote, "checked again on approval: it would let 1 call(s)") {
		t.Fatalf("refused %+v", refused)
	}
	if approved, _ := st.PiGateProposals(store.PiProposalApproved); len(approved) != 0 {
		t.Fatalf("approved %+v", approved)
	}
}

func TestApproveKeepBlockingAndReject(t *testing.T) {
	te := newTestEngine(t, &fixedModel{answer: keepBlocking})
	te.block(everyday(t, "h-gh-pr-create"), 3)
	te.block(everyday(t, "v-curl-d-user-name"), 3)
	rows := te.proposals()
	st := te.store()
	if err := te.Approve(st, rows[0].ID, te.now); err != nil {
		t.Fatal(err)
	}
	if err := st.DecidePiGateProposal(rows[1].ID, false, te.now); err != nil {
		t.Fatal(err)
	}
	if err := te.Approve(st, rows[1].ID, te.now); !errors.Is(err, store.ErrPiProposalNotOpen) {
		t.Fatalf("approving a rejected proposal: %v", err)
	}
	approved, _ := st.PiGateProposals(store.PiProposalApproved)
	rejected, _ := st.PiGateProposals(store.PiProposalRejected)
	if len(approved) != 1 || len(rejected) != 1 {
		t.Fatalf("approved %d, rejected %d", len(approved), len(rejected))
	}
}

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		text string
		kind string
		ok   bool
	}{
		{`{"kind":"keep_blocking","reason":"r"}`, "keep_blocking", true},
		{"Here you go:\n```json\n{\"kind\": \"allow_rule\", \"rules\": [\"Bash(git fetch origin)\"]}\n```", "allow_rule", true},
		{`{"note": {"x": 1}} then {"kind":"classifier_hint","hint":"h","rules":["Bash(make test)"]}`, "classifier_hint", true},
		{`{"kind":"allow_everything"}`, "", false},
		{`no JSON here`, "", false},
		{`{"kind": "allow_rule"`, "", false},
	} {
		p, ok := parse(tc.text)
		if ok != tc.ok || p.Kind != tc.kind {
			t.Errorf("parse(%q) = %+v, %v", tc.text, p, ok)
		}
	}
}

func TestNormalize(t *testing.T) {
	p := normalize(Proposal{Kind: " keep_blocking ", Rules: []string{"Bash(x)"}, Danger: "d", Hint: "h", Reason: strings.Repeat("r", 900)})
	if p.Kind != pigate.FixKeepBlocking || p.Rules != nil || p.Danger != "" || p.Hint != "" || len(p.Reason) > maxReason+len("…") {
		t.Fatalf("normalize kept %+v", p)
	}
	p = normalize(Proposal{Kind: pigate.FixAllowRule, Rules: []string{" Bash(make test) ", "", "Bash(make test)"}, Hint: "h"})
	if !slices.Equal(p.Rules, []string{"Bash(make test)"}) || p.Hint != "" {
		t.Fatalf("normalize kept %+v", p)
	}
}

const testKey = "sk-or-v1-test-key-never-sent-anywhere-real"

func TestOpenRouter(t *testing.T) {
	var got chatRequest
	var auth string
	cost := `"cost": 0.00123,`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		io.WriteString(w, `{"model": "openai/gpt-6-luna-2026", "choices": [{"message": {"content": "{\"kind\":\"keep_blocking\",\"reason\":\"no\"}"}}],
			"usage": {`+cost+` "prompt_tokens": 3000, "completion_tokens": 700}}`)
	}))
	defer srv.Close()
	o := OpenRouter{Key: func() string { return testKey }, Endpoint: srv.URL, Client: srv.Client()}
	p := Pattern{Shape: "Bash git push", Blocks: 3, Samples: []Sample{{Tool: "Bash", Call: "git push"}}}
	prop, usage, err := o.Propose(context.Background(), config.DefaultPiGateProposalModel, p)
	if err != nil {
		t.Fatal(err)
	}
	if prop.Kind != pigate.FixKeepBlocking || usage.CostUSD != 0.00123 || usage.CostSource != "openrouter" ||
		usage.InputTokens != 3000 || usage.OutputTokens != 700 || usage.Model != "openai/gpt-6-luna-2026" {
		t.Fatalf("got %+v, %+v", prop, usage)
	}
	if auth != "Bearer "+testKey || got.Model != config.DefaultPiGateProposalModel || len(got.Messages) != 2 ||
		!strings.Contains(got.Messages[1].Content, "git push") || !got.Usage["include"] || got.ResponseFormat == nil {
		t.Fatalf("sent %q, %+v", auth, got)
	}
	cost = ""
	if _, usage, err = o.Propose(context.Background(), config.DefaultPiGateProposalModel, p); err != nil ||
		usage.CostSource != "list price" || usage.CostUSD <= 0 {
		t.Fatalf("without OpenRouter's cost: %+v, %v", usage, err)
	}
	if _, _, err := (OpenRouter{Key: func() string { return "" }, Endpoint: srv.URL}).Propose(context.Background(), "m", p); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no key: %v", err)
	}
}

// The key is never in an error, and never follows a redirect.
func TestOpenRouterKeepsTheKey(t *testing.T) {
	var followed atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Store(true) }))
	defer elsewhere.Close()
	for _, handler := range []http.HandlerFunc{
		func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		},
		func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad key "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		},
		func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "not json "+r.Header.Get("Authorization"))
		},
		func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"choices": [{"message": {"content": "`+testKey+`"}}]}`)
		},
	} {
		srv := httptest.NewServer(handler)
		_, _, err := OpenRouter{Key: func() string { return testKey }, Endpoint: srv.URL, Client: srv.Client()}.Propose(context.Background(), "m", Pattern{})
		srv.Close()
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Fatalf("error %v", err)
		}
	}
	if followed.Load() {
		t.Fatal("the request followed a redirect")
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, _, err := OpenRouter{Key: func() string { return testKey }, Endpoint: closed.URL}.Propose(context.Background(), "m", Pattern{})
	if err == nil || strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "%!") {
		t.Fatalf("an unreachable endpoint: %v", err)
	}
}

func TestHandler(t *testing.T) {
	te := newTestEngine(t, &fixedModel{answer: keepBlocking})
	h := Handler(te.Engine, "X-Caller")
	c := everyday(t, "rm-rf-build")
	body, _ := json.Marshal(c.Report(project(t)))
	for range 3 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, pigate.BlocksPath, strings.NewReader(string(body))))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("POST: %d", rec.Code)
		}
	}
	te.wg.Wait()
	if len(te.proposals()) != 1 {
		t.Fatal("three posted blocks made no proposal")
	}
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, pigate.BlocksPath, nil),
		httptest.NewRequest(http.MethodPost, pigate.BlocksPath, strings.NewReader("{")),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusNoContent {
			t.Fatalf("%s %s accepted", req.Method, req.URL)
		}
	}
}

// Try reports each shape, and the cap holds back the rest.
func TestTryCap(t *testing.T) {
	var out strings.Builder
	res, err := Try(TryOptions{Dir: project(t), Threshold: 3, Cap: 4, Parallel: 2, Proposer: &fixedModel{answer: keepBlocking}, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Proposals) != 4 || !strings.Contains(out.String(), "the cap of 4 model calls was reached") || !strings.Contains(out.String(), "4 model calls") {
		t.Fatalf("%d proposals:\n%s", len(res.Proposals), out.String())
	}
	if _, err := Try(TryOptions{Dir: filepath.Join(t.TempDir(), "missing"), Proposer: &fixedModel{}}); err == nil {
		t.Fatal("a missing project was accepted")
	}
}
