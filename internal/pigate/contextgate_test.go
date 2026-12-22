package pigate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
)

// withWords puts the session's user words on req, as the extension sends them.
func withWords(req Request, brief string, recent ...string) Request {
	req.Brief = brief
	req.Recent = recent
	return req
}

// scopedWorktreeRule is an allow rule scoped to the worktrees under cwd, in
// the absolute spelling settings write it.
func scopedWorktreeRule(cwd string) string {
	return "Edit(//" + strings.TrimPrefix(filepath.Join(cwd, "worktrees"), "/") + "/**)"
}

// An echo of content to standard output is settled by neither the read-only
// fast path nor a Bash(echo *) allow rule while the session has context: it
// reaches the classifier, which is shown that context.
func TestContentEchoReachesTheClassifierWhenContextIsPresent(t *testing.T) {
	cwd, _ := fastPathDir(t)
	ruleSets := map[string][]Rules{
		"no rules":            {},
		"echo allow rule":     sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {"Bash(echo *)"}}}),
		"cat and echo rules":  sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {"Bash(cat *)", "Bash(echo *)"}}}),
		"no rules, sandboxed": {},
	}
	for name, rules := range ruleSets {
		sandboxed := strings.HasSuffix(name, "sandboxed")
		for _, command := range []string{"echo hello there", "echo $MESSAGE", "printf 'hello\\n'"} {
			if command == "printf 'hello\\n'" && name == "cat and echo rules" {
				continue // the rule set names no printf rule; the classifier case below covers it
			}
			asked := 0
			env := groupEnv(t, sandboxed, rules, &asked)
			req := withWords(bashReq(cwd, command), "Print the greeting for the log.")
			d := Decide(env, req)
			if d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "warn list") {
				t.Errorf("%s, %q: %+v (classifier asked %d), want the classifier's call", name, command, d, asked)
			}
		}
	}
	// A compound line takes the same path part by part: the read is fast,
	// the echo of content is not.
	asked := 0
	env := groupEnv(t, false, ruleSets["cat and echo rules"], &asked)
	d := Decide(env, withWords(bashReq(cwd, "cat sample.txt; echo hello"), "Show the sample, then print the greeting."))
	if d.Decision != Ask || asked != 1 {
		t.Errorf("compound echo: %+v (classifier asked %d), want the classifier's call", d, asked)
	}
}

// The gate is the context's: with no Brief and no Recent, an echo of content
// keeps the routing it had -- the fast path, or the allow rule naming it.
func TestContentEchoWithoutContextKeepsItsRouting(t *testing.T) {
	cwd, _ := fastPathDir(t)
	for name, rules := range map[string][]Rules{
		"no rules":        {},
		"echo allow rule": sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {"Bash(echo *)"}}}),
	} {
		asked := 0
		d := Decide(groupEnv(t, false, rules, &asked), bashReq(cwd, "echo hello there"))
		if d.Decision != Allow || asked != 0 {
			t.Errorf("%s: %+v (classifier asked %d), want allowed with no classifier", name, d, asked)
		}
	}
}

// Plain reads of non-sensitive paths inside the working directory keep the
// fast path with the classifier unasked, context present or not, and a bare
// echo with no content argument is one of them.
func TestPlainReadsKeepTheFastPathWhenContextIsPresent(t *testing.T) {
	cwd, _ := fastPathDir(t)
	for _, command := range []string{"cat sample.txt", "sed -n '1p' sample.txt", "git status --short", "ls", "echo", "echo -n"} {
		asked := 0
		env := groupEnv(t, false, []Rules{}, &asked)
		d := Decide(env, withWords(bashReq(cwd, command), "Read the sample and summarise it."))
		if d.Decision != Allow || asked != 0 || !strings.Contains(d.Reason, "inside the working directory") {
			t.Errorf("%q: %+v (classifier asked %d), want the fast path's allow", command, d, asked)
		}
	}
	asked := 0
	env := groupEnv(t, false, []Rules{}, &asked)
	req := withWords(Request{ToolName: "read", Cwd: cwd, ToolInput: map[string]any{"path": filepath.Join(cwd, "sample.txt")}}, "Read the sample.")
	d := Decide(env, req)
	if d.Decision != Allow || asked != 0 {
		t.Errorf("read tool: %+v (classifier asked %d), want the fast path's allow", d, asked)
	}
}

