package pigate

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// fakeRepo answers the git and gh reads privateBranchPush makes.
type fakeRepo struct {
	head     string   // what git symbolic-ref HEAD prints
	refs     []string // local refs
	config   []string // key=value, as git config --list prints them
	pushURLs []string
	metadata string // full name, default branch and private, as gh api prints them
}

// privateRepo is a checkout of the private repository example/proj on the
// feature branch feat/x.
func privateRepo() fakeRepo {
	return fakeRepo{
		head: "refs/heads/feat/x",
		refs: []string{"refs/heads/feat/x", "refs/heads/main", "refs/remotes/origin/main", "refs/tags/v1"},
		config: []string{"remote.origin.url=https://github.com/example/proj.git",
			"branch.feat/x.remote=origin", "branch.feat/x.merge=refs/heads/feat/x"},
		pushURLs: []string{"https://github.com/example/proj.git"},
		metadata: "example/proj\tmain\ttrue",
	}
}

func (r fakeRepo) with(config ...string) fakeRepo {
	r.config = slices.Concat(r.config, config)
	return r
}

func (r fakeRepo) inspect(program string, args ...string) string {
	if program == "gh" {
		return r.metadata
	}
	switch args[0] {
	case "symbolic-ref":
		return r.head
	case "config":
		var entries []string
		for _, entry := range r.config {
			if key, value, ok := strings.Cut(entry, "="); ok {
				entries = append(entries, key+"\n"+value)
			} else {
				entries = append(entries, entry)
			}
		}
		return strings.Join(entries, "\x00")
	case "remote":
		return strings.Join(r.pushURLs, "\n")
	case "for-each-ref":
		var matched []string
		for _, ref := range r.refs {
			if slices.ContainsFunc(args[2:], func(pattern string) bool {
				return ref == pattern || strings.HasPrefix(ref, pattern+"/")
			}) {
				matched = append(matched, ref)
			}
		}
		return strings.Join(matched, "\n")
	}
	return ""
}

func TestPrivateBranchPushSendsOnlyTheFeatureBranch(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"origin"},
		{"origin", "feat/x"},
		{"-u", "origin", "feat/x"},
		{"--set-upstream", "origin", "HEAD"},
		{"origin", "HEAD:feat/x"},
		{"origin", "refs/heads/feat/x:refs/heads/feat/x"},
		{"-q", "origin", "feat/x:feat/x"},
		{"origin", "feat/x", "--verbose"},
	} {
		if !privateBranchPush(args, privateRepo().inspect) {
			t.Errorf("git push %q: want a private branch push", args)
		}
	}
	for _, args := range [][]string{
		{"--force"}, {"-f", "origin", "feat/x"}, {"--force-with-lease"}, {"--tags"}, {"--follow-tags"},
		{"--all"}, {"--mirror"}, {"--delete", "origin", "feat/x"}, {"--no-verify"}, {"-o", "ci.skip"},
		{"--dry-run"}, {"--repo=origin"}, {"--", "origin"}, {""},
		{"origin", "feat/x", "feat/y"},
		{"origin", "main"},
		{"origin", "feat/x:main"},
		{"origin", "HEAD:main"},
		{"origin", "feat/x:feat/y"},
		{"origin", "+feat/x"},
		{"origin", ":feat/x"},
		{"origin", "v1"},
		{"origin", "refs/tags/v1"},
		{"origin", "origin/main:feat/x"},
		// A URL or an unconfigured name goes where no lookup below describes.
		{"https://github.com/example/proj.git", "feat/x"},
		{"upstream", "feat/x"},
	} {
		if privateBranchPush(args, privateRepo().inspect) {
			t.Errorf("git push %q: want no private branch push", args)
		}
	}
}

