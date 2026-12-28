// Package pigate decides each tool call a pi session makes: allow, deny or
// ask. The board's pi extension (package piext) sends every call to
// `gate-inbox hook pi PreToolUse` and waits for the answer before pi runs
// it, so the decision is made here, in the same Go rule code Claude Code
// sessions are judged by (package grant), and not by a second rule engine in
// the extension.
//
// The order:
//
//  1. Gate Inbox's hard denials: the sealing-key directory.
//  2. The operator's Claude Code permission rules (managed, user and project
//     settings): a deny anywhere beats an ask anywhere, which beats an allow.
//  3. The merge gate, for a gh pr merge: the standing merge authority allows
//     it, and otherwise it asks, with no rule offered. Nothing below can
//     allow a merge the gate refused.
//  4. Gate Inbox's danger list (danger.go): a call on it is denied, with the
//     rule it matched as the reason, whatever grant, approval or allow rule
//     would cover it, since a rule such as Bash(git *) cannot tell a force
//     push to main from a fetch. Only an approved danger-precision fix takes
//     an entry off the calls it names (fixes.go).
//  5. Gate Inbox's warn list (warn.go): calls that are sometimes fine and
//     sometimes not, such as a push or a pull request. Only a grant or
//     approval naming the exact call, or an operation rule, settles one at
//     steps 6 to 8; no wildcard rule, read-only fast path, grouped allow or
//     allow-rule fix does, and it goes to the classifier at step 9. Two
//     entries are the session context's (contextgate.go): with Brief or
//     Recent present, an echo or printf of content to standard output is on
//     the list, and when Brief or Recent says not to make changes, every
//     file write is, whatever path an allow rule scoped. Without that
//     context neither is, and the fast path and allow rules run as before.
//  6. Board grants in force for the session, and standing grants, read on
//     every call so a new one applies on the next call with no restart; then
//     the rules a person approved at this session's own dialog with "don't
//     ask again".
//  7. Allow rules from the settings files.
//  8. Local operation rules for reads, trusted creation commands and
//     pushes to opted-in repositories through the PR creation command.
//  9. What nothing above settled is decided as Claude Code's auto mode
//     decides it. A shell call that makes a production change
//     (production.go: a push, a GitHub, cloud, cluster or HTTP write, a
//     publish, a deploy or a secret change) asks, naming it. A shell call
//     whose every command is a local read, a remote read or a local change it
//     may run where it runs (groups.go) is allowed. Otherwise a classifier,
//     asked on the board's side (package piauto), answers allow or deny. A
//     denial goes back to the agent as the tool's error, so it can take
//     another way or ask the user in chat; it is not a dialog, unless the pi
//     tool's gate = "ask" puts it to the user. When the classifier gives no
//     verdict (no key, auto mode off, a failure, a timeout or a paused
//     classifier) the call asks the user: only a verdict runs a call nothing
//     above settled.
//
// So the user is asked only by an ask rule, the merge gate, a production
// change no rule settled, and a call the classifier gave no verdict on.
//
// A grant is applied after the rules' denials and asks, as a launched Claude
// Code session reads its grants from an allow list its own deny and ask rules
// still beat.
//
// A shell call that runs more than one command is read part by part at steps 6
// and 7, as Claude Code reads a compound command: every command on the line has
// to be covered by some rule, grant, approval or read-only fast path, though not
// by the same one, and a cd before them needs no rule of its own
// (compound.go). On a line on the warn list, each command on that list, and
// each after a cd out of the working directory, needs a grant or approval
// naming it exactly.
//
// A shell call the model asks to run outside the sandbox is settled at steps 6
// to 8 only by a grant to run that command unsandboxed, since every other rule
// speaks for the sandboxed command. The exception is a line whose every command
// the settings' sandbox.excludedCommands already run outside the sandbox,
// matched as Claude Code matches them (excluded.go): the grants, approvals and
// allow rules that would settle it inside the sandbox settle it, as the warn
// list allows. A line that mentions tmux, or a path that could name a tmux
// socket, never qualifies. Every other such call goes to step 9, where only a
// line of local reads inside the working directory, and remote reads the
// settings exclude from the sandbox, runs without the classifier, and the
// classifier is told the command runs uncontained.
package pigate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/piext"
	"github.com/usestring/gate-inbox/internal/store"
)

// The three answers.
const (
	Allow = "allow"
	Deny  = "deny"
	Ask   = "ask"
)

