package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestConfiguredOperationRules(t *testing.T) {
	cfg := config.PiOperationRules{
		LinearIssueCreate: config.CommandPaths{"/trusted/linear-create", "/linked/linear-create"},
		PullRequestCreate: config.CommandPaths{"/trusted/pr-create"},
		PushRepositories:  []string{"Example/Project"},
	}
	sha := strings.Repeat("a", 40)
	baseTip := strings.Repeat("b", 40)
	gitAndGitHub := func(program string, args ...string) string {
		switch program + " " + strings.Join(args, " ") {
		case "git remote get-url --all origin", "git remote get-url --push --all origin":
			return "https://github.com/example/project.git"
		case "git symbolic-ref HEAD":
			return "refs/heads/feature"
		case "gh api --hostname github.com repos/example/project --jq " + githubPushMetadata:
			return "example/project\tmain\ttrue"
		case "git config --default off --get push.followTags",
			"git config --default off --get remote.origin.mirror",
			"git config --default off --get push.recurseSubmodules":
			return "off"
		case "git rev-parse --verify HEAD^{commit}":
			return sha
		case "gh api --hostname github.com repos/example/project/git/ref/heads/main --jq .object.sha":
			return baseTip
		case "git rev-list " + baseTip + ".." + sha:
			return sha
		case "git cat-file commit " + sha:
			return "tree hash\ngpgsig signature\n\nMessage"
		case "git config --null --list":
			return "core.bare\nfalse\x00remote.origin.url\nhttps://github.com/example/project.git\x00branch.feature.merge\nrefs/heads/main"
		case "git for-each-ref --format=%(refname) refs/heads/feature refs/HEAD refs/heads/HEAD refs/tags/HEAD refs/remotes/HEAD":
			return "refs/heads/feature"
		default:
			t.Fatalf("unexpected inspection: %s %v", program, args)
			return ""
		}
	}

	pr := "/trusted/pr-create --title 'Add a test' --body-file /tmp/pr.md"
	linear := `'/trusted/linear-create' --team ENG --title "Fix empty list" --body 'Keep $literal, pipes |, and \backslashes.'`
	for _, tt := range []struct {
		command string
		want    []store.PiOperationRule
	}{
		{linear, []store.PiOperationRule{store.PiLinearIssueCreate}},
		{pr, []store.PiOperationRule{store.PiPullRequestCreate}},
		{pr + " --push", []store.PiOperationRule{store.PiPullRequestCreate, store.PiRepositoryPush}},
		{"git push origin " + sha + ":refs/heads/feature", []store.PiOperationRule{store.PiRepositoryPush}},
		{"git push origin HEAD:refs/heads/feature", []store.PiOperationRule{store.PiRepositoryPush}},
		{"git push origin feature", []store.PiOperationRule{store.PiRepositoryPush}},
		{"git push -u origin feature", []store.PiOperationRule{store.PiRepositoryPush}},
		{"git push --set-upstream origin HEAD:refs/heads/feature", []store.PiOperationRule{store.PiRepositoryPush}},
		{"cd /work/project && " + pr + " --push 2>&1 | tail -25", []store.PiOperationRule{store.PiPullRequestCreate, store.PiRepositoryPush}},
		{"cd /work/project && git push origin " + sha + ":refs/heads/feature 2>&1 | tail -8", []store.PiOperationRule{store.PiRepositoryPush}},
		{"cd /trusted && ./linear-create --team ENG --title Fix --body Text", []store.PiOperationRule{store.PiLinearIssueCreate}},
		{"/linked/linear-create --team ENG --title Fix --body Text", []store.PiOperationRule{store.PiLinearIssueCreate}},
		{"/linked/pr-create --title Fix --body Text", nil},
		{linear + " && printf later", nil},
		{linear + " >output", nil},
		{linear + " &", nil},
		{linear + "\nprintf later", nil},
		{strings.Replace(linear, "Fix empty list", "$(printf title)", 1), nil},
		{"TOKEN=from-model " + linear, nil},
		{"pr-create --title foo --body bar", nil},
		{pr + " --disclosure-approval-file /tmp/claim", nil},
		{pr + " --push --repo example/other", nil},
		{pr + " --push --head main", nil},
		{pr + " --push --base feature", nil},
		{"git push origin +" + sha + ":refs/heads/feature", nil},
		{"git push origin " + sha + ":refs/heads/deploy-prod", nil},
		{"git push origin " + sha + ":refs/heads/main", nil},
		{"git push origin " + sha + ":refs/heads/feature --follow-tags", nil},
		{"git push origin :refs/heads/feature", nil},
		{"git push origin +HEAD:refs/heads/feature", nil},
		{"git push origin +feature", nil},
		{"git push origin other", nil},
		{"git push origin HEAD", nil},
		{"git push origin HEAD:feature", nil},
		{"git push origin feature:refs/heads/feature", nil},
		{"git push --force origin feature", nil},
		{"git push --no-verify origin feature", nil},
		{"git push -u origin", nil},
		{"git push origin feature -u", nil},
		{"git push -u upstream feature", nil},
	} {
		t.Run(tt.command, func(t *testing.T) {
			var got []store.PiOperationRule
			if words, _ := operationCall(tt.command, "/work/project", "/home/user"); len(words) > 0 {
				got = operationRules(cfg, words, gitAndGitHub)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
	shaPush := "git push origin " + sha + ":refs/heads/feature"
	headPush := "git push origin HEAD:refs/heads/feature"
	branchPush := "git push -u origin feature"
	listConfig := "config --null --list"
	for _, tt := range []struct {
		name, program, value string
		args, push           string
	}{
		{"multiple push remotes", "git", "https://github.com/example/project.git\nhttps://github.com/other/target.git", "remote get-url --push --all origin", shaPush},
		{"custom default branch", "gh", "example/project\tfeature\ttrue", "api --hostname github.com repos/example/project --jq " + githubPushMetadata, branchPush},
		{"public repository", "gh", "example/project\tmain\tfalse", "api --hostname github.com repos/example/project --jq " + githubPushMetadata, headPush},
		{"unsigned commit", "git", "tree hash\n\ngpgsig appears only in the message", "cat-file commit " + sha, branchPush},
		{"tag following", "git", "true", "config --default off --get push.followTags", shaPush},
		{"a ref named HEAD", "git", "refs/heads/HEAD\nrefs/heads/feature", "for-each-ref --format=%(refname) refs/heads/feature refs/HEAD refs/heads/HEAD refs/tags/HEAD refs/remotes/HEAD", headPush},
		{"unreadable refs", "git", "", "for-each-ref --format=%(refname) refs/heads/feature refs/HEAD refs/heads/HEAD refs/tags/HEAD refs/remotes/HEAD", headPush},
		{"a push refspec mapping", "git", "remote.origin.url\nu\x00remote.origin.push\nrefs/heads/feature:refs/heads/main", listConfig, branchPush},
		{"pushing to an upstream elsewhere", "git", "remote.origin.url\nu\x00push.default\nupstream\x00branch.feature.merge\nrefs/heads/main", listConfig, branchPush},
		{"unreadable configuration", "git", "", listConfig, branchPush},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inspect := func(program string, args ...string) string {
				if program == tt.program && strings.Join(args, " ") == tt.args {
					return tt.value
				}
				return gitAndGitHub(program, args...)
			}
			if rules := operationRules(cfg, operationWords(tt.push), inspect); len(rules) != 0 {
				t.Fatalf("unexpected rules %v", rules)
			}
		})
	}
	// An upstream of the same name leaves a destination-less push in place.
	sameUpstream := func(program string, args ...string) string {
		if program == "git" && strings.Join(args, " ") == listConfig {
			return "remote.origin.url\nu\x00push.default\nupstream\x00branch.feature.merge\nrefs/heads/feature"
		}
		return gitAndGitHub(program, args...)
	}
	if got := operationRules(cfg, operationWords(branchPush), sameUpstream); !slices.Equal(got, []store.PiOperationRule{store.PiRepositoryPush}) {
		t.Errorf("push to a same-named upstream got %v", got)
	}
	cfg.PushRepositories = nil
	if got := operationRules(cfg, operationWords(pr+" --push"), gitAndGitHub); len(got) != 0 {
		t.Errorf("push without opt-in got %v", got)
	}
}

func operationWords(command string) []string {
	words, _ := operationCall(command, "/work/project", "/home/user")
	return words
}

// TestOperationCall covers the shapes agents write around a wrapper, and
// keeps the directory the inspections run in tied to the last cd.
func TestOperationCall(t *testing.T) {
	const cwd, home = "/work/project", "/home/user"
	pr := []string{"/home/user/bin/pr-create", "--title", "T"}
	for _, tt := range []struct {
		command string
		words   []string
		dir     string
	}{
		{"git status", []string{"git", "status"}, cwd},
		{"cd /work/other && git status", []string{"git", "status"}, "/work/other"},
		{"cd -- /work/a/ && cd /work/b && git status", []string{"git", "status"}, "/work/b"},
		{"cd ~ && git status", []string{"git", "status"}, home},
		{`cd "$HOME/src" && git status`, []string{"git", "status"}, home + "/src"},
		{"cd ~/src && git status", []string{"git", "status"}, home + "/src"},
		{`"$HOME/bin/pr-create" --title T`, pr, cwd},
		{`"${HOME}/bin/pr-create" --title T`, pr, cwd},
		{`"$HOME"/bin/pr-create --title T`, pr, cwd},
		{"$HOME/bin/pr-create --title T", pr, cwd},
		{"~/bin/pr-create --title T", pr, cwd},
		{"cd /work/tools && ./skills/create --team S", []string{"/work/tools/skills/create", "--team", "S"}, "/work/tools"},
		{"skills/create --team S", []string{"/work/project/skills/create", "--team", "S"}, cwd},
		{"~/bin/pr-create --title T 2>&1 | tail -25", pr, cwd},
		{"~/bin/pr-create --title T | head -n 5", pr, cwd},
		{"~/bin/pr-create --title T | tail", pr, cwd},
		{"~/bin/pr-create --title T | tail -n5", pr, cwd},
		{`"~/bin/pr-create" --title T`, []string{"/work/project/~/bin/pr-create", "--title", "T"}, cwd},

		{"cd $W && git status", nil, ""},
		{`cd "$DIR" && git status`, nil, ""},
		{"cd project && git status", nil, ""},
		{"cd /work/a/../b && git status", nil, ""},
		{"cd -P /work && git status", nil, ""},
		{"cd /work /other && git status", nil, ""},
		{"cd /work >/dev/null && git status", nil, ""},
		{"cd /work || git status", nil, ""},
		{"cd /work; git status", nil, ""},
		{"printf x && cd /work && git status", nil, ""},
		{"cd /work && git status && git log", nil, ""},
		{"cd /work && (git status)", nil, ""},
		{"! git status", nil, ""},
		{"git status &", nil, ""},
		{"git status;", nil, ""},
		{"../tools/create --team S", nil, ""},
		{"/work/a/../create --team S", nil, ""},
		{"git status |& tail", nil, ""},
		{"git status | tail -f", nil, ""},
		{"git status | tail -n +5", nil, ""},
		{"git status | tail -n n5", nil, ""},
		{"git status | tail -5 notes", nil, ""},
		{"git status | tail -5 >out", nil, ""},
		{"git status | tee out", nil, ""},
		{"git status | tail | head", nil, ""},
		{"git status 2>/dev/null", nil, ""},
		{"git status >&2", nil, ""},
		{"git status 1>&2", nil, ""},
		{"git status 2>&1 >out", nil, ""},
		{"git status 2>&1 2>&1", nil, ""},
		{"git status <<<input", nil, ""},
		{"$HOMEX/pr-create --title T", nil, ""},
		{"${HOME:-/tmp}/pr-create --title T", nil, ""},
		{"${HOME}x/pr-create --title T", nil, ""},
		{"~other/pr-create --title T", nil, ""},
		{"~/pr-create --title $HOME", nil, ""},
		{"~/pr-create --body-file ~/pr.md", nil, ""},
		{"$(printf ~)/pr-create --title T", nil, ""},
		{"P=1 ~/pr-create --title T", nil, ""},
	} {
		t.Run(tt.command, func(t *testing.T) {
			words, dir := operationCall(tt.command, cwd, home)
			if !slices.Equal(words, tt.words) || dir != tt.dir {
				t.Errorf("got %q in %q, want %q in %q", words, dir, tt.words, tt.dir)
			}
		})
	}
	// A home the shell would split or glob when $HOME expands unquoted is
	// never expanded.
	if words, _ := operationCall("$HOME/pr-create", cwd, "/srv/agent home"); words != nil {
		t.Errorf("expanded an unsafe home to %q", words)
	}
}

func TestOperationRulesRespectExplicitPolicyAndPrecedeModel(t *testing.T) {
	cwd := t.TempDir()
	req := bashReq(cwd, "/trusted/pr-create --title example --body example")
	env := Env{
		Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{},
		OperationRules: func(grant.Call) []store.PiOperationRule { return []store.PiOperationRule{store.PiPullRequestCreate} },
		AutoMode: func(piauto.Request) piauto.Answer {
			t.Fatal("the model was consulted")
			return piauto.Answer{}
		},
	}
	if d := Decide(env, req); d.Decision != Allow || !slices.Equal(d.OperationRules, []store.PiOperationRule{store.PiPullRequestCreate}) {
		t.Fatalf("expected operation rule, got %+v", d)
	}
	env.Rules = sources(t, cwd, map[string]map[string][]string{"user settings": {"ask": {"Bash(/trusted/pr-create:*)"}}})
	if d := Decide(env, req); d.Decision != Ask || len(d.OperationRules) != 0 {
		t.Fatalf("expected explicit ask, got %+v", d)
	}
	// An operation rule speaks for the sandboxed command only: outside the
	// sandbox only the classifier decides, and with no classifier it asks.
	env.Rules = []Rules{}
	env.AutoMode = nil
	req.ToolInput["dangerouslyDisableSandbox"] = true
	if d := Decide(env, req); d.Decision != Ask || len(d.OperationRules) != 0 {
		t.Fatalf("expected sandbox approval, got %+v", d)
	}
}

func TestHookPersistsOperationCounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("GATE_INBOX_SKIP_PERMISSIONS", "")
	cfg := "[pi_operation_rules]\nlinear_issue_create = '/trusted/linear-create'\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cwd := t.TempDir()
	for _, command := range []string{"ls", "rg 'test.*pattern' .", "/trusted/linear-create --team ENG --title Test --body Test", "git branch --list", "tree -o notes"} {
		raw, err := json.Marshal(bashReq(cwd, command))
		if err != nil {
			t.Fatal(err)
		}
		Hook(strings.NewReader(string(raw)), dir, "fixture", "", nowForTest)
	}
	counts, err := db.PiOperationRuleCounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 4 || counts[store.PiReadOnly] != 3 || counts[store.PiLinearIssueCreate] != 1 ||
		counts[store.PiPullRequestCreate] != 0 || counts[store.PiRepositoryPush] != 0 {
		t.Fatalf("unexpected counts %v", counts)
	}
}

func TestReadOnlyRuleRejectsOptionsThatWriteOrExecute(t *testing.T) {
	for _, command := range []string{
		"git branch new-branch", "git branch -d to-delete", "git diff --output=local",
		"rg --pre=helper match", "tree -o output", "tree -aooutput",
	} {
		if readOnlyCommand(grant.Call{Cwd: t.TempDir(), Tool: "Bash", Input: map[string]any{"command": command}}) {
			t.Errorf("%q was treated as read-only", command)
		}
	}
}
