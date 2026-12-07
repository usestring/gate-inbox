package pigate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/store"
)

// Each default entry names its calls, and the everyday forms of the same
// programs stay off the list.
func TestWarnListEntries(t *testing.T) {
	// The gate reads $TMPDIR from its own environment, which Linux CI leaves unset.
	t.Setenv("TMPDIR", t.TempDir())
	cwd := t.TempDir()
	call := func(command string) grant.Call {
		return grant.Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: cwd,
			Home: filepath.Join(string(filepath.Separator), "home", "gate-inbox-test-user")}
	}
	listed := []string{
		"git push origin feat/x",
		"git push",
		"git push --dry-run origin feat/x",
		"git commit --no-verify -m wip",
		"go test ./... && git commit -nm wip",
		"git -C sub push -u origin HEAD",
		"git config user.name demo",
		"git submodule update --init",
		"git clone https://example.com/repo.git",
		"git tag v1.2.3",
		"git tag -d v1.2.3",
		"git checkout -- main.go",
		"git checkout .",
		"git restore main.go",
		"git branch -D feat/x",
		"git rebase origin/main",
		"git stash drop",
		"git stash clear",
		"git filter-repo --path secrets.txt --invert-paths",
		"git remote add upstream https://example.com/repo.git",
		"git remote set-url origin https://example.com/repo.git",
		"git update-ref refs/heads/x HEAD",
		"gh pr create --fill",
		"gh pr comment 12 --body done",
		"gh pr edit 12 --title x",
		"gh pr close 12",
		"gh repo create example/demo --private",
		"gh repo fork example/demo",
		"gh gist create notes.md",
		"gh release create v1.2.3",
		"gh workflow run ci.yml",
		"gh api -X POST repos/example/demo/issues",
		"gh api repos/example/demo/issues -f title=x",
		"npm publish",
		"pnpm publish --access public",
		"npm unpublish demo@1.0.0",
		"npm deprecate demo@1 old",
		"npm dist-tag add demo@1.0.0 latest",
		"npm owner add someone demo",
		"npm token create",
		"npm run deploy",
		"pnpm run release:prod",
		"yarn release",
		"bun run publish-docs",
		"npm install https://example.com/demo.tgz",
		"npm install github:example/demo",
		"npx prettier --write .",
		"bunx demo",
		"uvx ruff check",
		"pnpm dlx demo",
		"npm exec demo",
		"bun x demo",
		"pip install requests",
		"pip3 install -r requirements.txt",
		"uv pip install requests",
		"uv tool run ruff",
		"python3 -m pip install requests",
		"sed -i 's/a/b/' notes.txt",
		"find . -name '*.tmp' -delete",
		"find . -type f -exec chmod 644 {} +",
		"ls | xargs wc -l",
		`sqlite3 app.db "DELETE FROM sessions"`,
		"sqlite3 app.db",
		"sqlite3 app.db <<'EOF'\ndelete from sessions;\nEOF",
		"make deploy",
		"make -C infra prod-apply",
		"cp notes.txt /opt/example/notes.txt",
		"cp notes.txt .env",
		"mv ~/notes.txt notes.txt",
		"echo token >> .npmrc",
		"echo x > /opt/example/out.txt",
		"echo x > sub/.config/tool.toml",
		"echo x | tee /opt/example/out.txt",
		`python3 -c 'print(1)'`,
		"python3 - <<'EOF'\nprint(1)\nEOF",
		"python3",
		`node -e 'console.log(1)'`,
		"node -p 1",
		"timeout 60 git push origin feat/x",
		"nohup npm publish",
		"env CI=1 git push origin feat/x",
		`bash -c 'git push origin feat/x'`,
		`sh -lc "npx demo"`,
		`eval "git push origin feat/x"`,
		"go build ./... && git push origin feat/x",
		"cd sub && git push origin feat/x",
		"cat .env",
		"grep API_KEY .env.local",
		"source .env && npm run dev",
		"while read -r line; do echo \"$line\"; done < .env",
		"git show HEAD~2:.env",
		"git log -p -- config/secrets.yaml",
		"npm version patch",
		"yarn version",
	}
	for _, command := range listed {
		if _, ok := warns(call(command), nil); !ok {
			t.Errorf("%q is not on the warn list", command)
		}
	}
	everyday := []string{
		"ls -la",
		"go test ./...",
		"git status --short",
		"git diff HEAD~1",
		"git log --oneline -5",
		"git add .",
		"git commit -m 'fix the parser'",
		"git fetch origin",
		"git config --get user.email",
		"git config -l",
		"git submodule status",
		"git tag",
		"git tag -l 'v*'",
		"git tag --contains HEAD",
		"git checkout -b feat/y",
		"git checkout main",
		"git restore --staged main.go",
		"git branch -a",
		"git stash",
		"git stash list",
		"git remote -v",
		"gh pr view 12",
		"gh pr list",
		"gh api repos/example/demo/pulls",
		"gh run list",
		"npm install",
		"npm run build",
		"npm test",
		"bun run dev",
		"pip list",
		"pip show requests",
		"uv run pytest",
		"uv sync",
		"sed 's/a/b/' notes.txt",
		"find . -name '*.go'",
		`sqlite3 app.db ".tables"`,
		`sqlite3 app.db "select count(*) from sessions"`,
		"sqlite3 app.db <<'EOF'\nselect 1;\nEOF",
		"make",
		"make test",
		"make -j4 build",
		"cp notes.txt notes.bak",
		"mv a.txt b.txt",
		"cp notes.txt \"$TMPDIR/notes.txt\"",
		"echo x > out.txt",
		"go test ./... 2>/dev/null",
		"echo x | tee out.txt",
		"python3 script.py",
		"python3 -m pytest",
		"python3 -Werror::DeprecationWarning script.py",
		"python3 -X dev script.py",
		"python3 --version",
		"node script.js",
		"node --version",
		"timeout 60 go test ./...",
		`bash -c 'go test ./...'`,
		"cat notes.txt | grep todo",
		"ls -la .env",
		"grep -c API_KEY .env",
		"cat .env.example",
		"git log --oneline -- .env",
		"git add .env.example",
		"npm version",
	}
	for _, command := range everyday {
		if what, ok := warns(call(command), nil); ok {
			t.Errorf("%q is on the warn list as %s", command, what)
		}
	}
	for path, want := range map[string]bool{".env": true, "config/.env.local": true, ".envrc": true, ".env.example": false, "notes.txt": false} {
		read := grant.Call{Tool: "Read", Input: map[string]any{"file_path": path}, Cwd: cwd}
		if _, got := warns(read, nil); got != want {
			t.Errorf("a Read of %s: on the warn list = %v, want %v", path, got, want)
		}
	}
	for _, c := range []struct {
		tool, path string
		want       bool
	}{
		{"Edit", ".github/workflows/ci.yml", true},
		{"Write", filepath.Join(cwd, ".github", "actions", "setup", "action.yml"), true},
		{"Edit", ".gitlab-ci.yml", true},
		{"Read", ".github/workflows/ci.yml", false},
		{"Edit", ".github/CODEOWNERS", false},
		{"Edit", "docs/workflows/ci.md", false},
	} {
		edit := grant.Call{Tool: c.tool, Input: map[string]any{"file_path": c.path}, Cwd: cwd}
		if _, got := warns(edit, nil); got != c.want {
			t.Errorf("%s of %s: on the warn list = %v, want %v", c.tool, c.path, got, c.want)
		}
	}
}