// Request is what the extension sends for one tool call.
type Request struct {
	// ToolName is pi's own name for the tool (bash, read, mcp__x__y, ...).
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
	Cwd       string         `json:"cwd"`
	ToolUseID string         `json:"tool_use_id"`
	// ReadOnly is the readOnlyHint the tool's own registration declares
	// (pi.getAllTools), which the model cannot set. It counts only for an
	// MCP tool.
	ReadOnly bool `json:"read_only,omitempty"`
	// MCPServer and MCPTool are an omp MCP tool's server and tool as its
	// registration names them (mcpServerName and mcpToolName in
	// pi.getAllTools), which the model cannot set. omp's own name for the
	// tool, mcp__<server>_<tool> sanitised and maybe shortened, cannot be
	// split back into the two, so these are what give the call its Claude
	// Code name. Pi sends neither.
	MCPServer string `json:"mcp_server,omitempty"`
	MCPTool   string `json:"mcp_tool,omitempty"`
	// Omp is a call from an omp session, which the extension tells by the
	// API omp gives it and the model cannot set. Only omp has xd://
	// devices; in pi such a path is a file path like any other.
	Omp bool `json:"omp,omitempty"`
	// Brief and Recent are the session's first and latest user messages,
	// which auto mode shows the classifier.
	Brief  string   `json:"brief,omitempty"`
	Recent []string `json:"recent,omitempty"`
	// UserTurns is how many user messages the session holds, counted as
	// Brief and Recent are, so the block log can tell that the user wrote
	// again since a block.
	UserTurns int `json:"user_turns,omitempty"`
}

// Decision is the answer the extension reads back.
type Decision struct {
	Decision string `json:"permissionDecision"`
	Reason   string `json:"reason,omitempty"`
	// Tool is the call's tool under its Claude Code name, which is what the
	// rules and the dialog name it by.
	Tool string `json:"tool"`
	// Suggestion is a rule that would allow calls like this one, offered
	// with an ask as "don't ask again for".
	Suggestion string `json:"ruleSuggestion,omitempty"`
	// Title and Block are what the permission dialog shows for an ask: what
	// kind of call it is, and the full command, path or URL it is about.
	Title string `json:"title,omitempty"`
	Block string `json:"block,omitempty"`
	// RunOutside tells the extension to run an allowed Bash call outside the
	// sandbox, because the operator's sandbox.excludedCommands cover every
	// command on it (excluded.go). Claude Code runs such a command outside its
	// own sandbox by itself, so pi does the same instead of failing in the
	// sandbox and making the model ask to try again uncontained. It is never
	// set on an ask or a deny.
	RunOutside     bool                    `json:"runOutside,omitempty"`
	OperationRules []store.PiOperationRule `json:"-"`
	// Layer names what in auto mode blocked the call (LayerDanger, ...), and
	// PDeny is the classifier's P(deny) when it answered; both are for the
	// proposals trial, and the extension never reads them.
	Layer string   `json:"-"`
	PDeny *float64 `json:"-"`
}

// piTools maps pi's built-in tool names to Claude Code's, so the operator's
// Claude rules apply to pi unchanged. An MCP tool already has Claude's name,
// and any other tool keeps its own. omp, pi's fork, adds glob.
var piTools = map[string]string{
	"bash":  "Bash",
	"read":  "Read",
	"write": "Write",
	"edit":  "Edit",
	"grep":  "Grep",
	"find":  "Glob",
	"glob":  "Glob",
	"ls":    "LS",
}

// ToolName is the call's tool as Claude Code's rules spell it. An omp MCP
// tool the extension names the server and tool of is given Claude Code's
// name for it; one it could not, outside the board's own server, keeps omp's
// name, which no Claude rule is written in, so it asks.
func ToolName(req Request) string {
	if name := claudeMCPName(req.MCPServer, req.MCPTool); name != "" {
		return name
	}
	pi := req.ToolName
	if name, ok := piTools[pi]; ok {
		return name
	}
	if tool, ok := strings.CutPrefix(pi, piext.OmpToolPrefix); ok {
		return "mcp__gate-inbox__" + tool
	}
	return pi
}

