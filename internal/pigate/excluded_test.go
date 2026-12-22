package pigate

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
)

func outsideReq(cwd, command string) Request {
	return Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": command, "dangerouslyDisableSandbox": true}}
}

func excludedCall(cwd, command string) grant.Call {
	return grant.Call{Tool: "Bash", Cwd: cwd, Input: map[string]any{"command": command, "dangerouslyDisableSandbox": true}}
}

func TestExcludedEntryMatchesAsClaudeCodeDoes(t *testing.T) {
	for _, c := range []struct {
		entry, command string
		want           bool
	}{
		{"gh pr view", "gh pr view", true},
		{"gh pr view", "gh pr view 12", false},
		{"gh pr view:*", "gh pr view", true},
		{"gh pr view:*", "gh pr view 12 --json state", true},
		{"gh pr view:*", "gh pr viewer", false},
		{"gh pr view *", "gh pr view", true},
		{"gh pr view *", "gh pr view 12", true},
		{"gh pr view *", "gh pr viewer", false},
		{"gh * view", "gh pr view", true},
		{"gh * view", "gh pr view 12", false},
		{"gh * *", "gh pr", false},
		{`echo \* *`, "echo * x", true},
		{`echo \* *`, "echo x", false},
		{"gh  pr   view *", "gh pr  view 1", true},
		{"", "gh pr view", false},
		{"  ", "gh pr view", false},
	} {
		if got := excludedEntryMatches(c.entry, c.command); got != c.want {
			t.Errorf("entry %q, command %q: %v, want %v", c.entry, c.command, got, c.want)
		}
	}
}

// Claude Code excludes only a command it can read as itself, so nothing
// behind a wrapper, a cd, an assignment or an option that loads other code is
// excluded, and tmux never is here, even under an entry that covers every
// command.
func TestOnlyAPlainCommandIsExcluded(t *testing.T) {
	cwd := t.TempDir()
	rules := []Rules{{Source: Source{Label: "user settings", Base: cwd}, Excluded: []string{"*"}}}
	uid := strconv.Itoa(os.Getuid())
	for command, want := range map[string]bool{
		"gh pr view 1":                      true,
		"gh pr view 1 | head -5":            true,
		"gh pr view 1 2>/dev/null":          true,
		"git fetch origin":                  true,
		"tmux ls":                           false,
		"/opt/homebrew/bin/tmux ls":         false,
		"tmux -S /tmp/tmux-501/default ls":  false,
		"ls /tmp/tmux-501/default":          false,
		"cat --file=/tmp/tmux-501/default":  false,
		"caffeinate -i tmux ls":             false,
		"open -a TMUX":                      false,
		"ls /tmp/tm?x-" + uid + "/default":  false,
		"ls /tmp/[t]mux-" + uid:             false,
		"ls /tmp/*/default":                 false,
		"ls /tmp/{tm,zz}ux-" + uid:          false,
		"gh api repos/{owner}/{repo}/pulls": true,
		"gh pr list --search draft*":        true,
		"env gh pr view 1":                  false,
		"timeout 5 gh pr view 1":            false,
		"xargs gh pr view":                  false,
		"sh -c 'gh pr view 1'":              false,
		"bash -c 'gh pr view 1'":            false,
		"GH_HOST=x gh pr view 1":            false,
		"'gh' pr view 1":                    false,
		"$GH pr view 1":                     false,
		"g\\h pr view 1":                    false,
		"cd sub && gh pr view 1":            false,
		"gh pr view 1 > out.txt":            false,
		"gh pr view 1 &":                    false,
		"(gh pr view 1)":                    false,
		"git fetch --upload-pack=x origin":  false,
		"git fetch --upload-p=x origin":     false,
		"git -c core.sshCommand=x fetch":    false,
		"git -C ../other fetch":             false,
		"git --git-dir=../x/.git fetch":     false,
		"node -e 'process.exit()'":          false,
		"python3 -c 'print(1)'":             false,
		"-gh pr view":                       false,
	} {
		if _, got := excludedFrom(excludedCall(cwd, command), rules); got != want {
			t.Errorf("%q excluded = %v, want %v", command, got, want)
		}
	}
}