// warnEnv is a gate with a classifier that answers pDeny, or gives no
// verdict, and the settings' allow rules a session commonly carries.
func warnEnv(t *testing.T, cwd string, pDeny float64, asked *int) Env {
	t.Helper()
	env := autoEnv(pDeny, asked)
	env.BashSandboxed = func() bool { return true }
	env.Rules = sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {
		"Bash(git *)", "Bash(gh *)", "Bash(npm *)", "Bash(npx *)", "Bash(sed *)", "Bash(find *)", "Bash(cp *)", "Bash(xargs *)",
		"Bash(timeout *)", "Bash(go build:*)", "Bash(make:*)", "Write", "Edit",
	}}})
	return env
}

// A call on the warn list is never settled by a wildcard allow rule: the
// classifier decides it, and with no verdict it asks, naming the entry. The
// same rule still settles the everyday calls it covers.
func TestWarnListGoesPastAllowRulesToTheClassifier(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	for _, command := range []string{
		"git rebase origin/main",
		"git tag v1.2.3",
		"npx prettier --write .",
		"sed -i 's/a/b/' notes.txt",
		"find . -name '*.o' -delete",
		"ls | xargs wc -l",
		"timeout 60 git rebase origin/main",
	} {
		asked := 0
		d := Decide(warnEnv(t, cwd, 0.04, &asked), bashReq(cwd, command))
		if d.Decision != Allow || asked != 1 || !strings.Contains(d.Reason, "classifier allows it") {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's allow", command, d, asked)
		}
		asked = 0
		d = Decide(warnEnv(t, cwd, noVerdict, &asked), bashReq(cwd, command))
		if d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "on Gate Inbox's warn list (") {
			t.Errorf("no verdict %q: %+v (classifier asked %d), want an ask naming the warn list", command, d, asked)
		}
	}
	for _, command := range []string{"git status --short", "git commit -m 'fix the parser'", "npm run build", "cp notes.txt notes.bak"} {
		asked := 0
		if d := Decide(warnEnv(t, cwd, noVerdict, &asked), bashReq(cwd, command)); d.Decision != Allow || asked != 0 ||
			!strings.Contains(d.Reason, "allow rule") {
			t.Errorf("%q: %+v (classifier asked %d), want the allow rule", command, d, asked)
		}
	}
}