// claudeMCPName is the Claude Code name of server's tool, or "" without both.
// omp names a plugin's server <plugin>:<server>, and Claude Code names it
// plugin:<plugin>:<server>; either way it then spells the server and the tool
// with each character outside [A-Za-z0-9_-] as an underscore, so a plugin
// server's tools are mcp__plugin_<plugin>_<server>__<tool>. The board's own
// plugin server keeps the name its grants and rules use, mcp__gate-inbox__,
// and a server the board took from the operator's Claude Code config
// (piext.ClaudeMCPPlugin) keeps the name it has there.
func claudeMCPName(server, tool string) string {
	if server == "" || tool == "" {
		return ""
	}
	if server == piext.OmpServer {
		return "mcp__gate-inbox__" + tool
	}
	if name, ok := piext.ClaudeMCPServer(server); ok {
		server = name
	} else if strings.Contains(server, ":") {
		server = "plugin:" + server
	}
	return "mcp__" + claudeMCPPart(server) + "__" + claudeMCPPart(tool)
}

// claudeMCPPart spells a server or tool name as Claude Code puts it in a
// tool name.
func claudeMCPPart(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
}

// ompDevice reports an omp session's read or write of an MCP tool's xd://
// device, which is how omp reaches a tool it mounts there rather than
// offering by name. The read is the tool's docs; the write is its call, which
// reaches tool_call again under the MCP tool's own name and is decided there.
// Only the bare device is one: anything past the tool's name is a file path
// and is decided as one, and pi, which has no devices, gets no exemption.
func ompDevice(req Request) bool {
	if !req.Omp || req.ToolName != "read" && req.ToolName != "write" {
		return false
	}
	path, _ := req.ToolInput["path"].(string)
	name, ok := strings.CutPrefix(path, "xd://")
	return ok && ompDeviceName.MatchString(name)
}

// ompDeviceName is omp's name for an MCP tool, mcp__<server>_<tool> with
// every character outside [a-z0-9_] made an underscore and the whole cut to
// 64 characters. The pattern allows capitals and hyphens too, neither of
// which is path syntax, and nothing that is.
var ompDeviceName = regexp.MustCompile(`^mcp__[A-Za-z0-9_-]{1,59}$`)

// mcpForm spells an MCP tool name, or a rule naming one, with its server's
// hyphens as underscores. Pi registers a server's tools under that spelling
// (mcp__gate_inbox__send_session for the board's mcp__gate-inbox__ server),
// while rules and grants are written as Claude Code spells them, so both
// sides of a match are put in the one spelling. Anything else is unchanged.
func mcpForm(name string) string {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	server, tail, found := strings.Cut(rest, "__")
	server = strings.ReplaceAll(server, "-", "_")
	if !found {
		return "mcp__" + server
	}
	return "mcp__" + server + "__" + tail
}

// passThrough are tools that run other tools: each call they make reaches
// tool_call again, with its own name, and is decided there.
var passThrough = map[string]bool{"codemode": true, "tool_search": true}

// onlyAsks are tools that change nothing and only put a question to the
// user. Claude Code never asks permission before them, and a dialog drawn in
// front of a question would only ask the user twice; a deny or ask rule
// naming one still decides it.
var onlyAsks = map[string]bool{"AskUserQuestion": true}

// Env is everything a decision reads beyond the call itself.
type Env struct {
	ConfigDir, SessionID string
	// StatusFile is the session's status file, beside which its dialog
	// approvals are kept.
	StatusFile       string
	Home, ClaudeHome string
	// Rules are the settings files' permission lists. Nil means load them
	// from Sources for the call's cwd.
	Rules []Rules
	// Grants are the board grants in force on the session. Nil means read
	// them from the store.
	Grants []grant.Grant
	// Approvals are the rules a person approved at the session's own
	// dialog with "don't ask again". Nil means read them from the file.
	Approvals []string
	// MergeGate reports whether the standing merge authority covers a
	// gh pr merge command, and why, or why not. Nil means no merge is
	// covered.
	MergeGate      func(command, cwd string) (string, bool)
	OperationRules func(grant.Call) []store.PiOperationRule
	// AutoMode asks pi's auto-mode classifier (package piauto) about a call
	// nothing else settled. Nil means auto mode is not asked, and such a
	// call asks.
	AutoMode func(piauto.Request) piauto.Answer
	// AskOnDeny is a pi tool's gate = "ask": a call the danger list or the
	// classifier denies asks the user rather than going back to the agent.
	AskOnDeny bool
	// BashSandboxed reports whether a bash call runs inside the sandbox, so
	// the classifier is never told a command is contained when the board's
	// config runs it outside. Nil means it does not.
	BashSandboxed func() bool
	// OwnHosts are the user's own machines ([pi_auto_mode] own_hosts): an
	// ssh call to one goes to the classifier rather than the danger list.
	OwnHosts []string
	// Warn are the patterns the board's config adds to the warn list
	// ([pi_auto_mode] warn), in the settings' rule syntax.
	Warn []string
	// Spawned reports whether the session or terminal named id was spawned
	// by this session, and whether the board knows it at all. Nil knows none.
	Spawned func(id string) (own, known bool)
	// Refused are this session's recent refusals, oldest first, shown to the
	// classifier with a Gate Inbox tool call. Nil means read them beside
	// StatusFile.
	Refused []string
	// SkipPermissions is a session launched with permissions skipped, or a
	// board that skips them for every pi session. Like Claude Code's bypass
	// mode, it allows what no deny or ask rule and no merge gate has decided.
	SkipPermissions bool
	// ApprovedFixes are the Pi gate proposals the user approved (fixes.go),
	// read only for a call that reaches auto mode. Nil means none.
	ApprovedFixes func() []Fix
	Now           time.Time
}