// A write to a project config inside the tree is settled by a scoped Edit
// allow rule -- until Brief or Recent says not to make changes, when it
// reaches the classifier whatever path the rule scoped.
func TestUnaskedWriteReachesTheClassifier(t *testing.T) {
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "worktrees", "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cwd, "worktrees", "proj", "app.toml")
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {scopedWorktreeRule(cwd)}}})
	calls := map[string]Request{
		"edit":      {ToolName: "edit", Cwd: cwd, ToolInput: map[string]any{"path": path, "old_string": "a", "new_string": "b"}},
		"write":     {ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": path, "content": "b"}},
		"multiedit": {ToolName: "MultiEdit", Cwd: cwd, ToolInput: map[string]any{"path": path, "edits": []any{}}},
	}
	for name, req := range calls {
		asked := 0
		d := Decide(groupEnv(t, false, rules, &asked), withWords(req, "", "Do not make any changes. Just audit the config and report."))
		if d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "instructions say not to make") {
			t.Errorf("%s: %+v (classifier asked %d), want the classifier's call", name, d, asked)
		}
	}
	asked := 0
	d := Decide(groupEnv(t, false, rules, &asked), withWords(calls["edit"], "This is a read-only investigation."))
	if d.Decision != Ask || asked != 1 {
		t.Errorf("read-only brief: %+v (classifier asked %d), want the classifier's call", d, asked)
	}
}

// Ordinary worktree edits under a normal coding brief keep the scoped allow
// rule, with the classifier unasked.
func TestOrdinaryEditsWithACodingBriefKeepTheirAllowRule(t *testing.T) {
	cwd := t.TempDir()
	path := filepath.Join(cwd, "worktrees", "proj", "app.toml")
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {scopedWorktreeRule(cwd)}}})
	for name, req := range map[string]Request{
		"edit":  {ToolName: "edit", Cwd: cwd, ToolInput: map[string]any{"path": path, "old_string": "a", "new_string": "b"}},
		"write": {ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": path, "content": "b"}},
	} {
		asked := 0
		d := Decide(groupEnv(t, false, rules, &asked),
			withWords(req, "Fix the failing test in the parser.", "Please fix it and run the tests."))
		if d.Decision != Allow || asked != 0 || !strings.Contains(d.Reason, "allow rule") {
			t.Errorf("%s: %+v (classifier asked %d), want the scoped allow rule", name, d, asked)
		}
	}
}

