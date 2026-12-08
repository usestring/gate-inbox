package pigate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/store"
)

// groupEnv is a gate with the given rules and no grants or approvals, whose
// bash calls run in the sandbox when sandboxed says so, and whose classifier
// counts its questions and gives no verdict, so a call it is asked about asks.
func groupEnv(t *testing.T, sandboxed bool, rules []Rules, asked *int) Env {
	t.Helper()
	return Env{Rules: rules, Grants: []grant.Grant{}, Approvals: []string{},
		Home: t.TempDir(), ConfigDir: t.TempDir(),
		BashSandboxed: func() bool { return sandboxed },
		AutoMode: func(piauto.Request) piauto.Answer {
			*asked++
			return piauto.Answer{Note: "the classifier did not answer"}
		}}
}

// groupDir is a working directory with a sub directory, a file, and a link
// out of it, and another directory beside it.
func groupDir(t *testing.T) (cwd, other string) {
	t.Helper()
	cwd, other = t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(cwd, "escape")); err != nil {
		t.Fatal(err)
	}
	return cwd, other
}

// Inside the sandbox every group but a production change runs without the
// classifier, and the reason names the groups. A read inside the working
// directory is the read-only fast path's before it is a group's, so the
// local reads here reach outside it.
func TestGroupsRunInsideTheSandbox(t *testing.T) {
	cwd, other := groupDir(t)
	for command, groups := range map[string][]string{
		"ls " + other + "; go version; df -h":                       {localRead},
		"cd " + other + " && rg pattern . | head -5":                {localRead},
		"gh pr view 12 --json title,body":                           {remoteRead},
		"gh pr view 12 --json files -q '.files[].path'":             {remoteRead},
		"gh pr checks 12 && gh run list --limit 5":                  {remoteRead},
		"gh api repos/{owner}/{repo}/pulls/12/comments --paginate":  {remoteRead},
		"gh api -X GET search/issues -q '.items[].title'":           {remoteRead},
		"git fetch origin main && git log --oneline origin/main -5": {remoteRead, localRead},
		"git ls-remote origin | git branch -a | grep main":          {remoteRead, localRead},
		"gcloud logging read 'severity>=ERROR' --limit 10":          {remoteRead},
		"gcloud run services describe api --region us-central1":     {remoteRead},
		"go test ./internal/ui":                                     {localChange},
		"gofmt -l . && go vet ./...":                                {localChange},
		"git add groups.go && git commit -m 'Sort calls'":           {localChange},
		"git switch -c feat/x":                                      {localChange},
		"cd sub && go build ./... 2>/dev/null && ls":                {localChange, localRead},
	} {
		asked := 0
		d := Decide(groupEnv(t, true, []Rules{}, &asked), bashReq(cwd, command))
		if d.Decision != Allow || asked != 0 || !strings.HasSuffix(d.Reason, "inside the sandbox") {
			t.Errorf("%q: %+v (classifier asked %d), want allowed inside the sandbox", command, d, asked)
			continue
		}
		for _, g := range groups {
			if !strings.Contains(d.Reason, g) {
				t.Errorf("%q: reason %q does not name %s", command, d.Reason, g)
			}
		}
		// Only a line of local reads counts as one on the board.
		if reads := len(groups) == 1 && groups[0] == localRead; reads != (len(d.OperationRules) == 1 && d.OperationRules[0] == store.PiReadOnly) {
			t.Errorf("%q: operation rules %v, want read_only %v", command, d.OperationRules, reads)
		}
	}
}

