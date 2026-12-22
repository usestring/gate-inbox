package pigate

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/grant"
)

// A feature branch pushed to a private GitHub repository, or a pull request
// opened in one, is the agent's own work in progress. Only people with access
// to the repository see it, and nothing deploys from the branch. So it is not
// a production change: the classifier decides it, and it reads what the user
// asked for, so a push the user asked for runs and one they ruled out does not.
//
// Only a call that runs nothing else qualifies, after cd steps at most, so
// nothing earlier on the line can change where the push goes after the gate
// has looked. The gate reads the same git configuration the push will use.

// privateBranchWork reports whether a shell call only pushes a feature
// branch to, or opens a pull request in, a private GitHub repository.
func privateBranchWork(call grant.Call) bool {
	command, _ := call.Input["command"].(string)
	words, dir := operationCall(command, call.Cwd, call.Home)
	if len(words) < 2 {
		return false
	}
	switch {
	case words[0] == "git" && words[1] == "push":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return privateBranchPush(words[2:], pushInspector(ctx, dir))
	case words[0] == "gh":
		return privatePullRequest(words[1:], dir)
	}
	return false
}

// pushInspector is a variable so tests can answer for a repository.
var pushInspector = inspectIn

// plainPushOptions change neither what git push sends nor where: -u only
// records the upstream locally.
var plainPushOptions = []string{"-u", "--set-upstream", "-q", "--quiet", "-v", "--verbose"}