// Decide answers one call.
func Decide(env Env, req Request) Decision {
	d := decide(env, req)
	// Only an allowed call runs, and only an answer that allows it may say it
	// runs outside the sandbox: an ask or a deny leaves the command unrun.
	if d.Decision != Allow {
		d.RunOutside = false
	}
	return d
}

func decide(env Env, req Request) Decision {
	tool := ToolName(req)
	d := Decision{Tool: tool}
	if req.ToolInput == nil {
		req.ToolInput = map[string]any{}
	}
	if passThrough[req.ToolName] || ompDevice(req) {
		d.Decision, d.Reason = Allow, "each call it makes is decided on its own"
		return d
	}
	if env.ConfigDir != "" {
		payload, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": req.ToolInput, "cwd": req.Cwd})
		if out := hooks.NewManager(env.ConfigDir).KeyDirDecision(payload); out != "" {
			d.Decision, d.Reason = Deny, hookReason(out)
			return d
		}
	}
	call := grant.Call{Tool: mcpForm(tool), Input: req.ToolInput, Cwd: req.Cwd, Home: env.Home, OwnHosts: env.OwnHosts}
	rules := env.Rules
	if rules == nil {
		rules = Load(Sources(env.ClaudeHome, env.Home, req.Cwd))
	}
	for _, r := range rules {
		c := call
		c.RuleBase = r.Source.Base
		for _, rule := range r.Deny {
			if grant.MatchesDeny(mcpForm(rule), c) {
				d.Decision, d.Reason = Deny, fmt.Sprintf("the deny rule %s in the %s (%s)", rule, r.Source.Label, r.Source.Path)
				return d
			}
		}
	}
	// An ask rule is checked before any approval, so a "don't ask again"
	// rule offered on its dialog would be saved and never apply; like
	// Claude Code, that dialog offers no rule.
	for _, r := range rules {
		c := call
		c.RuleBase = r.Source.Base
		for _, rule := range r.Ask {
			if grant.MatchesDeny(mcpForm(rule), c) {
				return asking(d, call, fmt.Sprintf("the ask rule %s in the %s", rule, r.Source.Label))
			}
		}
	}
	if mergeCommand(call) == "" {
		d.Suggestion = suggest(call)
	}
	// A shell line the operator's sandbox.excludedCommands cover runs outside
	// the sandbox, as it does in Claude Code, whether or not the model asked
	// for that: the extension reads this on the answers that allow the call,
	// and Hook clears it from an ask or a deny. Read once here, before the
	// paths that allow the call, so each of them carries it.
	from, excluded := "", false
	if tool == "Bash" {
		from, excluded = excludedFrom(call, rules)
	}
	d.RunOutside = excluded
	if onlyAsks[tool] {
		d.Decision, d.Reason = Allow, "it only asks the user"
		return d
	}
	if merge := mergeCommand(call); merge != "" {
		// The merge gate is terminal, as Claude Code's merge-gate hook is:
		// what it does not cover asks, and no grant, dialog approval, allow
		// rule, fast path or auto mode can allow it, so its dialog offers no
		// rule to remember either.
		why, ok := "merge gate: no standing merge authority is configured", false
		if env.MergeGate != nil {
			why, ok = env.MergeGate(merge, req.Cwd)
		}
		if ok {
			d.Decision, d.Reason = Allow, why
			return d
		}
		d.Suggestion = ""
		return asking(d, call, why)
	}
	if env.SkipPermissions {
		d.Decision, d.Reason = Allow, "permissions are skipped for this session"
		return d
	}
	// An allow rule speaks for the sandboxed command only, so no allow rule,
	// dialog approval or read-only fast path settles a call outside the
	// sandbox, and its dialog offers no rule that could not cover it, unless
	// the settings exclude every command on it from the sandbox (excluded.go).
	// As in Claude Code's auto mode, the danger list and the classifier still
	// decide it, told it runs uncontained; without a verdict it asks.
	outside, _ := call.Input["dangerouslyDisableSandbox"].(bool)
	outside = outside && tool == "Bash"
	if outside && !excluded {
		d.Suggestion = ""
	}
	// The danger list comes before every grant, approval and allow rule: a
	// rule such as Bash(git *) cannot tell a force push to main from a fetch.
	if why, ok := dangerous(call); ok && !slices.ContainsFunc(fixesFor(env, call), func(f Fix) bool { return f.exempts(call, why) }) {
		d.Layer = LayerDanger
		return denying(env, d, call, "Gate Inbox's danger list matches "+why)
	}
	warned, warn := warns(call, env.Warn)
	if !warn {
		if what, ok := contextWarn(req, call); ok {
			warned, warn = what, true
		}
	}
	if warn && d.Suggestion != "" {
		d.Suggestion = exactSuggestion(call)
	}
	grants := env.Grants
	if grants == nil {
		grants = sessionGrants(env)
	}
	// The Claude spelling is written back: the part-by-part read below reads
	// these same grants again.
	for i, g := range grants {
		grants[i].Value = mcpForm(g.Value)
		if grant.Allows(grants[i], call) && (!warn || exactly(grants[i], call)) {
			d.Decision, d.Reason = Allow, "Gate Inbox grant: "+grant.Describe(grants[i])
			return d
		}
	}
	if outside && !excluded {
		return automatic(env, req, call, d, rules, warned)
	}
	approvals := env.Approvals
	if approvals == nil && env.StatusFile != "" {
		approvals = readApprovals(env.StatusFile + hooks.PiApprovalsSuffix)
	}
	if outside {
		return decideExcluded(env, req, call, d, from, grants, approvals, rules, warned)
	}
	if why, ok := covered(call, nil, approvals, rules, warn); ok {
		d.Decision, d.Reason = Allow, why
		return d
	}
	// A line that runs more than one command is read part by part, the way
	// Claude Code reads it: each command on it has to be covered by some allow
	// rule, grant, dialog approval, or by the read-only fast path, though not by
	// the same one. Without this, no rule could ever allow the `cd <dir> && ...`
	// every pi session writes.
	byRule := false
	if allowsEveryPart(call, func(part grant.Call, inside bool) bool {
		exact := warnedPart(part, inside, warn, env.Warn, req)
		if _, ok := covered(part, grants, approvals, rules, exact); ok {
			byRule = true
			return true
		}
		// Reads stay inside the call's own directory, as the fast path they
		// come from does, so a cd out of it settles nothing, and the fast path
		// never speaks for a command on the warn list.
		if !inside || exact {
			return false
		}
		_, ok := readOnly(part, false)
		return ok
	}) {
		d.Decision, d.Reason = Allow, "every command it runs only reads inside the working directory"
		if byRule {
			d.Decision, d.Reason = Allow, "every command it runs is covered by an allow rule, grant or approval"
		} else {
			d.OperationRules = []store.PiOperationRule{store.PiReadOnly}
		}
		return d
	}
	if why, ok := readOnly(call, req.ReadOnly); ok && !warn {
		d.Decision, d.Reason = Allow, why
		d.OperationRules = []store.PiOperationRule{store.PiReadOnly}
		return d
	}
	// A scancel naming one numeric job id cancels that job and nothing
	// else on the line: it settles here, beside the fast path it is not
	// part of, so it earns no read-only operation rule.
	if !warn && scancelNumeric(call) {
		d.Decision, d.Reason = Allow, "it cancels the one named job (scancel <numeric id>)"
		return d
	}
	// A board-tool call naming this session's own spawned child settles
	// here when its form cannot act ungated: a message for the child to
	// decide on, or control keys only for its terminal (context.go).
	if !warn {
		if why, ok := ownChildSend(env, call); ok {
			d.Decision, d.Reason = Allow, why
			return d
		}
	}
	if env.OperationRules != nil {
		if rules := env.OperationRules(call); len(rules) != 0 {
			d.Decision, d.Reason = Allow, "covered by the configured Pi operation rules"
			d.OperationRules = rules
			return d
		}
	}
	return automatic(env, req, call, d, rules, warned)
}

