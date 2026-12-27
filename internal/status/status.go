// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package status

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
)

const (
	Working  = "working"
	Waiting  = "waiting"
	Finished = "finished"
	Errored  = "errored"
	Idle     = "idle"
	Dead     = "dead"
	// Starting is the transient state a session shows from launch until its
	// agent first draws to the pane, so a new row appears immediately instead
	// of after the next poll.
	Starting = "starting"
	// Background is a session whose turn has ended with only a shell,
	// monitor or task left running behind it: the agent is at rest and may
	// resume when that work ends.
	// The pane reads it as working; the poller settles it here through
	// SettleBackground.
	Background = "background"
	// Delegating is a session at rest with work still owed to it: a child
	// it spawned is still going, or a child's report has not been typed in
	// yet. Nothing derives it from a pane and nothing stores it; it is laid
	// over a finished or idle row by store.ApplyDelegation.
	Delegating = "delegating"
	// Pending is a session at rest with a send held for it in the outbox
	// because the machine is offline. Like Delegating it is never derived
	// from a pane or stored; store.ApplyOutbox lays it over the row.
	Pending = "pending"
	// Hibernating is a session hibernate stopped to give its memory back.
	// The store keeps it dead, because its process is gone and everything
	// that treats a dead row as having no pane must go on doing so, but it
	// is resting, not over: the next message or the operator entering it
	// relaunches it on its own conversation. Like Delegating it is never
	// derived from a pane or stored; store.ApplyHibernated lays it over the
	// row for display.
	Hibernating = "hibernating"
)

type rule struct {
	state string
	re    *matcher
}

type Engine struct {
	tools map[string]toolRules
	// providerPrefixes is each provider profile's model_prefix, trimmed of
	// its trailing slash: the name opencode draws for a model it routes
	// under that prefix, which is not the profile's own name (see
	// OnProviderModel).
	providerPrefixes map[string]string
}

type toolRules struct {
	defaultStatus  string
	typeAhead      bool
	activityCutoff *matcher
	inputLine      *matcher
	turnEnd        *matcher
	chromeLine     *matcher
	blockedLine    *matcher
	trailingNote   *matcher
	idleCompaction *matcher
	arrowDialog    *matcher
	stepRow        *matcher
	stepEntry      *matcher
	busyLine       *matcher
	limitLine      *matcher
	limitMenu      *matcher
	errorLine      *matcher
	retryLine      *matcher
	scrolledLine   *matcher
	stashedLine    *matcher
	// providerModelLine is the tool's provider_model_line, its placeholders
	// filled per session by OnProviderModel.
	providerModelLine string
	jumpToBottom      string
	betweenRules      bool
	rules             []rule
}

func NewEngine(cfg config.Config) (*Engine, error) {
	engine := &Engine{tools: map[string]toolRules{}, providerPrefixes: map[string]string{}}
	for name, provider := range cfg.Providers {
		if prefix := strings.TrimSuffix(strings.TrimSpace(provider.ModelPrefix), "/"); prefix != "" {
			engine.providerPrefixes[name] = prefix
		}
	}
	for name, tool := range cfg.Tools {
		compiled := make([]rule, 0, len(tool.Rules))
		for _, raw := range tool.Rules {
			re, err := newMatcher(raw.Pattern)
			if err != nil {
				return nil, err
			}
			compiled = append(compiled, rule{state: raw.State, re: re})
		}
		def := tool.DefaultStatus
		if def == "" {
			def = Idle
		}
		tr := toolRules{defaultStatus: def, typeAhead: tool.TypeAhead, jumpToBottom: tool.JumpToBottomKey, betweenRules: tool.InputBetweenRules, rules: compiled}
		optional := []struct {
			pattern string
			target  **matcher
		}{
			{tool.ActivityCutoff, &tr.activityCutoff},
			{tool.InputLine, &tr.inputLine},
			{tool.TurnEnd, &tr.turnEnd},
			{tool.ChromeLine, &tr.chromeLine},
			{tool.BlockedLine, &tr.blockedLine},
			{tool.TrailingNote, &tr.trailingNote},
			{tool.IdleCompactionLine, &tr.idleCompaction},
			{tool.BusyLine, &tr.busyLine},
			{tool.LimitLine, &tr.limitLine},
			{tool.LimitMenu, &tr.limitMenu},
			{tool.ErrorLine, &tr.errorLine},
			{tool.RetryLine, &tr.retryLine},
			{tool.ScrolledLine, &tr.scrolledLine},
			{tool.StashedLine, &tr.stashedLine},
			{tool.ArrowDialogLine, &tr.arrowDialog},
			{tool.DialogStepRow, &tr.stepRow},
			{tool.DialogStepEntry, &tr.stepEntry},
		}
		if tool.ProviderModelLine != "" {
			if _, err := newMatcher(providerModelPattern(tool.ProviderModelLine, "provider", "model", "")); err != nil {
				return nil, fmt.Errorf("tool %s: provider_model_line: %w", name, err)
			}
			tr.providerModelLine = tool.ProviderModelLine
		}
		for _, opt := range optional {
			if opt.pattern == "" {
				continue
			}
			re, err := newMatcher(opt.pattern)
			if err != nil {
				return nil, err
			}
			*opt.target = re
		}
		engine.tools[name] = tr
	}
	return engine, nil
}

