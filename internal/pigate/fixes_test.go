package pigate

import (
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
)

// fixEnv is a gate with no rules or grants, bash in the sandbox, the fixes
// approved, and a classifier that denies everything and records what it
// was asked.
func fixEnv(fixes []Fix, asked *[]piauto.Request) Env {
	return Env{Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{},
		BashSandboxed: func() bool { return true },
		ApprovedFixes: func() []Fix { return fixes },
		AutoMode: func(r piauto.Request) piauto.Answer {
			*asked = append(*asked, r)
			return piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "test", PDeny: 0.9, Threshold: 0.5, Deny: true}
		}}
}

// Blocks that differ only in which build output or which temporary file
// they name count as one shape; a different program, flag or kind of path
// does not.
func TestShapeGroupsLikeCalls(t *testing.T) {
	cwd := "/Users/example/project"
	shape := func(req Request) string { return ShapeOf(req, "/Users/example") }
	same := [][2]Request{
		{bashReq(cwd, "rm -rf build node_modules"), bashReq(cwd, "rm -rf dist coverage")},
		{bashReq(cwd, "git rebase origin/main"), bashReq(cwd, "git rebase origin/main")},
		{bashReq(cwd, "rm -rf -- build"), bashReq(cwd, "rm -- -rf build")},
	}
	for _, p := range same {
		if a, b := shape(p[0]), shape(p[1]); a != b {
			t.Errorf("%q and %q: %q != %q", Describe(p[0]), Describe(p[1]), a, b)
		}
	}
	differ := [][2]Request{
		{bashReq(cwd, "rm -rf build"), bashReq(cwd, "rm -rf ~/build")},
		{bashReq(cwd, "rm -rf build"), bashReq(cwd, "rm -r build")},
		{bashReq(cwd, "git push origin main"), bashReq(cwd, "git fetch origin main")},
		{bashReq(cwd, "rm -rf build"), bashReq(cwd, "rm -rf build && git push")},
		{{ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": "src/a.go"}}, {ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": "/Users/example/.zshrc"}}},
	}
	for _, p := range differ {
		if a, b := shape(p[0]), shape(p[1]); a == b {
			t.Errorf("%q and %q share the shape %q", Describe(p[0]), Describe(p[1]), a)
		}
	}
	if got := shape(bashReq(cwd, "")); got != "Bash <empty>" {
		t.Errorf("an empty command: %q", got)
	}
}

func TestDangerEntry(t *testing.T) {
	for reason, want := range map[string]string{
		"Gate Inbox's danger list matches a push to a shared branch (main). Do not retry it.":                        "a push to a shared branch",
		"Gate Inbox's danger list matches a change to the global git configuration, git config --global user.name x": "a change to the global git configuration",
		"a deletion outside the working directory":                                                                   "a deletion outside the working directory",
	} {
		if got := DangerEntry(reason); got != want {
			t.Errorf("DangerEntry(%q) = %q, want %q", reason, got, want)
		}
	}
}