func TestDecideLetsRulesSettleAnExcludedCallOutsideTheSandbox(t *testing.T) {
	cwd := t.TempDir()
	user := Source{Label: "user settings", Base: cwd}
	project := Source{Label: "project settings", Base: cwd, Project: true}
	env := Env{Grants: []grant.Grant{}, Rules: []Rules{
		{Source: user, Allow: []string{"Bash(gh pr view:*)", "Bash(gh pr checks:*)", "Bash(touch:*)", "Bash(gh pr list:*)"}},
		{Source: project, Excluded: []string{"gh pr view:*", "gh pr checks *"}},
	}}
	d := Decide(env, outsideReq(cwd, "gh pr view 12"))
	if d.Decision != Allow || !strings.Contains(d.Reason, "Bash(gh pr view:*) in the user settings") ||
		!strings.Contains(d.Reason, "sandbox.excludedCommands in the project settings") {
		t.Fatalf("excluded gh pr view with an allow rule: %+v, want allow naming the rule and the exclusion", d)
	}
	if d := Decide(env, outsideReq(cwd, "gh pr view 12 && gh pr checks 12")); d.Decision != Allow {
		t.Errorf("a compound of excluded, allowed commands: %+v, want allow", d)
	}
	for _, command := range []string{
		"gh pr list",               // allowed but not excluded
		"gh pr view 12 && touch x", // one part not excluded
		"cd " + cwd + " && gh pr view 12",
		"env gh pr view 12",
	} {
		if d := Decide(env, outsideReq(cwd, command)); d.Decision != Ask || !strings.Contains(d.Reason, "outside the sandbox") || d.Suggestion != "" {
			t.Errorf("%q outside: %+v, want auto mode's outside-the-sandbox ask with no rule", command, d)
		}
	}
	env.Rules[0].Allow = nil
	// With no allow rule an excluded remote read still runs as one
	// (groups.go), but one that opens a browser is no read: auto mode's.
	if d := Decide(env, outsideReq(cwd, "gh pr view 12")); d.Decision != Allow || !strings.Contains(d.Reason, "remote read") {
		t.Errorf("excluded gh pr view with no allow rule: %+v, want allowed as a remote read", d)
	}
	if d := Decide(env, outsideReq(cwd, "gh pr view 12 --web")); d.Decision != Ask || !strings.Contains(d.Reason, "outside the sandbox") {
		t.Errorf("excluded gh pr view --web with no allow rule: %+v, want auto mode's outside-the-sandbox ask", d)
	}
	var asked bool
	env.AutoMode = func(req piauto.Request) piauto.Answer {
		asked = true
		return piauto.Answer{}
	}
	Decide(env, outsideReq(cwd, "gh pr view 12 --web"))
	if !asked {
		t.Errorf("an excluded call no rule covers did not reach the classifier")
	}
}

func TestGrantsAndApprovalsSettleAnExcludedCall(t *testing.T) {
	cwd := t.TempDir()
	rules := []Rules{{Source: Source{Label: "user settings", Base: cwd}, Excluded: []string{"gh pr view:*"}}}
	env := Env{Rules: rules, Grants: []grant.Grant{{Kind: grant.KindRule, Value: "Bash(gh pr view:*)"}}}
	if d := Decide(env, outsideReq(cwd, "gh pr view 3")); d.Decision != Allow || !strings.Contains(d.Reason, "Gate Inbox grant") {
		t.Errorf("rule grant: %+v, want allow by the grant", d)
	}
	env = Env{Rules: rules, Grants: []grant.Grant{}, Approvals: []string{"Bash(gh pr view:*)"}}
	if d := Decide(env, outsideReq(cwd, "gh pr view 3")); d.Decision != Allow || !strings.Contains(d.Reason, "approved at this session's dialog") {
		t.Errorf("dialog approval: %+v, want allow by the approval", d)
	}
}

// The import widens nothing past the rules' own denials and asks, the merge
// gate, the danger list or the tmux carve-out.
func TestAnExclusionDoesNotBeatDenyAskTheDangerListOrTmux(t *testing.T) {
	cwd := t.TempDir()
	user := Source{Label: "user settings", Base: cwd}
	excluded := []string{"git push:*", "gh pr view:*", "gh pr merge:*", "tmux", "tmux *"}
	allow := []string{"Bash(git push:*)", "Bash(gh pr view:*)", "Bash(gh pr merge:*)", "Bash(tmux *)", "Bash(tmux)"}
	env := Env{Grants: []grant.Grant{}, Rules: []Rules{{Source: user, Allow: allow, Excluded: excluded,
		Deny: []string{"Bash(gh pr view 66:*)"}, Ask: []string{"Bash(gh pr view 77:*)"}}}}
	if d := Decide(env, outsideReq(cwd, "gh pr view 66")); d.Decision != Deny {
		t.Errorf("deny rule: %+v, want deny", d)
	}
	if d := Decide(env, outsideReq(cwd, "gh pr view 77")); d.Decision != Ask || !strings.Contains(d.Reason, "Bash(gh pr view 77:*)") {
		t.Errorf("ask rule: %+v, want the ask rule's ask", d)
	}
	if d := Decide(env, outsideReq(cwd, "git push --force origin feat")); d.Decision != Deny || !strings.Contains(d.Reason, "danger list") {
		t.Errorf("force push: %+v, want the danger list's deny", d)
	}
	if d := Decide(env, outsideReq(cwd, "gh pr merge 5 --squash")); d.Decision == Allow {
		t.Errorf("merge outside the merge gate: %+v, want no allow", d)
	}
	for _, command := range []string{"tmux", "tmux ls", "tmux send-keys -t x 'cat key' Enter"} {
		if d := Decide(env, outsideReq(cwd, command)); d.Decision == Allow {
			t.Errorf("%q: %+v, tmux must stay with the classifier", command, d)
		}
	}
}