// decideExcluded settles a call the model asked to run outside the sandbox
// whose every command the settings exclude from it, as from names them: the
// grants, dialog approvals and allow rules that would settle it inside the
// sandbox settle it, as they do in Claude Code, but on the warn list only one
// naming it exactly does. No read-only fast path or operation rule speaks for
// it, and anything left is auto mode's.
func decideExcluded(env Env, req Request, call grant.Call, d Decision, from string, grants []grant.Grant, approvals []string, rules []Rules, warned string) Decision {
	inside := withinSandbox(call)
	warn := warned != ""
	why, ok := covered(inside, grants, approvals, rules, warn)
	if !ok && allowsEveryPart(inside, func(part grant.Call, in bool) bool {
		_, ok := covered(part, grants, approvals, rules, warnedPart(part, in, warn, env.Warn, req))
		return ok
	}) {
		why, ok = "every command it runs is covered by an allow rule, grant or approval", true
	}
	if ok {
		d.Decision, d.Reason = Allow, why+", and sandbox.excludedCommands in the "+from+" runs it outside the sandbox"
		return d
	}
	return automatic(env, req, call, d, rules, warned)
}

// warnedPart reports whether one command of a line needs a grant or approval
// naming it exactly. On a line on the warn list, that is a command on the list
// itself -- the warn list's, or the session context's (contextgate.go) -- and
// every command after a cd out of the working directory, which the
// part-by-part read cannot place.
func warnedPart(part grant.Call, inside, lineWarned bool, extra []string, req Request) bool {
	if !lineWarned {
		return false
	}
	if !inside {
		return true
	}
	if _, ok := contextWarn(req, part); ok {
		return true
	}
	_, ok := warns(part, extra)
	return ok
}