// Match derives a status and reports whether any signal matched, so the
// caller can distinguish a real signal from the default fallback. Usage,
// rate-limit and latest Codex failure banners are errored even when a
// turn-end summary or a limit dialog would otherwise settle the turn. Rules then run scoped to the
// current turn. If the first matching rule is working, a matching waiting
// rule later in the list overrides it so persisted rule order cannot mask
// a user prompt. Every other first match returns as configured. When no
// rule hits, the newest turn in the content region decides finished
// versus waiting.
func (e *Engine) Match(tool, pane string) (string, bool) {
	tr, ok := e.tools[tool]
	if !ok {
		return Idle, false
	}
	if tr.isLimit(pane) || e.CapacityBanner(tool, pane) != "" {
		return Errored, true
	}
	if tr.endedOnError(pane) {
		return Errored, true
	}
	if tool == "codex" && !e.ViewportDisplaced(tool, pane) {
		if codexFailed(tr, pane) {
			return Errored, true
		}
	}
	if state, ok := tr.matchRules(tr.matchScope(pane)); ok {
		return state, true
	}
	if tr.isBusy(pane) {
		return Working, true
	}
	if state, ok := tr.turnState(pane); ok {
		return state, true
	}
	return tr.defaultStatus, false
}

func (tr toolRules) matchRules(scope string) (string, bool) {
	for i, r := range tr.rules {
		if !r.re.MatchString(scope) {
			continue
		}
		if r.state == Working {
			for _, later := range tr.rules[i+1:] {
				if later.state == Waiting && later.re.MatchString(scope) {
					return Waiting, true
				}
			}
		}
		return r.state, true
	}
	return "", false
}

// RuleMatch reports what the tool's configured rules see, without the
// limit, busy and turn-end fallbacks Match layers on top. A modal dialog always
// trips a rule, while a question left on screen at a resting prompt does
// not, which is how a caller tells "do not type here" from a prompt that
// takes a reply.
func (e *Engine) RuleMatch(tool, pane string) (string, bool) {
	tr, ok := e.tools[tool]
	if !ok {
		return "", false
	}
	return tr.matchRules(tr.matchScope(pane))
}

// isLimit reports whether the newest turn is sitting on a usage or rate
// limit. The banner lives above the turn-end summary, so matchScope never
// sees it, and turnState would settle the quiet turn as finished. A limit
// dialog can also look like a waiting prompt.
func (tr toolRules) isLimit(pane string) bool {
	return len(tr.limitSignal(pane)) != 0
}

// limitSignal is the newest turn's limit banner, or failing that the limit
// menu standing in for it. The banner leads because it names the window and
// its reset; the menu counts on its own only once no current banner does,
// which is when Claude opened it on submit and drew no banner for the turn.
// The menu is placed the way a banner is, so a quoted menu inside an older
// turn does not count.
func (tr toolRules) limitSignal(pane string) []string {
	if lines := tr.limitLines(pane); len(lines) != 0 || tr.limitMenu == nil {
		return lines
	}
	tr.limitLine = tr.limitMenu
	return tr.limitLines(pane)
}

// endedOnError reports whether the newest turn ended on an error_line
// banner: a lost login or a transient failure the tool stopped retrying. It
// is placed the way a limit banner is and reads errored, but LimitBanner
// never returns it, so it is not a limit and no account move follows.
func (tr toolRules) endedOnError(pane string) bool {
	if tr.errorLine == nil {
		return false
	}
	tr.limitLine = tr.errorLine
	return len(tr.limitLines(pane)) != 0
}

func (e *Engine) LimitBanner(tool, pane string) string {
	tr, ok := e.tools[tool]
	if !ok || e.ViewportDisplaced(tool, pane) {
		return ""
	}
	if banner := e.CapacityBanner(tool, pane); banner != "" {
		return banner
	}
	return strings.Join(strings.Fields(strings.Join(tr.limitSignal(pane), " ")), " ")
}

var codexFailureLine = &matcher{re: regexp.MustCompile(`(?m)^[ \t]*■[ \t]+\S`)}

// codexInterruptLine is the ■ row Codex draws when the operator presses Esc
// ("■ Conversation interrupted - tell the model what to do differently"). It
// wears the failure marker, but it is a turn stopped on purpose and waiting on
// the operator, not a failure.
var codexInterruptLine = regexp.MustCompile(`^[ \t]*■[ \t]+Conversation interrupted\b`)

// codexFailed reports whether the newest ■ banner on a Codex pane is a
// failure rather than the operator's own interrupt.
func codexFailed(tr toolRules, pane string) bool {
	tr.limitLine = codexFailureLine
	lines := tr.limitLines(pane)
	return len(lines) != 0 && !codexInterruptLine.MatchString(lines[0])
}

var codexCapacityLine = &matcher{re: regexp.MustCompile(`(?m)^[ \t]*■[ \t]+The selected model is at capacity\b`)}

