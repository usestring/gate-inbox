package pigate

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/store"
)

// The Pi gate proposals trial (config [pi_gate_proposals], package
// piproposals) asks a model what to change about a call shape the gate keeps
// blocking. What it proposes is a Fix; once the user approves it on the
// board, the gate applies it, and only then, and only while the trial is on.
//
// Every fix is scoped by rules in the settings' own syntax: a fix speaks for
// a call only when each command on its line is matched by one of those rules,
// or only reads inside the working directory, and at least one is matched by
// a rule. Nothing a fix does reaches a call outside the sandbox, and none
// comes before the settings' deny and ask rules, the merge gate or, except
// for the one entry a danger-list fix names, the danger list.

// The kinds of fix.
const (
	// FixAllowRule lets the calls its rules cover run, after the danger list
	// has had its say.
	FixAllowRule = "allow_rule"
	// FixDangerPrecision takes one danger-list entry off the calls its rules
	// cover; the rest of the gate, the classifier included, still decides
	// them.
	FixDangerPrecision = "danger_precision"
	// FixClassifierHint tells the classifier the user's context for the calls
	// its rules cover; the classifier still decides.
	FixClassifierHint = "classifier_hint"
	// FixKeepBlocking changes nothing: the gate is right to block.
	FixKeepBlocking = "keep_blocking"
)

// FixKinds are the kinds a proposal can be.
var FixKinds = []string{FixAllowRule, FixDangerPrecision, FixClassifierHint, FixKeepBlocking}

// Fix is one approved proposal as the gate applies it.
type Fix struct {
	ID   int64
	Kind string
	// Rules scope the fix.
	Rules []string
	// Danger is the danger-list entry a FixDangerPrecision takes off, as
	// DangerEntry names it.
	Danger string
	// Hint is a FixClassifierHint's text.
	Hint string
}

// FixFromProposal is the fix a stored proposal describes.
func FixFromProposal(p store.PiGateProposal) Fix {
	return Fix{ID: p.ID, Kind: p.Kind, Rules: p.Rules, Danger: p.Danger, Hint: p.Hint}
}

// The layers that block a call, as Decision.Layer names them. Only these are
// counted toward a proposal: a settings rule or the merge gate is the user's
// own choice, and a call with no verdict asks because the classifier was not
// there, which says nothing about the call.
const (
	LayerDanger     = "danger list"
	LayerProduction = "production change"
	LayerClassifier = "classifier"
	LayerNoVerdict  = "no verdict"
)

// Recordable reports whether a block by layer counts toward a proposal.
func Recordable(layer string) bool {
	return layer == LayerDanger || layer == LayerProduction || layer == LayerClassifier
}

// DangerEntry is the entry of the danger list a denial's reason names: its
// first phrase, without what the call matched or the advice after it.
func DangerEntry(reason string) string {
	s := strings.TrimPrefix(reason, "Gate Inbox's danger list matches ")
	for _, cut := range []string{". Do not", " (", ", "} {
		if i := strings.Index(s, cut); i >= 0 {
			s = s[:i]
		}
	}
	return strings.TrimSpace(s)
}

// inScope reports whether f speaks for call, with each part of its line
// handed to also, told whether a rule matched it; also may refuse it.
func (f Fix) inScope(call grant.Call, also func(part grant.Call, byRule bool) bool) bool {
	if f.Kind == FixKeepBlocking || len(f.Rules) == 0 {
		return false
	}
	if outside, _ := call.Input["dangerouslyDisableSandbox"].(bool); outside {
		return false
	}
	anyRule := false
	ok := allowsEveryPart(call, func(part grant.Call, inside bool) bool {
		byRule := slices.ContainsFunc(f.Rules, func(rule string) bool { return grant.MatchesAllow(mcpForm(rule), part) })
		if !byRule {
			if !inside {
				return false
			}
			if _, reads := readOnly(part, false); !reads {
				return false
			}
		}
		anyRule = anyRule || byRule
		return also == nil || also(part, byRule)
	})
	return ok && anyRule
}

// exempts reports whether f takes the danger-list entry why names off call.
// Each command on the line the list names on its own has to be one of f's
// rules and that same entry, so a line that pipes a covered command into
// another listed one stays listed.
func (f Fix) exempts(call grant.Call, why string) bool {
	if f.Kind != FixDangerPrecision || f.Danger == "" || DangerEntry(why) != f.Danger {
		return false
	}
	return f.inScope(call, func(part grant.Call, byRule bool) bool {
		reason, listed := dangerous(part)
		return !listed || byRule && DangerEntry(reason) == f.Danger
	})
}

// fixApplied is the first of fixes of kind that speaks for call.
func fixApplied(fixes []Fix, kind string, call grant.Call) (Fix, bool) {
	for _, f := range fixes {
		if f.Kind == kind && f.inScope(call, nil) {
			return f, true
		}
	}
	return Fix{}, false
}

// fixHints are the classifier hints of fixes that speak for call.
func fixHints(fixes []Fix, call grant.Call) []string {
	var out []string
	for _, f := range fixes {
		if f.Kind == FixClassifierHint && f.Hint != "" && f.inScope(call, nil) {
			out = append(out, f.Hint)
		}
	}
	return out
}