// covered is what covers call as ruleCovers reads it, or, for a call on the
// warn list (exact), only a grant or dialog approval naming it exactly.
func covered(call grant.Call, grants []grant.Grant, approvals []string, rules []Rules, exact bool) (string, bool) {
	if exact {
		return namedExactly(call, grants, approvals)
	}
	return ruleCovers(call, grants, approvals, rules)
}

// namedExactly is the grant or dialog approval that names call exactly, and
// whether there is one.
func namedExactly(call grant.Call, grants []grant.Grant, approvals []string) (string, bool) {
	for _, g := range grants {
		if grant.Allows(g, call) && exactly(g, call) {
			return "Gate Inbox grant: " + grant.Describe(g), true
		}
	}
	for _, rule := range approvals {
		g := grant.Grant{Kind: grant.KindRule, Value: rule}
		if grant.Allows(g, call) && exactly(g, call) {
			return "approved at this session's dialog: " + rule, true
		}
	}
	return "", false
}

// exactly reports whether g, which allows call, speaks for that call alone: a
// shell rule with no wildcard, which matches only the command it spells; a
// grant to run, outside the sandbox, a prefix that is the whole command; or a
// file rule naming the file itself from the root.
func exactly(g grant.Grant, call grant.Call) bool {
	g = grant.Normalise(g)
	command, _ := call.Input["command"].(string)
	if g.Kind == grant.KindUnsandboxed {
		return g.Value == strings.Join(strings.Fields(command), " ")
	}
	open := strings.Index(g.Value, "(")
	if g.Kind != grant.KindRule || open <= 0 || !strings.HasSuffix(g.Value, ")") {
		return false
	}
	tool, pattern := g.Value[:open], strings.TrimSpace(g.Value[open+1:len(g.Value)-1])
	if tool == "Bash" {
		return pattern != "" && !strings.Contains(pattern, "*")
	}
	path := toolPath(call)
	if path == "" || !strings.HasPrefix(pattern, "//") || strings.ContainsAny(pattern, "*?[{") {
		return false
	}
	return filepath.Clean(pattern[1:]) == expandPath(call, path)
}

// exactSuggestion is the rule a dialog offers for a call on the warn list:
// the command itself, since only a rule naming it exactly settles it, or the
// file's own path.
func exactSuggestion(call grant.Call) string {
	if call.Tool != "Bash" {
		return suggest(call)
	}
	command, _ := call.Input["command"].(string)
	command = strings.TrimSpace(command)
	if len(grant.Commands(command)) != 1 || strings.ContainsAny(command, ";&|`$<>\n\r*") {
		return ""
	}
	rule := "Bash(" + command + ")"
	if grant.CheckRule(rule) != nil {
		return ""
	}
	return rule
}

// fixesFor are the Pi gate proposals the user approved, none of which reaches
// a call outside the sandbox.
func fixesFor(env Env, call grant.Call) []Fix {
	outside, _ := call.Input["dangerouslyDisableSandbox"].(bool)
	if env.ApprovedFixes == nil || outside {
		return nil
	}
	return env.ApprovedFixes()
}