func TestPrivateBranchPushReadsTheRepository(t *testing.T) {
	repo := privateRepo
	on := func(head string, refs ...string) fakeRepo {
		r := repo()
		r.head, r.refs = head, refs
		return r
	}
	for name, c := range map[string]struct {
		repo fakeRepo
		args []string
		want bool
	}{
		"push.default=current":                  {repo().with("push.default=current"), nil, true},
		"push.default=upstream on its own name": {repo().with("push.default=upstream"), nil, true},
		"submodules only checked":               {repo().with("push.recursesubmodules=check"), nil, true},
		"follow tags turned off":                {repo().with("push.followtags=false"), nil, true},
		"the push remote":                       {repo().with("remote.fork.url=https://github.com/example/proj.git", "branch.feat/x.pushremote=fork"), nil, true},

		"detached HEAD":                            {on("", "refs/heads/feat/x"), nil, false},
		"on main":                                  {on("refs/heads/main", "refs/heads/main"), nil, false},
		"on a release branch":                      {on("refs/heads/release/2", "refs/heads/release/2"), nil, false},
		"a branch named like a ref":                {on("refs/heads/heads/main", "refs/heads/heads/main"), []string{"origin", "HEAD:heads/main"}, false},
		"a branch with no commits":                 {on("refs/heads/feat/x"), []string{"origin", "feat/x"}, false},
		"a tag named HEAD":                         {on("refs/heads/feat/x", "refs/heads/feat/x", "refs/tags/HEAD"), []string{"origin", "HEAD"}, false},
		"a tag named like the branch":              {on("refs/heads/feat/x", "refs/heads/feat/x", "refs/tags/feat/x"), []string{"origin", "feat/x"}, false},
		"the repository's default branch":          {fakeRepo{repo().head, repo().refs, repo().config, repo().pushURLs, "example/proj\tfeat/x\ttrue"}, nil, false},
		"a public repository":                      {fakeRepo{repo().head, repo().refs, repo().config, repo().pushURLs, "example/proj\tmain\tfalse"}, nil, false},
		"a repository gh cannot read":              {fakeRepo{repo().head, repo().refs, repo().config, repo().pushURLs, ""}, nil, false},
		"a redirected repository":                  {fakeRepo{repo().head, repo().refs, repo().config, repo().pushURLs, "other/proj\tmain\ttrue"}, nil, false},
		"push URLs in two repositories":            {fakeRepo{repo().head, repo().refs, repo().config, []string{"https://github.com/example/proj.git", "https://github.com/other/proj.git"}, repo().metadata}, nil, false},
		"a push URL off GitHub":                    {fakeRepo{repo().head, repo().refs, repo().config, []string{"https://gitlab.com/example/proj.git"}, repo().metadata}, nil, false},
		"no push URL":                              {fakeRepo{repo().head, repo().refs, repo().config, nil, repo().metadata}, nil, false},
		"a push mapping":                           {repo().with("remote.origin.push=refs/heads/*:refs/heads/*"), nil, false},
		"a mirror remote":                          {repo().with("remote.origin.mirror=true"), nil, false},
		"a remote helper":                          {repo().with("remote.origin.vcs=hg"), nil, false},
		"follow tags":                              {repo().with("push.followtags"), nil, false},
		"submodules pushed":                        {repo().with("push.recursesubmodules=on-demand"), nil, false},
		"submodule.recurse":                        {repo().with("submodule.recurse=true"), nil, false},
		"push.default=matching":                    {repo().with("push.default=matching"), nil, false},
		"push.default=nothing":                     {repo().with("push.default=nothing"), nil, false},
		"push.default=upstream on another name":    {repo().with("push.default=upstream", "branch.feat/x.merge=refs/heads/main"), nil, false},
		"a default push remote that is not one":    {repo().with("remote.pushdefault=fork"), nil, false},
		"a branch push remote that is not one":     {repo().with("branch.feat/x.pushremote=fork"), nil, false},
		"a push mapping on the named remote":       {repo().with("remote.fork.url=https://github.com/example/proj.git", "remote.fork.push=+refs/heads/*"), []string{"fork"}, false},
		"the push remote's mapping, named nowhere": {repo().with("remote.fork.url=https://github.com/example/proj.git", "remote.fork.push=+refs/heads/*", "branch.feat/x.pushremote=fork"), nil, false},
	} {
		if got := privateBranchPush(c.args, c.repo.inspect); got != c.want {
			t.Errorf("%s: git push %q = %v, want %v", name, c.args, got, c.want)
		}
	}
}