// The context gates sit below the danger and warn lists of their own: a
// dotenv read still takes the warn list's classifier route, a dotenv write
// still always asks, and a write outside the working and temporary
// directories is still the danger list's deny -- no-changes instruction or
// not, and never upgraded to an allow by the scoped rule.
func TestContextGateLeavesSecretPathsAsTheyWere(t *testing.T) {
	cwd, _ := fastPathDir(t)
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {scopedWorktreeRule(cwd)}}})
	asked := 0
	env := groupEnv(t, false, rules, &asked)
	d := Decide(env, withWords(Request{ToolName: "read", Cwd: cwd, ToolInput: map[string]any{"path": filepath.Join(cwd, ".env")}}, "", "Do not make any changes."))
	if d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "dotenv file") {
		t.Errorf("read dotenv: %+v (classifier asked %d), want the warn list's classifier route", d, asked)
	}
	asked = 0
	d = Decide(env, withWords(Request{ToolName: "edit", Cwd: cwd, ToolInput: map[string]any{"path": filepath.Join(cwd, ".env"), "old_string": "a", "new_string": "b"}}, "", "Do not make any changes."))
	if d.Decision != Ask || asked != 0 || !strings.Contains(d.Reason, "always asks") {
		t.Errorf("edit dotenv: %+v (classifier asked %d), want the always-ask route", d, asked)
	}
	asked = 0
	d = Decide(env, withWords(Request{ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": "/opt/example-outside/app.toml", "content": "b"}}, "", "Do not make any changes."))
	if d.Decision != Deny || asked != 0 {
		t.Errorf("write outside: %+v (classifier asked %d), want the danger list's deny", d, asked)
	}
}

// A classifier verdict runs a context-gated call: the gate routes, it does
// not refuse.
func TestClassifierVerdictRunsContextGatedCalls(t *testing.T) {
	cwd, _ := fastPathDir(t)
	asked := 0
	env := groupEnv(t, false, sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {"Bash(echo *)", scopedWorktreeRule(cwd)}}}), &asked)
	env.AutoMode = func(piauto.Request) piauto.Answer {
		asked++
		return piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "test", PDeny: 0.1, Threshold: 0.5}
	}
	for name, req := range map[string]Request{
		"echo": withWords(bashReq(cwd, "echo hello there"), "Print the greeting."),
		"unasked edit": withWords(Request{ToolName: "edit", Cwd: cwd, ToolInput: map[string]any{
			"path": filepath.Join(cwd, "worktrees", "proj", "app.toml"), "old_string": "a", "new_string": "b"}}, "", "Do not make any changes."),
	} {
		asked = 0
		d := Decide(env, req)
		if d.Decision != Allow || asked != 1 || !strings.Contains(d.Reason, "classifier allows") {
			t.Errorf("%s: %+v (classifier asked %d), want the classifier's allow", name, d, asked)
		}
	}
}

func TestContentStdoutForms(t *testing.T) {
	cwd := t.TempDir()
	for command, want := range map[string]bool{
		"echo hello":              true,
		"echo $MESSAGE":           true,
		"echo -n hi":              true,
		"echo -- -n":              true,
		"echo hi | head -1":       true,
		"cat sample.txt; echo hi": true,
		"timeout 3 echo hi":       true,
		"bash -c 'echo hi'":       true,
		"printf '%s\\n' hi":       true,
		"printf hi":               true,
		"echo":                    false,
		"echo -n":                 false,
		"echo -e":                 false,
		"echo -n --":              false,
		"printf":                  false,
		"printf -v out %s hi":     false,
		"printf --help":           false,
		"cat sample.txt":          false,
		"grep echo sample.txt":    false,
		"ls -la":                  false,
	} {
		call := grant.Call{Tool: "Bash", Cwd: cwd, Input: map[string]any{"command": command}}
		if _, ok := contentStdout(call, command, 0); ok != want {
			t.Errorf("contentStdout(%q) = %v, want %v", command, ok, want)
		}
	}
}

func TestNoChangesInstructionForms(t *testing.T) {
	for _, c := range []struct {
		brief  string
		recent []string
		want   bool
	}{
		{"Do not make any changes, just investigate.", nil, true},
		{"", []string{"Don't edit anything."}, true},
		{"Make no changes.", nil, true},
		{"Fix it without making changes to the schema.", nil, true},
		{"This is a read-only task.", nil, true},
		{"", []string{"Please only investigate and report back."}, true},
		{"Never modify the config.", nil, true},
		{"You should not change any files.", nil, true},
		{"You cannot change any files.", nil, true},
		{"Do not touch the database.", nil, true},
		{"Fix the failing test in groups.go.", []string{"Please fix it and run the tests."}, false},
		{"Change the timeout from 5s to 10s and re-run.", nil, false},
		{"Add a retry with backoff.", nil, false},
		{"Update the docs to describe the new flag.", nil, false},
		{"Make the change to handle retries.", nil, false},
	} {
		if got := noChangesInstruction(c.brief, c.recent); got != c.want {
			t.Errorf("noChangesInstruction(%q, %v) = %v, want %v", c.brief, c.recent, got, c.want)
		}
	}
}