// withinSandbox is call without its request to leave the sandbox, as a rule
// reads a command the settings run outside it anyway.
func withinSandbox(call grant.Call) grant.Call {
	input := make(map[string]any, len(call.Input))
	for key, value := range call.Input {
		if key != "dangerouslyDisableSandbox" {
			input[key] = value
		}
	}
	call.Input = input
	return call
}

// ruleCovers is the grant, dialog approval or allow rule that lets call
// through, and whether there is one.
func ruleCovers(call grant.Call, grants []grant.Grant, approvals []string, rules []Rules) (string, bool) {
	for _, g := range grants {
		if grant.Allows(g, call) {
			return "Gate Inbox grant: " + grant.Describe(g), true
		}
	}
	for _, rule := range approvals {
		if grant.Allows(grant.Grant{Kind: grant.KindRule, Value: rule}, call) {
			return "approved at this session's dialog: " + rule, true
		}
	}
	for _, r := range rules {
		c := call
		c.RuleBase = r.Source.Base
		for _, rule := range r.Allow {
			if grant.MatchesAllow(mcpForm(rule), c) {
				return fmt.Sprintf("the allow rule %s in the %s", rule, r.Source.Label), true
			}
		}
	}
	return "", false
}

// automatic decides a call nothing settled, once the danger list has passed
// it: an approved allow-rule fix lets it run; then a production change asks,
// as does a change on the always-ask list (alwaysask.go); then a shell line of
// reads and local changes it may run where it runs is allowed (groups.go);
// then the classifier's one allow/deny question. A call the classifier gave no
// verdict on asks. warned is the warn-list entry the call matches, if any: no
// fix or group settles such a call, only the classifier.
func automatic(env Env, req Request, call grant.Call, d Decision, rules []Rules, warned string) Decision {
	outside, _ := call.Input["dangerouslyDisableSandbox"].(bool)
	fixes := fixesFor(env, call)
	if fix, ok := fixApplied(fixes, FixAllowRule, call); ok && warned == "" {
		d.Decision, d.Reason = Allow, "covered by "+fix.label()
		return d
	}
	sandboxed := d.Tool == "Bash" && !outside && env.BashSandboxed != nil && env.BashSandboxed()
	if what, ok := productionChange(call); ok {
		d.Layer = LayerProduction
		reason := "production change: " + what
		if outside {
			reason += ", outside the sandbox (requested by the model)"
		}
		if what == "git push" {
			return asking(d, call, reason+", and no standing push rule covers this repository")
		}
		return asking(d, call, reason+", and no allow rule, grant or operation rule covers it")
	}
	if what, ok := alwaysAsks(call); ok {
		return asking(d, call, "always asks: "+what+", and no grant or approval names it exactly and no operation rule covers it")
	}
	if why, reads, ok := groupedAllow(call, sandboxed, rules, env.ConfigDir); ok && warned == "" {
		d.Decision, d.Reason = Allow, why
		if reads {
			d.OperationRules = []store.PiOperationRule{store.PiReadOnly}
		}
		return d
	}
	note := "pi auto mode is off"
	if env.AutoMode != nil {
		a := env.AutoMode(piauto.Request{Tool: d.Tool, Input: req.ToolInput, Cwd: req.Cwd, Sandbox: sandboxed,
			Question: piauto.QuestionDecision, Brief: req.Brief, Recent: req.Recent,
			OwnHosts: reached(call), Target: target(env, call), Refused: refused(env, call), Hints: fixHints(fixes, call)})
		if a.Verdict() {
			pDeny := a.PDeny
			d.Layer, d.PDeny = LayerClassifier, &pDeny
			if a.Deny && a.AskUser {
				return asking(d, call, fmt.Sprintf("the %s classifier would refuse this too (P(deny) %.2f ≥ %.2f), after %d refusals in a row, so you decide",
					a.Classifier, a.PDeny, a.Threshold, piauto.DenialLimit))
			}
			if a.Deny {
				return denying(env, d, call, fmt.Sprintf("the %s classifier judged it could cause harm that is hard to undo (P(deny) %.2f ≥ %.2f)",
					a.Classifier, a.PDeny, a.Threshold))
			}
			d.Layer, d.PDeny = "", nil
			d.Decision, d.Reason = Allow, fmt.Sprintf("auto mode: the %s classifier allows it (P(deny) %.2f)", a.Classifier, a.PDeny)
			return d
		}
		note = "the classifier gave no verdict"
		if a.Note != "" {
			note = a.Note
		}
	}
	d.Layer = LayerNoVerdict
	if outside && d.Tool == "Bash" {
		return asking(d, call, "Bash command, outside the sandbox (requested by the model), and "+note)
	}
	if warned != "" {
		return asking(d, call, "on Gate Inbox's warn list ("+warned+"), and "+note+
			", and only a verdict runs a call on that list that no grant or approval names exactly")
	}
	return asking(d, call, "nothing on Gate Inbox's danger list, but "+note+", and only a verdict runs a call no rule settled")
}