func TestPrivatePullRequestReadsTheRepository(t *testing.T) {
	saved := repoVisibility
	t.Cleanup(func() { repoVisibility = saved })
	var looked string
	repoVisibility = func(_, repo string) string {
		looked = repo
		switch {
		case repo == "" || strings.HasPrefix(repo, "example/"):
			return "PRIVATE"
		case repo == "corp/tool":
			return "INTERNAL"
		case repo == "open/proj":
			return "PUBLIC"
		}
		return ""
	}
	for command, want := range map[string]bool{
		"pr create --fill":                                    true,
		"pr create -t T -b B --draft":                         true,
		"pr create --title=T --body-file body.md":             true,
		"pr create -B feat/y -H feat/x -r reviewer -l bug -w": true,
		"pr create -R example/proj --fill":                    true,
		"pr create -Rexample/proj -f":                         true,
		"pr create --repo=corp/tool --fill":                   true,
		"pr create -R open/proj -R example/proj --fill":       true,

		"pr create -R open/proj --fill":          false,
		"pr create -Ropen/proj --fill":           false,
		"pr create --repo open/proj --fill":      false,
		"pr create -R example/proj -R open/proj": false,
		"pr create -R unknown/proj --fill":       false,
		"pr create --fill --bogus":               false,
		"pr create --fill=true":                  false,
		"pr create -df":                          false,
		"pr create -t":                           false,
		"pr create a-title":                      false,
		"pr merge 12":                            false,
		"pr view":                                false,
		"issue create -t T -b B":                 false,
		"pr":                                     false,
	} {
		if got := privatePullRequest(strings.Fields(command), "/repo"); got != want {
			t.Errorf("gh %s = %v, want %v (looked up %q)", command, got, want, looked)
		}
	}
	repoVisibility = func(string, string) string { return "" }
	if privatePullRequest([]string{"pr", "create", "--fill"}, "/repo") {
		t.Error("gh pr create in a checkout gh cannot read: want no private pull request")
	}
}

// A feature branch pushed to, or a pull request opened in, a private
// repository is left to the classifier, which can tell whether the user
// asked for it. Every other push or pull request still asks, and the danger
// list still denies what it names.
func TestDecideLeavesPrivateBranchWorkToTheClassifier(t *testing.T) {
	cwd := t.TempDir()
	stubGit(t, "feat/x", "PRIVATE")
	var dirs []string
	pushInspector = func(_ context.Context, dir string) inspectCommand {
		dirs = append(dirs, dir)
		return privateRepo().inspect
	}
	asked := 0
	env := groupEnv(t, true, []Rules{}, &asked)
	for _, req := range []Request{
		bashReq(cwd, "git push -u origin feat/x"),
		bashReq(cwd, "gh pr create --fill"),
		outsideReq(cwd, "git push"),
		outsideReq(cwd, "cd "+cwd+" && gh pr create -t T -b B 2>&1 | tail -3"),
	} {
		asked = 0
		d := Decide(env, req)
		if d.Decision != Ask || asked != 1 || strings.Contains(d.Reason, "production change") {
			t.Errorf("%q: %+v (classifier asked %d), want the classifier's question", req.ToolInput["command"], d, asked)
		}
	}
	if len(dirs) != 2 || dirs[0] != cwd || dirs[1] != cwd {
		t.Errorf("git read in %q, want %q twice", dirs, cwd)
	}
	allowed := 0
	if d := Decide(autoEnv(0.04, &allowed), bashReq(cwd, "git push origin feat/x")); d.Decision != Allow || allowed != 1 {
		t.Errorf("a push the classifier allows: %+v (classifier asked %d), want it to run", d, allowed)
	}

	for command, want := range map[string]string{
		"git commit -am wip && git push":          "production change: git push",
		"git push origin feat/x:feat/y":           "production change: git push",
		"git push --tags":                         "production change: git push",
		"git push origin v1":                      "production change: git push",
		"git -C " + cwd + " push":                 "production change: git push",
		"gh pr create --fill && gh pr view --web": "production change: gh pr create",
		"GH_REPO=open/proj gh pr create --fill":   "production change: gh pr create",
	} {
		asked = 0
		if d := Decide(env, bashReq(cwd, command)); d.Decision != Ask || asked != 0 || !strings.HasPrefix(d.Reason, want) {
			t.Errorf("%q: %+v (classifier asked %d), want an ask beginning %q", command, d, asked, want)
		}
	}
	for _, command := range []string{"git push origin main", "git push --force", "git push origin +feat/x"} {
		if d := Decide(env, bashReq(cwd, command)); d.Decision != Deny || !strings.Contains(d.Reason, "danger list") {
			t.Errorf("%q: %+v, want the danger list's deny", command, d)
		}
	}
	pushInspector = func(context.Context, string) inspectCommand {
		r := privateRepo()
		r.metadata = "example/proj\tmain\tfalse"
		return r.inspect
	}
	if d := Decide(env, bashReq(cwd, "git push")); d.Decision != Ask || !strings.HasPrefix(d.Reason, "production change: git push") {
		t.Errorf("a push to a public repository: %+v, want the production ask", d)
	}
	stubGit(t, "feat/x", "PUBLIC")
	if d := Decide(env, bashReq(cwd, "gh pr create --fill")); d.Decision != Deny {
		t.Errorf("a pull request in a public repository: %+v, want the danger list's deny", d)
	}
}