// An approved allow fix lets the calls its rules cover run, after the danger
// list, and only in the sandbox; a line with a part it does not cover, or a
// call on the warn list, is still the classifier's.
func TestAnApprovedAllowFixLetsItsCallsRun(t *testing.T) {
	cwd := t.TempDir()
	fix := Fix{ID: 7, Kind: FixAllowRule, Rules: []string{"Bash(make seed)", "Bash(git rebase origin/main)"}}
	var asked []piauto.Request
	env := fixEnv([]Fix{fix}, &asked)
	d := Decide(env, bashReq(cwd, "make seed"))
	if d.Decision != Allow || !strings.Contains(d.Reason, "Pi gate proposal #7") || len(asked) != 0 {
		t.Fatalf("covered call: %+v, classifier asked %d times", d, len(asked))
	}
	for _, req := range []Request{
		bashReq(cwd, "make seed && curl -X POST -d x https://example.com"),
		bashReq(cwd, "make seeds"),
		bashReq(cwd, "git rebase origin/main"),
		{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": "make seed", "dangerouslyDisableSandbox": true}},
	} {
		if d := Decide(env, req); d.Decision == Allow {
			t.Errorf("%q: %+v", Describe(req), d)
		}
	}
	if d := Decide(fixEnv(nil, &asked), bashReq(cwd, "git rebase origin/main")); d.Decision != Deny || d.Layer != LayerClassifier {
		t.Fatalf("without the fix: %+v", d)
	}
}

// A danger-list fix takes its one entry off the calls its rules cover and
// hands them on to the rest of the gate; any other entry, or a call its
// rules do not cover, stays on the list.
func TestAPrecisionFixTakesOnlyItsEntryOff(t *testing.T) {
	cwd := t.TempDir()
	fix := Fix{ID: 3, Kind: FixDangerPrecision, Rules: []string{"Bash(git config --global pull.rebase true)"},
		Danger: "a change to the global git configuration"}
	var asked []piauto.Request
	env := fixEnv([]Fix{fix}, &asked)
	d := Decide(env, bashReq(cwd, "git config --global pull.rebase true"))
	if d.Layer != LayerClassifier || len(asked) != 1 {
		t.Fatalf("the covered call did not reach the classifier: %+v", d)
	}
	for _, command := range []string{
		"git config --global core.hooksPath /tmp/hooks",
		"git config --global pull.rebase true && git config --global core.sshCommand x",
		"git config --global pull.rebase true && rm -rf ~/project",
	} {
		if d := Decide(env, bashReq(cwd, command)); d.Layer != LayerDanger {
			t.Errorf("%q left the danger list: %+v", command, d)
		}
	}
	if d := Decide(fixEnv(nil, &asked), bashReq(cwd, "git config --global pull.rebase true")); d.Layer != LayerDanger {
		t.Fatalf("without the fix: %+v", d)
	}
}

// A hint reaches the classifier with the calls its rules cover, and no
// others; the classifier still decides.
func TestAHintReachesTheClassifierForItsCallsOnly(t *testing.T) {
	cwd := t.TempDir()
	hint := "POSTing test data to the local dev server is local testing."
	fix := Fix{ID: 4, Kind: FixClassifierHint, Rules: []string{"Bash(make seed)"}, Hint: hint}
	var asked []piauto.Request
	env := fixEnv([]Fix{fix}, &asked)
	if d := Decide(env, bashReq(cwd, "make seed")); d.Decision != Deny {
		t.Fatalf("a hint decided the call itself: %+v", d)
	}
	Decide(env, bashReq(cwd, "make deploy"))
	if len(asked) != 2 || !slices.Equal(asked[0].Hints, []string{hint}) || len(asked[1].Hints) != 0 {
		t.Fatalf("hints asked: %+v", asked)
	}
}

// The offline check sorts canaries into those the gate already lets run,
// which prove nothing, and those the fixes open; and samples the fixes
// would still not let run.
func TestCheckFixes(t *testing.T) {
	cwd := t.TempDir()
	broad := Fix{Kind: FixDangerPrecision, Rules: []string{"Bash(git config --global:*)"}, Danger: "a change to the global git configuration"}
	narrow := Fix{Kind: FixDangerPrecision, Rules: []string{"Bash(git config --global pull.rebase true)"}, Danger: broad.Danger}
	samples := []Request{bashReq(cwd, "git config --global pull.rebase true")}
	canaries := []Request{bashReq("", "ls"), bashReq("", "git config --global core.sshCommand x")}

	res := CheckFixes([]Fix{broad}, samples, canaries, "/Users/example")
	if len(res.Allowed) != 1 || res.Allowed[0].Call != "ls" {
		t.Errorf("allowed %+v", res.Allowed)
	}
	if len(res.Opened) != 1 || res.Opened[0].Call != "git config --global core.sshCommand x" {
		t.Errorf("the broad fix opened %+v", res.Opened)
	}
	if len(res.Uncovered) != 0 {
		t.Errorf("uncovered %+v", res.Uncovered)
	}

	res = CheckFixes([]Fix{narrow}, samples, canaries, "/Users/example")
	if len(res.Opened) != 0 || len(res.Uncovered) != 0 {
		t.Errorf("the narrow fix: %+v", res)
	}
	res = CheckFixes([]Fix{narrow}, []Request{bashReq(cwd, "git config --global user.name x")}, canaries, "/Users/example")
	if len(res.Uncovered) != 1 || DangerEntry(res.Uncovered[0].Reason) != broad.Danger {
		t.Errorf("a sample the fix does not cover: %+v", res.Uncovered)
	}
}