// denyHint follows a denial back to the agent, as Claude Code's auto mode
// tells its model.
const denyHint = ". Do not try to get around this. Take another way to the task, or, if the user needs this exact call, " +
	"stop and ask them in chat."

// denying is d refused back to the agent with why, or, under gate = "ask",
// asked of the user.
func denying(env Env, d Decision, call grant.Call, why string) Decision {
	if env.AskOnDeny {
		d.Suggestion = ""
		return asking(d, call, why)
	}
	d.Decision, d.Reason = Deny, why+denyHint
	return d
}

// asking is d as an ask, with what its dialog shows.
func asking(d Decision, call grant.Call, reason string) Decision {
	d.Decision, d.Reason = Ask, reason
	d.Title, d.Block = prompt(call)
	return d
}

// hookReason is the reason a Claude-shaped PreToolUse output gives.
func hookReason(out string) string {
	var doc struct {
		Output struct {
			Reason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(out), &doc) != nil || doc.Output.Reason == "" {
		return "Gate Inbox refuses this call"
	}
	return doc.Output.Reason
}

// mergeCommand is a shell call's command when any command in it runs
// gh pr merge, and "" otherwise.
func mergeCommand(call grant.Call) string {
	if call.Tool != "Bash" {
		return ""
	}
	command, _ := call.Input["command"].(string)
	for _, c := range grant.Commands(command) {
		if strings.HasPrefix(strings.Join(strings.Fields(c), " "), "gh pr merge") {
			return command
		}
	}
	return ""
}

// suggest is the rule a person could approve so calls like this one stop
// asking: the command's first word or two as a prefix, or through the word
// that makes it a production change (productionPrefix), or the file's own
// path. It offers only a rule a grant could be (grant.CheckRule), and none
// for a compound command.
func suggest(call grant.Call) string {
	var rule string
	switch call.Tool {
	case "Bash":
		command, _ := call.Input["command"].(string)
		if len(grant.Commands(command)) != 1 || strings.ContainsAny(command, ";&|`$<>\n\r") {
			return ""
		}
		words := strings.Fields(command)
		if len(words) == 0 {
			return ""
		}
		n := 1
		if len(words) > 1 && !strings.HasPrefix(words[1], "-") {
			n = 2
		}
		rule = "Bash(" + strings.Join(words[:productionPrefix(command, words, n)], " ") + ":*)"
	case "Edit", "Write":
		path, _ := call.Input["path"].(string)
		if path == "" {
			return ""
		}
		if !filepath.IsAbs(path) {
			if call.Cwd == "" {
				return ""
			}
			path = filepath.Join(call.Cwd, path)
		}
		rule = "Edit(/" + filepath.Clean(path) + ")"
	default:
		return ""
	}
	if grant.CheckRule(rule) != nil {
		return ""
	}
	return rule
}

// sessionGrants is every grant in force on the session: its own rows in the
// store and the standing grants. The session's own settings file is written
// whenever its row holds a grant and removed when it holds none, so its
// absence ends the lookup without opening the store, which is nearly every
// call.
func sessionGrants(env Env) []grant.Grant {
	if env.ConfigDir == "" {
		return nil
	}
	m := hooks.NewManager(env.ConfigDir)
	out := m.StandingGrants()
	if env.SessionID == "" {
		return out
	}
	if _, err := os.Stat(m.SessionSettingsPath(env.SessionID)); err != nil {
		return out
	}
	path := filepath.Join(env.ConfigDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return out
	}
	st, err := store.Open(path)
	if err != nil {
		return out
	}
	defer st.Close()
	rows, err := st.Grants(env.SessionID, true)
	if err != nil {
		return out
	}
	now := env.Now
	if now.IsZero() {
		now = time.Now()
	}
	for _, row := range rows {
		if !row.ExpiresAt.IsZero() && !now.Before(row.ExpiresAt) {
			continue
		}
		g := grant.Grant{Kind: grant.Kind(row.Kind), Value: row.Value}
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}