func (e *Engine) CapacityBanner(tool, pane string) string {
	tr, ok := e.tools[tool]
	if !ok || tool != "codex" || e.ViewportDisplaced(tool, pane) {
		return ""
	}
	tr.limitLine = codexCapacityLine
	return strings.Join(strings.Fields(strings.Join(tr.limitLines(pane), " ")), " ")
}

func (tr toolRules) limitLines(pane string) []string {
	if tr.limitLine == nil {
		return nil
	}
	region, ok := tr.activityRegion(pane)
	if !ok || tr.limitBelowCutoff(pane, len(region)) {
		// No input line bounds the turn -- the limit's own menu can be what
		// is on the screen -- so a banner anywhere counts. It is still only
		// the banner's rows: the whole pane would hand the limit card the
		// reply above the banner as the banner, flattened into one paragraph.
		lines := strings.Split(pane, "\n")
		var matches [][]int
		for _, m := range tr.limitLine.FindAllStringIndex(pane, -1) {
			if !tr.retried(lines, strings.Count(pane[:m[0]], "\n")) {
				matches = append(matches, m)
			}
		}
		if len(matches) == 0 {
			return nil
		}
		last := matches[len(matches)-1]
		// A pattern that spans rows the scan does not join -- Claude's limit
		// menu runs from an option row down to its legend -- is invisible to
		// the row scan, which would then settle on an older one-row match
		// above it. The scan wins only from the newest match's row down.
		if i, end, found := tr.newestLimit(lines); found && i >= strings.Count(pane[:last[0]], "\n") {
			return lines[i:end]
		}
		// Otherwise: the rows its newest match covers, up to the first blank
		// row. A banner is one paragraph; a match spanning rows runs on past
		// it to the dialog legend that proves it is the tool's own.
		from := strings.LastIndex(pane[:last[0]], "\n") + 1
		to := len(pane)
		if n := strings.Index(pane[last[1]:], "\n"); n >= 0 {
			to = last[1] + n
		}
		rows := strings.Split(pane[from:to], "\n")
		// A banner placed by the box rule above it (Claude's footer sits
		// right below the input box) starts on that rule; the rule is not
		// part of what the banner says.
		for len(rows) > 1 && strings.Trim(rows[0], "─ \t") == "" {
			rows = rows[1:]
		}
		for i, row := range rows {
			if i > 0 && strings.TrimSpace(row) == "" {
				return rows[:i]
			}
		}
		return rows
	}
	lines := strings.Split(region, "\n")
	i, end, found := tr.newestLimit(lines)
	if !found || !tr.limitIsNewest(lines[end:]) {
		return nil
	}
	return lines[i:end]
}

// limitBelowCutoff reports whether a limit banner reaches a row below the
// last activity_cutoff row, which begins at offset at. An input line sits
// below every turn, so such a row is not one: it is the limited turn's own
// "❯" prompt echo, left last on screen because Claude's limit menu replaced
// the input line, or the selected "›" option of a limit popup Codex draws
// in place of its composer, whose title sits above that row and whose
// legend below it.
func (tr toolRules) limitBelowCutoff(pane string, at int) bool {
	nl := strings.IndexByte(pane[at:], '\n')
	if nl < 0 {
		return false
	}
	for _, m := range tr.limitLine.FindAllStringIndex(pane, -1) {
		if m[1] > at+nl {
			return true
		}
	}
	return false
}

// newestLimit finds the lowest banner in lines: the row it starts on, and
// the row past the indented rows a narrow pane wrapped it onto.
func (tr toolRules) newestLimit(lines []string) (start, end int, found bool) {
	// Each unwrapped banner tried below is a run of the words of lines, and
	// trying one per row costs the square of a block's length: a reply is one
	// indented block, and every row of it joins the rest of the block. When
	// all of the words together hold nothing every match needs, no run of
	// them does, so only the rows themselves are tried.
	unwrapped := !tr.limitLine.gated() || !tr.limitLine.excludes(strings.Join(strings.Fields(strings.Join(lines, " ")), " "))
	for i := len(lines) - 1; i >= 0; i-- {
		end := i + 1
		for end < len(lines) {
			line := lines[end]
			if strings.TrimSpace(line) == "" || (line[0] != ' ' && line[0] != '\t') {
				break
			}
			end++
		}
		// A narrow pane can wrap the banner inside the phrase the matcher
		// looks for, so the unwrapped banner gets a second try.
		if (tr.limitLine.MatchString(strings.TrimRight(lines[i], " \t")) ||
			unwrapped && tr.limitLine.MatchString(strings.Join(strings.Fields(strings.Join(lines[i:end], " ")), " "))) &&
			!tr.retried(lines, i) {
			return i, end, true
		}
	}
	return 0, 0, false
}

// retried reports whether row sits in a paragraph that holds the tool's own
// retry banner. The banner names the error it is retrying, and a narrow pane
// wraps that error onto rows of their own, where the limit's wording would
// otherwise read as the limit itself while the turn is still retrying.
func (tr toolRules) retried(lines []string, row int) bool {
	if tr.retryLine == nil {
		return false
	}
	for i := row; i >= 0 && strings.TrimSpace(lines[i]) != ""; i-- {
		if tr.retryLine.MatchString(lines[i]) {
			return true
		}
	}
	return false
}