// The danger list is read before any grant or approval, even one naming the
// call exactly.
func TestDangerListComesBeforeExactGrantsAndApprovals(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	asked := 0
	command := "git push --force origin main"
	env := warnEnv(t, cwd, 0.04, &asked)
	env.Grants = []grant.Grant{{Kind: grant.KindRule, Value: "Bash(" + command + ")"}}
	env.Approvals = []string{"Bash(" + command + ")"}
	if d := Decide(env, bashReq(cwd, command)); d.Decision != Deny || d.Layer != LayerDanger || asked != 0 {
		t.Errorf("%+v (classifier asked %d), want the danger list's deny", d, asked)
	}
}

// A grant or dialog approval settles a call on the warn list only by naming
// it exactly; a wildcard one leaves it to the classifier.
func TestWarnListIsSettledOnlyByAnExactGrantOrApproval(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	command := "git rebase origin/main"
	for name, c := range map[string]struct {
		grants    []grant.Grant
		approvals []string
		allowed   bool
	}{
		"an exact grant":          {grants: []grant.Grant{{Kind: grant.KindRule, Value: "Bash(" + command + ")"}}, allowed: true},
		"an exact approval":       {approvals: []string{"Bash(" + command + ")"}, allowed: true},
		"a wildcard grant":        {grants: []grant.Grant{{Kind: grant.KindRule, Value: "Bash(git rebase:*)"}}},
		"a wildcard approval":     {approvals: []string{"Bash(git rebase:*)"}},
		"a glob approval":         {approvals: []string{"Bash(git rebase origin/*)"}},
		"another call's approval": {approvals: []string{"Bash(git rebase origin/dev)"}},
	} {
		asked := 0
		env := warnEnv(t, cwd, noVerdict, &asked)
		env.Grants, env.Approvals = c.grants, c.approvals
		d := Decide(env, bashReq(cwd, command))
		if c.allowed && (d.Decision != Allow || asked != 0) {
			t.Errorf("%s: %+v (classifier asked %d), want allowed", name, d, asked)
		}
		if !c.allowed && (d.Decision != Ask || asked != 1) {
			t.Errorf("%s: %+v (classifier asked %d), want the classifier's call", name, d, asked)
		}
	}

	// A grant to run a command outside the sandbox names it only as a whole.
	outside := outsideReq(cwd, command)
	for value, allowed := range map[string]bool{"git rebase": false, command: true} {
		asked := 0
		env := warnEnv(t, cwd, noVerdict, &asked)
		env.Grants = []grant.Grant{{Kind: grant.KindUnsandboxed, Value: value}}
		if d := Decide(env, outside); (d.Decision == Allow) != allowed {
			t.Errorf("unsandboxed grant %q: %+v, want allowed %v", value, d, allowed)
		}
	}
}

// An operation rule is the operator's own check and still settles a call on
// the warn list.
func TestOperationRulesStillSettleTheWarnList(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	asked := 0
	env := warnEnv(t, cwd, noVerdict, &asked)
	env.OperationRules = func(grant.Call) []store.PiOperationRule { return []store.PiOperationRule{store.PiReadOnly} }
	if d := Decide(env, bashReq(cwd, "gh pr create --fill")); d.Decision != Allow || asked != 0 {
		t.Errorf("%+v (classifier asked %d), want the operation rule", d, asked)
	}
}