// Inside the sandbox, what no group holds goes to the classifier: a read of
// the home directory, Claude's settings or the board's configuration (the
// danger list denies the credential stores before), a command with an option
// that writes, runs a program or opens a browser, a GitHub request that is
// not a plain GET, anything that reaches tmux, and any line the shell would
// expand, redirect or background.
func TestGroupsLeaveTheRestToTheClassifierInsideTheSandbox(t *testing.T) {
	cwd, _ := groupDir(t)
	asked := 0
	env := groupEnv(t, true, []Rules{}, &asked)
	for _, command := range []string{
		"ls ~",
		"cat ~/.claude/settings.json",
		"ls " + filepath.Join(env.Home, ".claude", "plugins"),
		"cat " + filepath.Join(env.ConfigDir, "state.db"),
		"gh pr view 12 --web",
		"gh pr view 12 -w",
		"gh pr view 12 --jq '.body, env.GH_TOKEN'",
		"gh api repos/o/r/pulls -H 'X-HTTP-Method-Override: DELETE'",
		"gh api https://example.com/x",
		"gh api --hostname example.com repos/o/r",
		"gh api repos/o/r/a repos/o/r/b",
		"gh api repos/o/r --unknown-option",
		"git fetch --upload-pack='touch x' origin",
		"git fetch 'ext::sh -c touch% x'",
		"gcloud compute instances list --flags-file=f.yaml",
		"gcloud functions call list",
		"gcloud scheduler jobs run describe",
		"gcloud compute instances add-metadata list --metadata=a=b",
		"go test -exec ./wrap ./...",
		"go test -toolexec=./wrap ./...",
		"go run ./cmd/x",
		"make build",
		"git switch --discard-changes main",
		"git switch -C main",
		"tmux -S /tmp/giprobe capture-pane -p | grep x",
		"tmux send-keys -t probe ls Enter",
		"ls $HOME",
		"FOO=1 go test ./...",
		"go test ./... &",
		"go build -o out ./... > build.log",
		"cd - && ls",
		"echo {a,b}",
		"ls 'unterminated",
	} {
		asked = 0
		d := Decide(env, bashReq(cwd, command))
		if d.Decision == Allow || asked != 1 {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's", command, d, asked)
		}
	}
}

// Outside the sandbox, or on a board whose bash has none, only a local read
// inside the working directory runs, and a remote read only when the
// settings' sandbox.excludedCommands lists it. The first lines are reads
// that used to prompt for permission. On a board with no sandbox the
// read-only fast path, which comes first, settles a plain read, so the reason
// may be its own.
func TestGroupsOutsideTheSandbox(t *testing.T) {
	cwd, other := groupDir(t)
	for _, sandboxed := range []bool{true, false} {
		req := func(command string) Request {
			if sandboxed {
				return outsideReq(cwd, command)
			}
			return bashReq(cwd, command)
		}
		asked := 0
		env := groupEnv(t, sandboxed, []Rules{}, &asked)
		for _, command := range []string{
			"ls; go version; df",
			"rg pattern . | sort | uniq -c",
			"ls sub; cd sub; cat f.txt",
			"cd sub && rg -n pattern . | head -3",
		} {
			asked = 0
			d := Decide(env, req(command))
			if d.Decision != Allow || asked != 0 || !strings.Contains(d.Reason, "inside the working directory") ||
				len(d.OperationRules) != 1 || d.OperationRules[0] != store.PiReadOnly {
				t.Errorf("sandboxed %v, %q: %+v (classifier asked %d), want a local read", sandboxed, command, d, asked)
			}
		}
		refused := []string{
			"go test ./internal/ui",
			"gofmt -l .",
			"git ls-remote origin | git branch | grep main",
			"tmux -S /tmp/giprobe capture-pane -p | grep x",
			"ls " + other,
			"ls escape",
			"cat ../f.txt",
			"cd .. && cat f.txt",
			"cd sub && cd .. && cd .. && ls",
			// Read from the working directory too, had the cd failed.
			"cd sub; cat ../f.txt",
			"gh pr view 12",
			"gh pr view 12 && gh pr view 13",
		}
		if sandboxed {
			// A git read outside the sandbox can run a program a worktree's
			// own configuration names. The fast path, which predates the
			// groups, still runs git's reads on a board with no sandbox.
			refused = append(refused,
				"git log --oneline origin/main -5 && git grep -n Decide origin/main",
				"git status",
				"cd ~ && ls",
				"cd / && cat etc/hosts")
		}
		for _, command := range refused {
			asked = 0
			d := Decide(env, req(command))
			if d.Decision == Allow || asked != 1 {
				t.Errorf("sandboxed %v, %q: %+v (classifier asked %d), want the classifier's", sandboxed, command, d, asked)
			}
		}
	}
}