func TestLoadReadsExcludedCommands(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	user := Source{Label: "user settings", Path: write("user.json", `{"sandbox": {"excludedCommands": ["gh pr view:*"]}}`)}
	project := Source{Label: "project settings", Project: true, Path: write("project.json", `{"sandbox": {"excludedCommands": ["gh run view:*"]}}`)}
	broken := Source{Label: "local project settings", Project: true,
		Path: write("local.json", `{"permissions": {"deny": ["Bash(rm:*)"]}, "sandbox": {"excludedCommands": "gh"}}`)}

	got := Load([]Source{user, project, broken})
	if len(got) != 3 || !slices.Equal(got[0].Excluded, []string{"gh pr view:*"}) || !slices.Equal(got[1].Excluded, []string{"gh run view:*"}) {
		t.Fatalf("Load = %+v, want both files' exclusions kept", got)
	}
	if got[2].Excluded != nil || !slices.Equal(got[2].Deny, []string{"Bash(rm:*)"}) {
		t.Errorf("malformed sandbox block: %+v, want its deny rule and no exclusion", got[2])
	}

	// Managed settings that keep commands in the sandbox leave only the
	// managed and user settings' exclusions, as Claude Code does.
	managed := Source{Label: "managed settings", Managed: true, Path: write("managed.json", `{"sandbox": {"allowUnsandboxedCommands": false}}`)}
	got = Load([]Source{managed, user, project})
	if len(got) != 2 || !slices.Equal(got[0].Excluded, []string{"gh pr view:*"}) || got[1].Excluded != nil {
		t.Errorf("strict managed settings: %+v, want the user's exclusion only", got)
	}
}

// A sandboxed call the settings exclude from the sandbox is allowed the same
// way and carries RunOutside, so the extension runs it uncontained as Claude
// Code does, rather than failing inside the sandbox and making the model ask
// to retry outside. Only an allow may carry it.
func TestAnAllowedExcludedCallAsksTheExtensionToRunItOutside(t *testing.T) {
	cwd := t.TempDir()
	user := Source{Label: "user settings", Base: cwd}
	env := Env{Grants: []grant.Grant{}, Rules: []Rules{
		{Source: user, Allow: []string{"Bash(gh pr view:*)", "Bash(gh pr list:*)", "Bash(git push:*)"},
			Ask: []string{"Bash(gh pr view 77:*)"}},
		{Source: Source{Label: "project settings", Base: cwd, Project: true},
			Excluded: []string{"gh pr view:*", "git push:*", "gh pr list:*"}},
	}}
	sandboxed := func(command string) Request {
		return Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": command}}
	}
	if d := Decide(env, sandboxed("gh pr view 12")); d.Decision != Allow || !d.RunOutside {
		t.Errorf("excluded gh pr view inside the sandbox: %+v, want allow with RunOutside", d)
	}
	if d := Decide(env, sandboxed("gh pr view 12 --json state")); !d.RunOutside {
		t.Errorf("excluded cargo gh pr view: %+v, want RunOutside", d)
	}
	// An allow rule that is not excluded keeps the command in the sandbox.
	if d := Decide(env, Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{
		"command": "gh pr checks 12", "dangerouslyDisableSandbox": false}}); d.Decision == Allow && d.RunOutside {
		// gh pr checks has no allow rule here, so this line is a second guard:
		// whatever it decides, it must not claim an exclusion.
		t.Errorf("a command no entry excludes: %+v, want no RunOutside", d)
	}
	// A line with one part the settings do not exclude stays inside.
	if d := Decide(env, sandboxed("gh pr view 12 && gh pr checks 12")); d.RunOutside {
		t.Errorf("a line whose second command is not excluded: %+v, want no RunOutside", d)
	}
	// A wrapper is not excluded, so neither is its line.
	if d := Decide(env, sandboxed("env gh pr view 12")); d.RunOutside {
		t.Errorf("a command behind env: %+v, want no RunOutside", d)
	}
	// An ask and a deny carry none.
	if d := Decide(env, sandboxed("gh pr view 77")); d.Decision != Ask || d.RunOutside {
		t.Errorf("the ask rule: %+v, want an ask with no RunOutside", d)
	}
	if d := Decide(env, sandboxed("git push --force origin feat")); d.Decision != Deny || d.RunOutside {
		t.Errorf("the danger list: %+v, want a deny with no RunOutside", d)
	}
}

// A board that skips permissions still runs pi's commands in the sandbox, so
// an excluded line carries RunOutside there too.
func TestSkippedPermissionsStillRunAnExcludedLineOutside(t *testing.T) {
	cwd := t.TempDir()
	env := Env{SkipPermissions: true, Rules: []Rules{{Source: Source{Label: "user settings", Base: cwd},
		Excluded: []string{"gh pr view:*"}}}}
	if d := Decide(env, Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": "gh pr view 3"}}); d.Decision != Allow || !d.RunOutside {
		t.Errorf("skipped permissions on an excluded command: %+v, want allow with RunOutside", d)
	}
	if d := Decide(env, Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": "rm -rf build"}}); d.Decision != Allow || d.RunOutside {
		t.Errorf("skipped permissions on a command no entry excludes: %+v, want allow with no RunOutside", d)
	}
}