// TypingHold reports why text typed into this pane now would land somewhere
// it is not read as a message: Working while the tool is mid-turn or has not
// drawn its input line, and Waiting while its own rules see a dialog, which
// typed text would answer rather than be read by. An empty string means the
// pane rests at a prompt that reads what it is handed, which includes a
// question the agent left on screen: that trips no rule. Only those two rule
// states hold, since a tool whose rules also classify resting frames (an
// idle rule for a resumed session) would otherwise never take anything again.
func (e *Engine) TypingHold(tool, pane string) string {
	if _, ready := e.ActivityRegion(tool, pane); !ready {
		return Working
	}
	if state, matched := e.RuleMatch(tool, pane); matched && (state == Working || state == Waiting) {
		return state
	}
	return ""
}

// TypeAhead reports whether the tool queues what is typed into it mid-turn
// (config.Tool.TypeAhead).
func (e *Engine) TypeAhead(tool string) bool {
	return e.tools[tool].typeAhead
}

// OnProviderModel reports whether pane shows the tool on model, served by
// provider: whether its composer's model row matches its provider_model_line.
// A tool with no such line, or a session with no provider or model to look
// for, is always on it.
//
// Only the model row counts: the last row the input line opens above the
// composer's closing cutoff (opencode draws it just above "╹"). Any other
// row the input line opens can hold the same words -- a draft in the
// composer, or a message in the transcript, which opencode frames the same
// way -- and a stale model would pass on them.
//
// A narrow pane draws less of the row: opencode drops the provider name at
// about 60 columns ("┃ Build · glm-5.3-flash"), the " · " at about 40, and
// below that cuts the name short with "…". None of those can tell the
// session's model from the same id on another provider, or a cut-off sibling
// ("glm-5.3-…"), so they hold: the launch waits out the hold, which costs
// time, rather than typing on a model that may be the wrong one.
//
// A model routed under a provider's model_prefix is drawn prettified, by
// title-cased tokens and under the prefix's name rather than the profile's
// ("Muse Ember 1.1 OpenCode Go"), so the pattern accepts those spellings
// too (see providerModelPattern).
func (e *Engine) OnProviderModel(tool, pane, provider, model string) bool {
	tr, ok := e.tools[tool]
	if !ok || tr.providerModelLine == "" || provider == "" || model == "" {
		return true
	}
	re, err := regexp.Compile(providerModelPattern(tr.providerModelLine, provider, model, e.providerPrefixes[provider]))
	if err != nil {
		return true
	}
	row, ok := e.composerModelRow(tool, pane)
	return ok && re.MatchString(row)
}

func providerModelPattern(line, provider, model, prefix string) string {
	return "(?m)" + strings.NewReplacer(
		"{model}", idAlternates(model),
		"{provider}", idAlternates(provider, prefix),
	).Replace(line)
}

// idAlternates is a pattern for id as a tool's composer row may draw it: the
// id itself, and the form opencode v2 draws for a model routed under a
// provider prefix, where each hyphenated token is title-cased and joined by
// spaces ("Build · Muse Ember 1.1 OpenCode Go" for muse-ember-1.1 routed
// as opencode-go/muse-ember-1.1). Matching the raw id only held every such
// launch's first prompt for the full hold while the row already named the
// right model. extra names the same thing under another spelling — a
// provider's model_prefix, whose prettified form is the provider name the
// row shows for a prefixed model — and each is matched the same way. The
// flexible form stays token-exact: a cut-off or longer id does not match,
// because the pattern still requires the separator and provider after it.
func idAlternates(id string, extra ...string) string {
	alternates := []string{regexp.QuoteMeta(id), flexibleID(id)}
	for _, other := range extra {
		if other == "" || other == id {
			continue
		}
		alternates = append(alternates, regexp.QuoteMeta(other), flexibleID(other))
	}
	return "(?:" + strings.Join(alternates, "|") + ")"
}

// flexibleID is id's tokens split on hyphens and underscores, rejoined by a
// space or hyphen, case-insensitively: "muse-ember-1.1" matches "Muse
// Ember 1.1" and "muse-ember-1.1", but not a prefix of either.
func flexibleID(id string) string {
	tokens := strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '_' })
	if len(tokens) == 0 {
		return "(?i:" + regexp.QuoteMeta(id) + ")"
	}
	quoted := make([]string, len(tokens))
	for i, token := range tokens {
		quoted[i] = regexp.QuoteMeta(token)
	}
	return "(?i:" + strings.Join(quoted, "[- ]") + ")"
}

// composerModelRow is the last row the tool's input line opens above the
// last row its activity cutoff matches: for opencode, the composer's model
// row. ok is false when there is no such row.
func (e *Engine) composerModelRow(tool, pane string) (string, bool) {
	tr := e.tools[tool]
	rows := strings.Split(pane, "\n")
	end := len(rows)
	if tr.activityCutoff != nil {
		for i := len(rows) - 1; i >= 0; i-- {
			if tr.activityCutoff.MatchString(rows[i]) {
				end = i
				break
			}
		}
	}
	for i := end - 1; i >= 0; i-- {
		if _, ok := e.InputPrefix(tool, rows[i]); ok {
			return rows[i], true
		}
	}
	return "", false
}