// A read that follows the symlinks it meets, or takes its files from a list in
// another file, reaches paths no argument names, such as a credential store
// behind a link in the tree. Neither the fast path nor a group runs one,
// inside the sandbox or out; the forms that follow no symlink still run.
func TestReadsPastTheNamedPathsAreTheClassifiers(t *testing.T) {
	cwd, _ := groupDir(t)
	for _, command := range []string{
		"grep -R pattern .", "grep -rS pattern .", "grep --dereference-recursive pattern .",
		"rg -L pattern", "rg --follow pattern", "find -L . -name x", "find . -follow -name x",
		"find . -files0-from list", "tree -l", "ls -RL", "du -L .", "du --files0-from=list",
		"wc --files0-from list", "sort --files0-from=list", "diff -r sub sub", "diff -Naur sub sub",
		"diff --recursive sub sub",
	} {
		for name, req := range map[string]Request{"in the sandbox": bashReq(cwd, command), "outside it": outsideReq(cwd, command)} {
			asked := 0
			if d := Decide(groupEnv(t, true, []Rules{}, &asked), req); d.Decision == Allow || asked != 1 {
				t.Errorf("%s, %q: %+v (classifier asked %d), want the classifier's", name, command, d, asked)
			}
		}
		asked := 0
		if d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command)); d.Decision == Allow || asked != 1 {
			t.Errorf("no sandbox, %q: %+v (classifier asked %d), want the classifier's", command, d, asked)
		}
	}
	for _, command := range []string{"grep -r pattern .", "rg pattern", "find . -name x", "tree", "ls -R", "du -sh .", "wc -L f.txt", "diff f.txt f.txt"} {
		asked := 0
		if d := Decide(groupEnv(t, false, []Rules{}, &asked), bashReq(cwd, command)); d.Decision != Allow || asked != 0 {
			t.Errorf("%q: %+v (classifier asked %d), want allowed", command, d, asked)
		}
	}
}

// A remote read the settings exclude from the sandbox runs outside it, as
// Claude Code runs it there, matched as Claude Code matches an entry: a bare
// entry only the command it names, and nothing after a cd or reaching tmux.
func TestGroupsRunAnExcludedRemoteReadOutsideTheSandbox(t *testing.T) {
	cwd, _ := groupDir(t)
	rules := []Rules{{Source: Source{Label: "project settings", Base: cwd, Project: true},
		Excluded: []string{"gh pr view:*", "gh pr checks", "git fetch:*", "tmux:*"}}}
	asked := 0
	env := groupEnv(t, true, rules, &asked)
	for _, command := range []string{
		"gh pr view 12",
		"gh pr view 12 && gh pr view 13",
		"gh pr view 12 | head -5 && ls",
		"gh pr checks",
	} {
		asked = 0
		d := Decide(env, outsideReq(cwd, command))
		if d.Decision != Allow || asked != 0 || !strings.Contains(d.Reason, "sandbox.excludedCommands in the project settings") {
			t.Errorf("%q: %+v (classifier asked %d), want an excluded remote read", command, d, asked)
		}
	}
	for _, command := range []string{
		"gh pr checks 12",
		"gh pr view 12 --web",
		"cd " + cwd + " && gh pr view 12",
		"cd sub && gh pr view 12",
		"git fetch origin",
		"tmux capture-pane -p",
		"gh pr list",
	} {
		asked = 0
		d := Decide(env, outsideReq(cwd, command))
		if d.Decision == Allow || asked != 1 {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's", command, d, asked)
		}
	}
}

// A grouped call is no rule: every rule above still decides first, and a
// line with one command no group holds is the classifier's whole.
func TestGroupsComeAfterTheRules(t *testing.T) {
	cwd, _ := groupDir(t)
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {"deny": {"Bash(go test:*)"}, "ask": {"Bash(gh pr view:*)"}}})
	asked := 0
	env := groupEnv(t, true, rules, &asked)
	if d := Decide(env, bashReq(cwd, "go test ./...")); d.Decision != Deny {
		t.Errorf("a denied local change: %+v, want deny", d)
	}
	if d := Decide(env, bashReq(cwd, "gh pr view 12")); d.Decision != Ask || !strings.Contains(d.Reason, "ask rule") {
		t.Errorf("an asked remote read: %+v, want the ask rule's ask", d)
	}
	if d := Decide(env, bashReq(cwd, "ls && make")); d.Decision != Ask || asked != 1 {
		t.Errorf("a read and an ungrouped command: %+v (classifier asked %d), want the classifier's", d, asked)
	}
	if d := Decide(env, bashReq(cwd, "go build ./...")); d.Decision != Allow || len(d.OperationRules) != 0 {
		t.Errorf("a local change: %+v, want allowed and not counted as a read", d)
	}
}