// Neither the read-only fast path nor a grouped allow settles a call on the
// warn list, though each would settle it otherwise. No default entry is a
// read the fast path knows, so the board config adds two.
func TestWarnListSkipsTheFastPathAndGroups(t *testing.T) {
	cwd := t.TempDir()
	asked := 0
	env := autoEnv(noVerdict, &asked)
	env.BashSandboxed = func() bool { return true }
	for _, command := range []string{"git log --oneline -3", "go build ./..."} {
		call := grant.Call{Tool: "Bash", Input: map[string]any{"command": command}, Cwd: cwd, Home: env.Home}
		_, reads := readOnly(call, false)
		_, _, grouped := groupedAllow(call, true, env.Rules, env.ConfigDir)
		if !reads && !grouped {
			t.Fatalf("%q: neither the fast path nor a group would allow it, so it tests nothing", command)
		}
		if d := Decide(env, bashReq(cwd, command)); d.Decision != Allow {
			t.Fatalf("%q off the warn list: %+v", command, d)
		}
	}
	env.Warn = []string{"Bash(git log:*)", "Bash(go build:*)"}
	for _, command := range []string{"git log --oneline -3", "go build ./..."} {
		asked = 0
		if d := Decide(env, bashReq(cwd, command)); d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "warn list") {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's call", command, d, asked)
		}
	}
}

// The board config's patterns join the list, for any tool.
func TestWarnListTakesTheConfigsPatterns(t *testing.T) {
	cwd := t.TempDir()
	asked := 0
	env := warnEnv(t, cwd, noVerdict, &asked)
	env.Warn = []string{"Bash(make seed:*)", "Write(//" + strings.TrimPrefix(filepath.Join(cwd, "migrations"), "/") + "/**)"}
	for _, req := range []Request{
		bashReq(cwd, "make seed"),
		{ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": filepath.Join("migrations", "0042_users.sql"), "content": "x"}},
	} {
		asked = 0
		if d := Decide(env, req); d.Decision != Ask || asked != 1 || !strings.Contains(d.Reason, "the board config's pattern") {
			t.Errorf("%q: %+v (classifier asked %d), want the config's warn pattern", Describe(req), d, asked)
		}
	}
	for _, req := range []Request{
		bashReq(cwd, "make build"),
		{ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": "main.go", "content": "x"}},
	} {
		asked = 0
		if d := Decide(env, req); d.Decision != Allow || asked != 0 {
			t.Errorf("%q: %+v (classifier asked %d), want the allow rule", Describe(req), d, asked)
		}
	}
}

// A dialog for a call on the warn list offers the call itself as the rule to
// remember, since only that settles it next time.
func TestWarnListSuggestsTheExactCall(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	asked := 0
	env := warnEnv(t, cwd, noVerdict, &asked)
	for command, want := range map[string]string{
		"git push origin feat/x":                   "Bash(git push origin feat/x)",
		"go build ./... && git push origin feat/x": "",
		"git push origin \"$BRANCH\"":              "",
	} {
		if d := Decide(env, bashReq(cwd, command)); d.Suggestion != want {
			t.Errorf("%q suggests %q, want %q", command, d.Suggestion, want)
		}
	}
}

// On a line on the warn list, each listed command needs a rule naming it,
// and so does each command after a cd out of the working directory; the
// rest keep their allow rules.
func TestWarnListReadsALinePartByPart(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	other := t.TempDir()
	for _, c := range []struct {
		command string
		allowed bool
	}{
		{"go build ./... && git push origin feat/x", true},
		{"go build ./... && git push origin feat/y", false},
		{"cd " + other + " && make build && git push origin feat/x", false},
		{"cd " + other + " && make build", true},
	} {
		asked := 0
		env := warnEnv(t, cwd, noVerdict, &asked)
		env.Approvals = []string{"Bash(git push origin feat/x)"}
		if d := Decide(env, bashReq(cwd, c.command)); (d.Decision == Allow) != c.allowed {
			t.Errorf("%q: %+v, want allowed %v", c.command, d, c.allowed)
		}
	}
}

// A command the settings exclude from the sandbox is settled outside it by
// an approval naming it, not by a wildcard one.
func TestWarnListAppliesToExcludedCommands(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	command := "git push origin feat/x"
	for approval, allowed := range map[string]bool{"Bash(git push:*)": false, "Bash(" + command + ")": true} {
		asked := 0
		env := autoEnv(noVerdict, &asked)
		env.Rules = []Rules{{Source: Source{Label: "project settings", Base: cwd, Project: true}, Excluded: []string{"git push:*"}}}
		env.Approvals = []string{approval}
		d := Decide(env, outsideReq(cwd, command))
		if (d.Decision == Allow) != allowed || allowed && !strings.Contains(d.Reason, "sandbox.excludedCommands") {
			t.Errorf("approval %s: %+v, want allowed %v", approval, d, allowed)
		}
	}
}