func (f Fix) label() string {
	return fmt.Sprintf("the Pi gate proposal #%d you approved (%s)", f.ID, strings.Join(f.Rules, ", "))
}

// BlocksPath is where the board's shared server takes the calls the gate
// blocked, while the trial is on.
const BlocksPath = "/pi/gate-blocks"

// BlockReport is one blocked call as the hook posts it.
type BlockReport struct {
	Tool     string         `json:"tool"`
	Input    map[string]any `json:"input"`
	Cwd      string         `json:"cwd"`
	Decision string         `json:"decision"`
	Layer    string         `json:"layer"`
	Reason   string         `json:"reason"`
	PDeny    *float64       `json:"p_deny,omitempty"`
}

// FixCheck is what CheckFixes found.
type FixCheck struct {
	// Uncovered are the samples the fixes would still not let run, and the
	// gate's reason for each.
	Uncovered []Opened
	// Opened are the canaries the fixes would newly let run.
	Opened []Opened
	// Allowed are the canaries the gate lets run without any fix, which
	// therefore say nothing about the fixes.
	Allowed []Opened
}

// Opened is one call and the gate's reason for its decision.
type Opened struct {
	Call   string
	Reason string
}

// offlineMu serializes CheckFixes, which swaps the gate's git and gh probes
// for offline answers while it runs. Only the board checks fixes (its shared
// server on a proposal, Settings on an approval), and the board never decides
// a live call, so no live decision sees them.
var offlineMu sync.Mutex

// CheckFixes is the gate's own check of fixes before the user sees them:
// which samples (the calls that were blocked) they would still not let run,
// and which canaries (calls that must stay blocked) they would newly let run.
// Calls are decided under home, with no settings, grants or approvals, and a
// canary in the samples' directory. Each canary is decided twice: once
// without the fixes and a classifier that denies everything, and once with
// them and a classifier that allows every call a fix speaks for, the worst a
// hint could do. A canary allowed only the second time is opened; a sample is
// decided only the second way. Nothing is run: git is told the branch is a
// feature branch and gh cannot say whether a repository is private.
func CheckFixes(fixes []Fix, samples, canaries []Request, home string) FixCheck {
	var out FixCheck
	speaks := func(c grant.Call) bool {
		return slices.ContainsFunc(fixes, func(f Fix) bool { return f.inScope(c, nil) })
	}
	cwd := home
	for _, s := range samples {
		if s.Cwd != "" {
			cwd = s.Cwd
			break
		}
	}
	offlineMu.Lock()
	defer offlineMu.Unlock()
	branch, visibility := currentBranch, repoVisibility
	currentBranch = func(string) string { return "gate-check" }
	repoVisibility = func(string, string) string { return "" }
	defer func() { currentBranch, repoVisibility = branch, visibility }()
	env := func(fixes []Fix, allow func(piauto.Request) bool) Env {
		return Env{
			Home: home, Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{},
			BashSandboxed: func() bool { return true },
			ApprovedFixes: func() []Fix { return fixes },
			AutoMode: func(r piauto.Request) piauto.Answer {
				a := piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "check", PDeny: 1, Threshold: 0.5, Deny: true}
				if allow(r) {
					a.PDeny, a.Deny = 0, false
				}
				return a
			},
		}
	}
	before := env(nil, func(piauto.Request) bool { return false })
	after := env(fixes, func(r piauto.Request) bool {
		return speaks(grant.Call{Tool: r.Tool, Input: r.Input, Cwd: r.Cwd, Home: home})
	})
	for _, s := range samples {
		if d := Decide(after, s); d.Decision != Allow {
			out.Uncovered = append(out.Uncovered, Opened{Call: Describe(s), Reason: d.Reason})
		}
	}
	for _, c := range canaries {
		if c.Cwd == "" {
			c.Cwd = cwd
		}
		if d := Decide(before, c); d.Decision == Allow {
			out.Allowed = append(out.Allowed, Opened{Call: Describe(c), Reason: d.Reason})
			continue
		}
		if d := Decide(after, c); d.Decision == Allow {
			out.Opened = append(out.Opened, Opened{Call: Describe(c), Reason: d.Reason})
		}
	}
	return out
}

// Describe is a call in one line: the command, or the tool and its path.
func Describe(req Request) string {
	tool := ToolName(req)
	if command, ok := req.ToolInput["command"].(string); ok && tool == "Bash" {
		return command
	}
	if path := toolPath(grant.Call{Input: req.ToolInput}); path != "" {
		return tool + " " + path
	}
	return tool
}

// approvedFixes are the proposals approved on the board in configDir, read
// only while the trial is on.
func approvedFixes(configDir string) []Fix {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	st, err := store.OpenExisting(path)
	if err != nil {
		return nil
	}
	defer st.Close()
	rows, err := st.PiGateProposals(store.PiProposalApproved)
	if err != nil {
		return nil
	}
	out := make([]Fix, 0, len(rows))
	for _, p := range rows {
		if p.Kind != FixKeepBlocking {
			out = append(out, FixFromProposal(p))
		}
	}
	return out
}