// DeliveryHold is TypingHold as a queued message sees it. For a tool that
// queues what it is handed mid-turn, a working turn no longer holds: the
// tool reads the text once the running step ends. A pane with no input line
// drawn still holds, and so does a dialog, which typed text would answer.
func (e *Engine) DeliveryHold(tool, pane string) string {
	hold := e.TypingHold(tool, pane)
	if hold != Working || !e.TypeAhead(tool) {
		return hold
	}
	if _, ready := e.ActivityRegion(tool, pane); !ready {
		return Working
	}
	return ""
}

// isBusy reports whether the newest turn is still running work that
// outlives it. Background agents, shells, monitors, MCP tasks and background
// tasks keep going after the turn that spawned them ends, and the line saying
// so carries the same shape as a turn-end summary, so turnState would
// otherwise read the turn as over while the session is still busy. Only a
// turn that ended below the busy line proves that work drained; transient
// banners under it say nothing either way. Without turn_end there is no later
// turn to read, so the line stands until the tool stops drawing it.
func (tr toolRules) isBusy(pane string) bool {
	_, busy := tr.busyText(pane)
	return busy
}

// busyText is the line isBusy found, including a wrapped line or a footer
// below the content region.
func (tr toolRules) busyText(pane string) (string, bool) {
	if tr.busyLine == nil {
		return "", false
	}
	region, ok := tr.activityRegion(pane)
	if !ok {
		return "", false
	}
	_, footer, _ := strings.Cut(pane[len(region):], "\n")
	if tr.busyLine.MatchString(footer) {
		return footer, true
	}
	lines := strings.Split(region, "\n")
	for i, line := range lines {
		if tr.inputLine != nil && tr.inputLine.MatchString(line) {
			lines[i] = ""
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := unwrapLine(lines, i)
		if !tr.busyLine.MatchString(line) {
			continue
		}
		return line, tr.turnEnd == nil || tr.lastTurnEndIndex(lines) <= i
	}
	return "", false
}

// stillRunningTail is a turn-end summary naming work left running behind
// the turn: "✻ Baked for 26s · done 15:14 · 1 shell still running".
var stillRunningTail = regexp.MustCompile(`· \d+ [^·]*still running\b`)

var openCodeShellFooter = regexp.MustCompile(`↓ \d+ shells?\b`)

// BackgroundRest is the status the pane would read if the "still running"
// tail or terminal footer were gone, and whether that background work is
// the only thing keeping it working. A wait line for background agents or
// workflows is not such a tail: those spend tokens while they run. The
// caller decides when a tail has gone on long enough to stop believing it;
// the pane alone cannot tell a running judge from a shell that died
// without Claude noticing.
func (e *Engine) BackgroundRest(tool, pane string) (string, bool) {
	tr, ok := e.tools[tool]
	if !ok || tr.turnEnd == nil {
		return "", false
	}
	if _, matched := tr.matchRules(tr.matchScope(pane)); matched {
		return "", false
	}
	line, busy := tr.busyText(pane)
	if !busy {
		return "", false
	}
	if tool == "codex" {
		lines := strings.Split(pane, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if tr.busyLine.MatchString(lines[i]) {
				lines[i] = ""
				break
			}
		}
		return tr.turnState(strings.Join(lines, "\n"))
	}
	if tool == "opencode" {
		if !openCodeShellFooter.MatchString(line) || strings.Contains(line, "subagent") {
			return "", false
		}
		return tr.turnState(pane)
	}
	if !tr.turnEnd.MatchString(line) || !stillRunningTail.MatchString(line) {
		return "", false
	}
	state, ok := tr.turnState(pane)
	if !ok || state == Working {
		return "", false
	}
	return state, true
}

// BusyTail reports whether the pane draws a line for work that outlives its
// turn (busy), and whether that line is a "still running" tail rather than a
// wait for background agents or workflows. Unlike BackgroundRest it finds a
// tail with output drawn under it.
func (e *Engine) BusyTail(tool, pane string) (tail, busy bool) {
	tr, ok := e.tools[tool]
	if !ok {
		return false, false
	}
	line, busy := tr.busyText(pane)
	return busy && stillRunningTail.MatchString(line), busy
}

// BackgroundTailTrust is how long a "still running" tail is believed with
// nothing written to the conversation: work that is still going writes, and
// the tails measured on 2026-10-12 that held a row working past it were all
// wait loops nothing would end, or shells that had already died.
const BackgroundTailTrust = 2 * time.Hour

// SettleBackground is what a pane working on background shells alone
// reads as: Background for a live terminal footer or a believed Claude tail.
// Claude tails expire after BackgroundTailTrust of transcript quiet; an
// unreadable age keeps the tail believed. Other work leaves ok false.
func SettleBackground(e *Engine, tool, pane string, quiet func() (time.Duration, bool)) (string, bool) {
	rest, ok := e.BackgroundRest(tool, pane)
	if !ok {
		return "", false
	}
	// Terminal footers redraw as work ends; Claude's transcript-age heuristic does not apply.
	if tool == "codex" || tool == "opencode" {
		return Background, true
	}
	if age, known := quiet(); !known || age < BackgroundTailTrust {
		return Background, true
	}
	return rest, true
}

// unwrapLine is lines[i] with the indented rows the tool wrapped it onto
// joined back on. Claude breaks a summary wider than the pane itself and
// indents the rest, so in a narrow pane "· 2 shells still running" lands as
// "· 2 shells still" over "  running" -- which on 2026-10-02 read a child
// with two judge runs going as finished, and the sweep ended it.
//
// A summary line is short, so a few rows hold any wrap of it; past that the
// indented rows are a reply's body, and joining them would only cost.
func unwrapLine(lines []string, i int) string {
	line := strings.TrimRight(lines[i], " \t")
	for _, next := range lines[i+1 : min(len(lines), i+1+maxWrapRows)] {
		rest := strings.TrimSpace(next)
		if rest == "" || !strings.HasPrefix(next, "  ") {
			break
		}
		line += " " + rest
	}
	return line
}

// tailWrapRows is how many rows a narrow pane wrapped a "still running"
// tail of line i onto, or 0 when the line carries no such tail. Other
// indented rows under a summary are output of their own, not its wrap.
func tailWrapRows(lines []string, i int) int {
	if stillRunningTail.MatchString(lines[i]) || !stillRunningTail.MatchString(unwrapLine(lines, i)) {
		return 0
	}
	n := 0
	for _, next := range lines[i+1 : min(len(lines), i+1+maxWrapRows)] {
		if strings.TrimSpace(next) == "" || !strings.HasPrefix(next, "  ") {
			break
		}
		n++
	}
	return n
}

// maxWrapRows is how many rows unwrapLine joins back onto a line.
const maxWrapRows = 4

// matchScope narrows rule matching to the current turn: the text after
// the newest turn_end marker in the content region. Completed turns can
// quote spinner lines or dialog text verbatim (any session working on
// terminal tooling will), and whole-pane matching would read those
// echoes as live signals. Dialogs that replace the input box match in full.
// With an input box but no marker, matching stays in the content region so
// typed input cannot masquerade as a status signal.
func (tr toolRules) matchScope(pane string) string {
	if tr.turnEnd == nil {
		return pane
	}
	if tr.activityCutoff == nil {
		return pane
	}
	cutoffs := tr.activityCutoff.FindAllStringIndex(pane, -1)
	if len(cutoffs) == 0 {
		return pane
	}
	cutoff := cutoffs[len(cutoffs)-1]
	region := pane[:cutoff[0]]
	cutoffTail := pane[cutoff[0]:]
	// A cutoff can include animated rows above the composer; its input line
	// still belongs to the composer, never to the footer's dialog signals.
	inputTail := pane[cutoff[1]:]
	hasWaitingFooter := tr.hasFooter(inputTail, Waiting)
	// opencode draws its running spinner ("⬝⬝⬝⬝ esc interrupt") in the
	// footer under the composer, below the cutoff, with no spinner row in the
	// transcript at all. A working signal there is the tool's own chrome, not
	// an echo, so the footer joins the scope on that signal too.
	hasWorkingFooter := tr.hasFooter(inputTail, Working)
	lines := strings.Split(region, "\n")
	if lastEnd := tr.lastTurnEndIndex(lines); lastEnd >= 0 {
		scope := tr.withoutInputRows(lines[lastEnd+1:])
		if hasWaitingFooter || hasWorkingFooter {
			return scope + cutoffTail
		}
		return scope
	}
	// Some selection dialogs reuse the prompt marker as their first option.
	// Keep treating ordinary typed input as outside the match scope, but include
	// the full pane when a separate waiting signal appears below that marker.
	// Codex overlays render such a footer; the selected option line alone is
	// indistinguishable from a numbered draft and must not expand the scope.
	if hasWaitingFooter {
		return pane
	}
	if hasWorkingFooter {
		return tr.withoutInputRows(lines) + cutoffTail
	}
	return tr.withoutInputRows(lines)
}

// withoutInputRows joins region rows, dropping the messages the user
// already sent. The tool replays them above its composer wearing the same
// marker, so a numbered list they typed is otherwise indistinguishable
// from a dialog's selected option, and text they quoted from another pane
// reads as that pane's live signal. A replayed message runs from its
// marker row until a row opens a block of its own.
func (tr toolRules) withoutInputRows(lines []string) string {
	kept := make([]string, 0, len(lines))
	sent := false
	for _, line := range lines {
		if tr.inputRow(line) {
			sent = true
			continue
		}
		if sent && wrapsAbove(line) {
			continue
		}
		sent = false
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// wrapsAbove reports whether a row belongs to the block above it rather
// than starting one: tools indent what wraps and leave the blank rows
// between blocks empty.
func wrapsAbove(row string) bool {
	body := strings.TrimLeftFunc(row, unicode.IsSpace)
	return body == "" || len(body) < len(row)
}

// inputRow reports whether a row opens with the tool's activity cutoff. A
// zero-width match is no marker: a degenerate cutoff like ^ would otherwise
// stamp every row as input.
func (tr toolRules) inputRow(row string) bool {
	if tr.activityCutoff == nil {
		return false
	}
	loc := tr.activityCutoff.FindStringIndex(row)
	return loc != nil && loc[0] == 0 && loc[1] > 0
}

// hasFooter reports whether a rule of the given state matches the footer:
// the rows below the cutoff line itself.
func (tr toolRules) hasFooter(cutoffTail, state string) bool {
	lineEnd := strings.IndexByte(cutoffTail, '\n')
	if lineEnd < 0 {
		return false
	}
	footer := cutoffTail[lineEnd+1:]
	for _, r := range tr.rules {
		if r.state == state && r.re.MatchString(footer) {
			return true
		}
	}
	return false
}

// lastTurnEndIndex finds the newest turn_end marker line, -1 when absent.
func (tr toolRules) lastTurnEndIndex(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if tr.turnEnd.MatchString(strings.TrimRight(lines[i], " \t")) {
			return i
		}
	}
	return -1
}

// DialogOwnsArrows reports whether the dialog on screen navigates with the
// horizontal arrows, which it says in its own keybinding legend. It is what
// decides whether Left still belongs to the pane once a dialog has parked the
// caret on its selection marker rather than at the head of a prompt.
//
// The legend is the signal because a dialog's marker row is the same shape
// whatever the dialog does with the arrows: "\u276f 1. Yes, proceed" is a
// permission prompt that ignores Left, and "\u276f 1. [ ] Resume" is a multi-select
// that steps between questions with it, and nothing in either row says which.
func (e *Engine) DialogOwnsArrows(tool, pane string) bool {
	tr, ok := e.tools[tool]
	if !ok || tr.arrowDialog == nil {
		return false
	}
	return tr.arrowDialog.MatchString(pane)
}

// ViewportDisplaced reports whether the tool is drawing its own viewport
// somewhere above the live bottom, which it advertises with a jump-back
// affordance. The pane is then showing history: the screen has stopped
// describing the session's present, so nothing read off it -- a rule
// match, a changed region, a quiet turn -- is evidence about now. Tools
// with no such affordance configured always report false.
func (e *Engine) ViewportDisplaced(tool, pane string) bool {
	tr, ok := e.tools[tool]
	if !ok || tr.scrolledLine == nil {
		return false
	}
	return tr.scrolledLine.MatchString(pane)
}

// StashHeld reports whether the pane shows the tool's stash already holding
// a draft (stashed_line), which another stash would overwrite.
func (e *Engine) StashHeld(tool, pane string) bool {
	tr, ok := e.tools[tool]
	if !ok || tr.stashedLine == nil {
		return false
	}
	return tr.stashedLine.MatchString(pane)
}

// JumpToBottomKey is the key that brings this tool's parked viewport back to
// the live bottom, or "" for a tool that has none configured -- which is also
// every tool with no jump-back affordance to park behind.
func (e *Engine) JumpToBottomKey(tool string) string {
	tr, ok := e.tools[tool]
	if !ok {
		return ""
	}
	return tr.jumpToBottom
}

// ActivityRegion returns the pane content above the tool's input box
// (the last activity_cutoff match). Streaming output changes this region
// between polls even when no status rule matches. ok is false when the
// tool has no cutoff configured or it does not appear in the pane.
func (e *Engine) ActivityRegion(tool, pane string) (string, bool) {
	tr, ok := e.tools[tool]
	if !ok {
		return "", false
	}
	return tr.activityRegion(pane)
}

// InputPrefix returns the prompt marker a tool draws at the start of its
// input line, when row is that line. It prefers input_line and falls back to
// activity_cutoff. A zero-width match is no marker: a degenerate cutoff like ^
// would otherwise stamp every row as a prompt.
//
// The marker has to be the first thing written on the row, not the first cell
// of it: Claude indents its trust and permission dialogs by a space, and both
// gestures that count as answering a session are read through here. So leading
// blanks are skipped before matching and returned as part of the prefix, which
// keeps every caret comparison measuring from the same edge it did before. A
// marker with text ahead of it still fails, which is the case the anchor was
// there for: a legend quoting one is not a prompt.
func (e *Engine) InputPrefix(tool, row string) (string, bool) {
	tr, ok := e.tools[tool]
	if !ok {
		return "", false
	}
	marker := tr.inputLine
	if marker == nil {
		marker = tr.activityCutoff
	}
	if marker == nil {
		return "", false
	}
	indent := len(row) - len(strings.TrimLeft(row, " \t\u00a0"))
	loc := marker.FindStringIndex(row[indent:])
	if loc == nil || loc[0] != 0 || loc[1] == 0 {
		return "", false
	}
	return row[:indent+loc[1]], true
}

// ComposerBetweenRules reports, for a tool with input_between_rules, whether
// row y of rows is a line of its composer: below a chrome_line rule, above
// another, and with no rule under that one, so it is the last pair on screen
// and not a separator quoted in the transcript. top is the rule above. Rows
// are matched stripped of styling.
func (e *Engine) ComposerBetweenRules(tool string, rows []string, y int) (top int, ok bool) {
	tr, known := e.tools[tool]
	if !known || !tr.betweenRules || tr.chromeLine == nil || y < 0 || y >= len(rows) {
		return 0, false
	}
	isRule := func(i int) bool {
		return tr.chromeLine.MatchString(strings.TrimRight(ansi.Strip(rows[i]), " \t"))
	}
	if isRule(y) {
		return 0, false
	}
	top = -1
	for i := y - 1; i >= 0; i-- {
		if isRule(i) {
			top = i
			break
		}
	}
	bottom := -1
	for i := y + 1; i < len(rows); i++ {
		if !isRule(i) {
			continue
		}
		if bottom >= 0 {
			return 0, false
		}
		bottom = i
	}
	return top, top >= 0 && bottom >= 0
}

func (tr toolRules) activityRegion(pane string) (string, bool) {
	if tr.activityCutoff == nil {
		return "", false
	}
	locs := tr.activityCutoff.FindAllStringIndex(pane, -1)
	if len(locs) == 0 {
		return "", false
	}
	return pane[:locs[len(locs)-1][0]], true
}

// turnState inspects the newest turn in the content region. When nothing
// but chrome (blanks, separators) and trailing notes (recap blocks) sits
// below the last turn_end marker, the turn just ended: finished, even when
// its prose ends in a question, since waiting means a dialog that holds the
// pane and the rules above already caught any. A blocked_line as the last
// content (e.g. an interrupt banner) waits on the user. Anchoring on
// the newest marker means markers from older turns, still visible higher
// in the pane, can never retrigger.
func (tr toolRules) turnState(pane string) (string, bool) {
	if tr.turnEnd == nil {
		return "", false
	}
	region, ok := tr.activityRegion(pane)
	if !ok {
		return "", false
	}
	lines := strings.Split(region, "\n")
	last := lastContentIndex(lines, len(lines)-1, tr.chromeLine)
	if last < 0 {
		return "", false
	}
	if tr.blockedLine != nil && tr.blockedLine.MatchString(lines[last]) {
		return Waiting, true
	}

	lastEnd := tr.lastTurnEndIndex(lines)
	if lastEnd < 0 || !tr.turnIsNewest(lines[lastEnd+1+tailWrapRows(lines, lastEnd):]) {
		return "", false
	}
	return Finished, true
}

// TurnEndedState infers the resting status of a turn that closed without
// a turn_end marker: the poller calls it when a region that was working
// stops changing and no rule matches. No rule means no dialog, so the turn
// is finished even when its last line asks something in plain text: that
// question is read like any other prose, at a prompt that takes a reply.
func (e *Engine) TurnEndedState(tool, region string) string {
	return Finished
}

// turnIsNewest reports whether the lines below a turn_end marker hold no
// real content: only blanks, chrome, and trailing note blocks. Any other
// content means a newer turn is already producing output.
//
// An idle compaction's notice and everything above it are the compaction's
// redraw of the turn that had already ended, not a newer one, so only what
// sits below the notice counts. A newer turn after the compaction draws its
// prompt below the notice, and a compaction mid-turn draws no such notice.
func (tr toolRules) turnIsNewest(after []string) bool {
	return tr.settledBelow(tr.belowIdleCompaction(after), false)
}

// belowIdleCompaction is after past the newest idle compaction notice in it
// and the rows a narrow pane wrapped that notice onto, or after unchanged
// when it holds none.
func (tr toolRules) belowIdleCompaction(after []string) []string {
	if tr.idleCompaction == nil {
		return after
	}
	for i := len(after) - 1; i >= 0; i-- {
		if !tr.idleCompaction.MatchString(strings.TrimRight(after[i], " \t")) {
			continue
		}
		rest := after[i+1:]
		for len(rest) > 0 && strings.HasPrefix(rest[0], "  ") && strings.TrimSpace(rest[0]) != "" {
			rest = rest[1:]
		}
		return rest
	}
	return after
}

// limitIsNewest is turnIsNewest plus the first turn-end summary below the
// banner, which closed the limited turn. A second summary is a newer turn.
func (tr toolRules) limitIsNewest(after []string) bool {
	return tr.settledBelow(after, true)
}

func (tr toolRules) settledBelow(after []string, skipTurnEnd bool) bool {
	inNote := false
	for _, line := range after {
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		if tr.chromeLine != nil && tr.chromeLine.MatchString(trimmed) {
			continue
		}
		if skipTurnEnd && tr.turnEnd != nil && tr.turnEnd.MatchString(trimmed) {
			skipTurnEnd = false
			continue
		}
		if tr.trailingNote != nil && tr.trailingNote.MatchString(strings.TrimLeft(trimmed, " \t")) {
			inNote = true
			continue
		}
		if inNote {
			continue
		}
		return false
	}
	return true
}

// lastContentIndex walks upward from start to the nearest line that is
// neither blank nor chrome (separators, input-box borders).
func lastContentIndex(lines []string, start int, chrome *matcher) int {
	for i := start; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if chrome != nil && chrome.MatchString(strings.TrimRight(lines[i], " \t")) {
			continue
		}
		return i
	}
	return -1
}