// privateBranchPush reports whether git push with args, run where inspect
// runs, sends only the checked-out branch, under its own name, to a private
// GitHub repository whose default branch it is not. A push that could also
// send tags, other branches or submodules, or that a remote's configuration
// could send elsewhere, does not qualify.
func privateBranchPush(args []string, inspect inspectCommand) bool {
	var positional []string
	for _, a := range args {
		switch {
		case slices.Contains(plainPushOptions, a):
		case a == "" || strings.HasPrefix(a, "-"):
			return false
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) > 2 {
		return false
	}
	branch, ok := strings.CutPrefix(inspect("git", "symbolic-ref", "--quiet", "HEAD"), "refs/heads/")
	if !ok || branch == "" || sharedBranch(branch) || refLikeBranch(branch) {
		return false
	}
	config := readGitConfig(inspect("git", "config", "--null", "--list"))
	remote := "origin"
	if len(positional) > 0 {
		remote = positional[0]
	} else if named, ok := config.first("branch."+branch+".pushremote", "remote.pushdefault", "branch."+branch+".remote"); ok {
		remote = named
	}
	// A name that is not a configured remote is a URL or a path, which no
	// repository lookup below describes.
	if _, ok := config.last("remote." + remote + ".url"); !ok {
		return false
	}
	// A push mapping, mirror or remote helper decides for itself what goes
	// where.
	for _, key := range []string{"remote." + remote + ".push", "remote." + remote + ".vcs"} {
		if _, ok := config.last(key); ok {
			return false
		}
	}
	if config.on("remote."+remote+".mirror") || config.on("push.followtags") || config.on("submodule.recurse") {
		return false
	}
	if mode, ok := config.last("push.recursesubmodules"); ok && !slices.Contains([]string{"no", "false", "off", "0", "check"}, strings.ToLower(mode)) {
		return false
	}
	if len(positional) < 2 {
		if !pushesOwnName(config, branch) {
			return false
		}
	} else if !branchRefspec(positional[1], branch, inspect) {
		return false
	}
	repo := ""
	for _, url := range strings.Split(inspect("git", "remote", "get-url", "--push", "--all", remote), "\n") {
		named := githubRepository(url)
		if named == "" || repo != "" && named != repo {
			return false
		}
		repo = named
	}
	if repo == "" {
		return false
	}
	// The live default branch, as the operation rules read it: a local
	// origin/HEAD can be stale or missing.
	metadata := strings.Split(inspect("gh", "api", "--hostname", "github.com", "repos/"+repo, "--jq", githubPushMetadata), "\t")
	return len(metadata) == 3 && strings.EqualFold(metadata[0], repo) && metadata[1] != "" &&
		!strings.EqualFold(metadata[1], branch) && metadata[2] == "true"
}

// pushesOwnName reports whether a push that names no refspec sends branch
// to the remote branch of the same name. push.default=matching would send
// every branch both sides have, and upstream sends it to the branch it
// tracks.
func pushesOwnName(config gitSettings, branch string) bool {
	mode, _ := config.last("push.default")
	switch strings.ToLower(mode) {
	case "", "simple", "current":
		return true
	case "upstream", "tracking":
		return !slices.ContainsFunc(config["branch."+branch+".merge"], func(merge string) bool {
			return merge != "refs/heads/"+branch
		})
	}
	return false
}

// branchRefspec reports whether spec sends the checked-out branch to the
// remote branch of the same name: <branch>, HEAD, or either of them, or its
// full ref, followed by :<branch> or :refs/heads/<branch>.
func branchRefspec(spec, branch string, inspect inspectCommand) bool {
	ref := "refs/heads/" + branch
	src, dst, explicit := strings.Cut(spec, ":")
	if !slices.Contains([]string{branch, ref, "HEAD"}, src) || explicit && dst != branch && dst != ref {
		return false
	}
	// git sends the local ref src names, and a tag, remote-tracking ref or
	// branch called HEAD or by the branch's name can take that name. Only
	// the branch may hold it, and it must have a commit to send.
	return inspect("git", "for-each-ref", "--format=%(refname)", ref, src,
		"refs/"+src, "refs/heads/"+src, "refs/tags/"+src, "refs/remotes/"+src) == ref
}

// refLikeBranch reports whether a branch name starts like a ref, as
// heads/main does. git matches a short destination such as heads/main
// against the remote's refs/heads/main.
func refLikeBranch(branch string) bool {
	first, _, _ := strings.Cut(branch, "/")
	return slices.Contains([]string{"refs", "heads", "tags", "remotes"}, first)
}

// gitSettings is git config --null --list output: each key's values, in the
// order git reads them. git prints section and variable names in lower case
// and branch and remote names as they are.
type gitSettings map[string][]string

func readGitConfig(out string) gitSettings {
	settings := gitSettings{}
	for entry := range strings.SplitSeq(out, "\x00") {
		if entry == "" {
			continue
		}
		key, value, found := strings.Cut(entry, "\n")
		if !found {
			// A key with no value is a true boolean.
			value = "true"
		}
		settings[key] = append(settings[key], value)
	}
	return settings
}

// last is the value git uses for key: the last one it read.
func (s gitSettings) last(key string) (string, bool) {
	values := s[key]
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

// first is the value of the first key set, in order.
func (s gitSettings) first(keys ...string) (string, bool) {
	for _, key := range keys {
		if value, ok := s.last(key); ok {
			return value, true
		}
	}
	return "", false
}

// on reports whether key is set to anything git reads as true. A value it
// cannot read counts as true.
func (s gitSettings) on(key string) bool {
	value, ok := s.last(key)
	return ok && !slices.Contains([]string{"false", "no", "off", "0", ""}, strings.ToLower(value))
}

// prCreateValued are the gh pr create options that take the next word as
// their value.
var prCreateValued = []string{"-a", "--assignee", "-B", "--base", "-b", "--body", "-F", "--body-file", "-H", "--head",
	"-l", "--label", "-m", "--milestone", "-p", "--project", "-r", "--reviewer", "-T", "--template", "-t", "--title",
	"--recover", "-R", "--repo"}

// prCreateSwitches are its options that take no value.
var prCreateSwitches = []string{"-d", "--draft", "--dry-run", "-e", "--editor", "-f", "--fill", "--fill-first",
	"--fill-verbose", "--no-maintainer-edit", "-w", "--web"}

// privatePullRequest reports whether gh with args opens a pull request in a
// private or internal repository: the one -R or --repo names, else the one
// gh picks for the checkout in dir. An option it does not know could name
// another repository, so it does not qualify.
func privatePullRequest(args []string, dir string) bool {
	if len(args) < 2 || args[0] != "pr" || args[1] != "create" {
		return false
	}
	repo := ""
	for i := 2; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "--") {
			// pflag reads -Rowner/repo as -R owner/repo.
			name, value, inline = args[i], "", false
			if len(name) > 2 && strings.HasPrefix(name, "-") {
				name, value, inline = name[:2], strings.TrimPrefix(name[2:], "="), true
			}
		}
		switch {
		case slices.Contains(prCreateSwitches, name) && !inline:
		case slices.Contains(prCreateValued, name):
			if !inline {
				if i+1 >= len(args) {
					return false
				}
				i++
				value = args[i]
			}
			if name == "-R" || name == "--repo" {
				repo = value
			}
		default:
			return false
		}
	}
	switch repoVisibility(dir, repo) {
	case "PRIVATE", "INTERNAL":
		return true
	}
	return false
}
