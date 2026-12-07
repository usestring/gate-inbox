package pigate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
	"mvdan.cc/sh/v3/syntax"
)

func configuredOperationRules(configDir string, call grant.Call) []store.PiOperationRule {
	command, _ := call.Input["command"].(string)
	if call.Tool != "Bash" || !filepath.IsAbs(call.Cwd) || command == "" {
		return nil
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return nil
	}
	rules := cfg.PiOperationRules
	if len(rules.LinearIssueCreate) == 0 && len(rules.PullRequestCreate) == 0 && len(rules.PushRepositories) == 0 {
		return nil
	}
	words, dir := operationCall(command, call.Cwd, call.Home)
	if len(words) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return operationRules(rules, words, inspectIn(ctx, dir))
}

type inspectCommand func(program string, args ...string) string

// inspectIn runs git or gh in dir and returns its trimmed output, or "" when
// it fails. git reads no replacement refs and fetches no missing objects.
func inspectIn(ctx context.Context, dir string) inspectCommand {
	return func(program string, args ...string) string {
		if program == "git" {
			args = append([]string{"--no-replace-objects"}, args...)
		}
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
}

func operationRules(cfg config.PiOperationRules, words []string, inspect inspectCommand) []store.PiOperationRule {
	if len(words) > 1 && words[0] == "git" && words[1] == "push" {
		refspec, ok := pushRefspec(words[2:])
		if ok && checkedBranchPush(cfg.PushRepositories, refspec, inspect) {
			return []store.PiOperationRule{store.PiRepositoryPush}
		}
		return nil
	}
	// PATH lookups and alternate spellings could select an executable from
	// the worktree instead of the operator's trusted copy.
	if !filepath.IsAbs(words[0]) {
		return nil
	}
	switch {
	case slices.Contains(cfg.LinearIssueCreate, words[0]):
		flags, ok := createFlags(words[1:], []string{
			"--team", "--title", "--body", "--state", "--parent", "--assignee",
			"--assignee-email", "--project", "--repo", "--milestone", "--label",
		}, nil)
		if ok && flags["--team"] != "" && flags["--title"] != "" && flags["--body"] != "" && flags["--body"] != "-" {
			return []store.PiOperationRule{store.PiLinearIssueCreate}
		}
	case slices.Contains(cfg.PullRequestCreate, words[0]):
		flags, ok := createFlags(words[1:], []string{
			"--repo", "--title", "--body", "--body-file", "--head", "--base",
			"--assignee", "--merge-dependency",
		}, []string{"--draft", "--ui-evidence-required", "--push"})
		if !ok || flags["--title"] == "" || (flags["--body"] == "" && flags["--body-file"] == "") {
			return nil
		}
		if flags["--push"] == "" {
			return []store.PiOperationRule{store.PiPullRequestCreate}
		}
		if checkedPRPush(cfg.PushRepositories, flags, inspect) {
			return []store.PiOperationRule{store.PiPullRequestCreate, store.PiRepositoryPush}
		}
	}
	return nil
}

func createFlags(args, valueFlags, switches []string) (map[string]string, bool) {
	flags := make(map[string]string)
	for len(args) != 0 {
		name := args[0]
		args = args[1:]
		if _, duplicate := flags[name]; duplicate && name != "--label" {
			return nil, false
		}
		switch {
		case slices.Contains(switches, name):
			flags[name] = "true"
		case slices.Contains(valueFlags, name) && len(args) != 0:
			flags[name], args = args[0], args[1:]
		default:
			return nil, false
		}
	}
	return flags, true
}

func checkedPRPush(repositories []string, flags map[string]string, inspect inspectCommand) bool {
	target := pushTarget(repositories, inspect)
	if target.repo == "" || (flags["--head"] != "" && flags["--head"] != target.branch) {
		return false
	}
	if repo := flags["--repo"]; repo != "" && !strings.EqualFold(target.repo, repo) {
		return false
	}
	// The wrapper uses its base to inspect outgoing commits and disclosure.
	if base := flags["--base"]; base != target.base && (base != "" || target.base != "main") {
		return false
	}
	return true
}

// pushRefspec reads the push shapes agents write: origin and one refspec,
// optionally after -u, which only records the upstream locally.
func pushRefspec(args []string) (string, bool) {
	if len(args) == 3 && (args[0] == "-u" || args[0] == "--set-upstream") {
		args = args[1:]
	}
	if len(args) != 2 || args[0] != "origin" {
		return "", false
	}
	return args[1], true
}

// checkedBranchPush accepts a refspec that sends the checked-out commit to the
// current branch: <branch>, HEAD:refs/heads/<branch> or
// <full-sha>:refs/heads/<branch>.
func checkedBranchPush(repositories []string, refspec string, inspect inspectCommand) bool {
	target := pushTarget(repositories, inspect)
	// Public repositories need the disclosure check in the PR wrapper.
	if target.repo == "" || !target.private {
		return false
	}
	head := inspect("git", "rev-parse", "--verify", "HEAD^{commit}")
	if !commitHash.MatchString(head) {
		return false
	}
	branchRef := "refs/heads/" + target.branch
	source, destination, explicit := strings.Cut(refspec, ":")
	switch {
	case explicit && destination == branchRef && source == head:
	case explicit && destination == branchRef && source == "HEAD":
		// git pushes a ref named HEAD under refs/ in preference to HEAD
		// itself, which would send a commit this check never saw.
		refs := inspect("git", "for-each-ref", "--format=%(refname)", branchRef,
			"refs/HEAD", "refs/heads/HEAD", "refs/tags/HEAD", "refs/remotes/HEAD")
		if refs != branchRef {
			return false
		}
	// A leading + would force the push.
	case !explicit && refspec == target.branch && !strings.HasPrefix(refspec, "+"):
		if branchPushRemapped(target.branch, inspect) {
			return false
		}
	default:
		return false
	}
	// Compare against the live base so an old or locally changed tracking
	// ref cannot hide commits the push would publish.
	baseTip := inspect("gh", "api", "--hostname", "github.com", "repos/"+target.repo+"/git/ref/heads/"+target.base, "--jq", ".object.sha")
	if !commitHash.MatchString(baseTip) {
		return false
	}
	outgoing := strings.Fields(inspect("git", "rev-list", baseTip+".."+head))
	if len(outgoing) == 0 {
		return false
	}
	for _, sha := range outgoing {
		if !commitHash.MatchString(sha) {
			return false
		}
		header, _, _ := strings.Cut(inspect("git", "cat-file", "commit", sha), "\n\n")
		if !strings.Contains(header, "\ngpgsig ") {
			return false
		}
	}
	return true
}

// branchPushRemapped reports whether git could send a branch pushed without a
// destination somewhere other than the remote branch of the same name. A
// remote.origin.push mapping does that, and so does push.default=upstream
// with the branch tracking another one. Configuration it cannot read counts as
// remapped. --get would show only the last of several values, so it reads the
// whole list.
func branchPushRemapped(branch string, inspect inspectCommand) bool {
	read, upstream := false, false
	var merges []string
	for entry := range strings.SplitSeq(inspect("git", "config", "--null", "--list"), "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		switch key {
		case "remote.origin.url":
			read = true
		case "remote.origin.push":
			return true
		case "push.default":
			upstream = strings.EqualFold(value, "upstream") || strings.EqualFold(value, "tracking")
		case "branch." + branch + ".merge":
			merges = append(merges, value)
		}
	}
	return !read || (upstream && slices.ContainsFunc(merges, func(merge string) bool {
		return merge != "refs/heads/"+branch
	}))
}

type branchPushTarget struct {
	repo, branch, base string
	private            bool
}

const githubPushMetadata = `[.full_name, .default_branch, .private] | @tsv`

func pushTarget(repositories []string, inspect inspectCommand) branchPushTarget {
	if len(repositories) == 0 {
		return branchPushTarget{}
	}
	repo := githubRepository(inspect("git", "remote", "get-url", "--all", "origin"))
	pushRepo := githubRepository(inspect("git", "remote", "get-url", "--push", "--all", "origin"))
	if repo == "" || repo != pushRepo || !slices.ContainsFunc(repositories, func(allowed string) bool {
		return strings.EqualFold(repo, allowed)
	}) {
		return branchPushTarget{}
	}
	branch, ok := strings.CutPrefix(inspect("git", "symbolic-ref", "HEAD"), "refs/heads/")
	if !ok || branch == "" || branch == "main" || branch == "master" || strings.HasPrefix(branch, "deploy-") {
		return branchPushTarget{}
	}
	// Use the live default branch; origin/HEAD can be stale or missing.
	metadata := strings.Split(inspect("gh", "api", "--hostname", "github.com", "repos/"+repo, "--jq", githubPushMetadata), "\t")
	if len(metadata) != 3 || !strings.EqualFold(metadata[0], repo) ||
		metadata[1] == "" || metadata[1] == branch || (metadata[2] != "true" && metadata[2] != "false") {
		return branchPushTarget{}
	}
	// The explicit refspec must be the only thing pushed.
	for _, key := range []string{"push.followTags", "remote.origin.mirror", "push.recurseSubmodules"} {
		value := inspect("git", "config", "--default", "off", "--get", key)
		if value != "off" && value != "false" && value != "no" && value != "0" {
			return branchPushTarget{}
		}
	}
	return branchPushTarget{repo: repo, branch: branch, base: metadata[1], private: metadata[2] == "true"}
}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

var githubName = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+$`)

func githubRepository(remote string) string {
	if !strings.HasPrefix(remote, "https://github.com/") {
		ssh, url := strings.CutPrefix(remote, "ssh://")
		login, hostAndPath, ok := strings.Cut(ssh, "@")
		separator := ":"
		if url {
			separator = "/"
		}
		if !ok || login != "git" || !strings.HasPrefix(hostAndPath, "github.com"+separator) {
			return ""
		}
	}
	repo := workspec.RepoFromRemote(remote)
	if !githubName.MatchString(repo) {
		return ""
	}
	return strings.ToLower(repo)
}

// operationCall reads a Bash call that runs one command with static
// arguments, returning its words and the directory it runs in. It accepts the
// shapes agents write around a wrapper: cd steps joined by &&, stderr merged
// into stdout, and output trimmed by tail or head. Anything else, such as a
// second command or a shell expansion, could do more than the rule names.
func operationCall(command, cwd, home string) (words []string, dir string) {
	if strings.ContainsRune(command, 0) || !filepath.IsAbs(cwd) {
		return nil, ""
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, ""
	}
	steps := andSteps(file.Stmts[0])
	if len(steps) == 0 {
		return nil, ""
	}
	dir = filepath.Clean(cwd)
	for _, step := range steps[:len(steps)-1] {
		call := plainCall(step)
		if call == nil || len(step.Redirs) != 0 {
			return nil, ""
		}
		args, ok := homeArgs(command, call.Args, home)
		if !ok || args[0] != "cd" {
			return nil, ""
		}
		// CDPATH can send a relative name elsewhere, and cd resolves .. by
		// name while the kernel follows symlinks.
		target, ok := cdTarget(args[1:])
		if !ok || !filepath.IsAbs(target) || parentStep(target) {
			return nil, ""
		}
		dir = filepath.Clean(target)
	}
	last := steps[len(steps)-1]
	if pipe, ok := last.Cmd.(*syntax.BinaryCmd); ok {
		if pipe.Op != syntax.Pipe || len(last.Redirs) != 0 || !trimsOutput(pipe.Y) {
			return nil, ""
		}
		last = pipe.X
	}
	call := plainCall(last)
	if call == nil || !onlyMergesStderr(last.Redirs) {
		return nil, ""
	}
	// Only the program may name the home directory: agents spell the
	// operator's wrappers that way.
	program, ok := homeWord(command, call.Args[0], home)
	args, static := staticWords(call.Args[1:])
	if !ok || !static || parentStep(program) {
		return nil, ""
	}
	if !filepath.IsAbs(program) && strings.Contains(program, "/") {
		program = filepath.Join(dir, program)
	}
	return append([]string{program}, args...), dir
}

// andSteps lists the statements of an && chain, in order.
func andSteps(stmt *syntax.Stmt) []*syntax.Stmt {
	if stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown || stmt.Semicolon.IsValid() {
		return nil
	}
	and, ok := stmt.Cmd.(*syntax.BinaryCmd)
	if !ok || and.Op != syntax.AndStmt {
		return []*syntax.Stmt{stmt}
	}
	left, right := andSteps(and.X), andSteps(and.Y)
	if len(stmt.Redirs) != 0 || left == nil || right == nil {
		return nil
	}
	return append(left, right...)
}

func plainCall(stmt *syntax.Stmt) *syntax.CallExpr {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) == 0 ||
		stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown {
		return nil
	}
	return call
}

// onlyMergesStderr accepts no redirect, or only 2>&1, which opens no file.
func onlyMergesStderr(redirs []*syntax.Redirect) bool {
	if len(redirs) == 0 {
		return true
	}
	r := redirs[0]
	return len(redirs) == 1 && r.Op == syntax.DplOut && r.N != nil && r.N.Value == "2" &&
		r.Hdoc == nil && r.Word != nil && r.Word.Lit() == "1"
}

var lineCount = regexp.MustCompile(`^-(n ?)?[0-9]+$`)

// trimsOutput accepts a pipe stage that only shortens what it reads: tail or
// head with at most a line count, reading no file.
func trimsOutput(stmt *syntax.Stmt) bool {
	call := plainCall(stmt)
	if call == nil || len(stmt.Redirs) != 0 {
		return false
	}
	args := literalArgs(call)
	if len(args) == 0 || (args[0] != "tail" && args[0] != "head") {
		return false
	}
	return len(args) == 1 || lineCount.MatchString(strings.Join(args[1:], " "))
}

func homeArgs(source string, args []*syntax.Word, home string) ([]string, bool) {
	words := make([]string, len(args))
	for i, arg := range args {
		word, ok := homeWord(source, arg, home)
		if !ok {
			return nil, false
		}
		words[i] = word
	}
	return words, true
}

// safeHome excludes a home directory the shell would split or glob when an
// unquoted $HOME expands to it.
var safeHome = regexp.MustCompile(`^/[A-Za-z0-9/._@+-]*$`)

// homeWord spells a static word, or one that starts with ~/, $HOME or
// ${HOME}, as the shell passes it. The pi extension starts this hook and every
// shell call from pi's own environment, so HOME is the same in both.
func homeWord(source string, word *syntax.Word, home string) (string, bool) {
	parts := word.Parts
	if len(parts) == 0 || !safeHome.MatchString(home) {
		return staticWord(parts)
	}
	var out strings.Builder
	switch first := parts[0].(type) {
	case *syntax.ParamExp:
		if !plainHome(source, first) {
			return "", false
		}
		out.WriteString(home)
	case *syntax.DblQuoted:
		if first.Dollar || len(first.Parts) == 0 || !plainHome(source, first.Parts[0]) {
			return staticWord(parts)
		}
		out.WriteString(home)
		if !literalWord(&out, first.Parts[1:], true) {
			return "", false
		}
	case *syntax.Lit:
		rest, ok := strings.CutPrefix(first.Value, "~/")
		if first.Value == "~" && len(parts) == 1 {
			return home, true
		}
		if !ok {
			return staticWord(parts)
		}
		out.WriteString(home + "/")
		if !literalWord(&out, []syntax.WordPart{&syntax.Lit{Value: rest}}, false) {
			return "", false
		}
	default:
		return staticWord(parts)
	}
	if !literalWord(&out, parts[1:], false) {
		return "", false
	}
	spelled := out.String()
	if spelled != home && !strings.HasPrefix(spelled, home+"/") {
		return "", false
	}
	return spelled, true
}

// plainHome reads the source rather than the node's many operator fields, so
// a form this parser grows later cannot pass as a plain expansion.
func plainHome(source string, part syntax.WordPart) bool {
	param, ok := part.(*syntax.ParamExp)
	if !ok {
		return false
	}
	start, end := int(param.Pos().Offset()), int(param.End().Offset())
	if start < 0 || end > len(source) || start >= end {
		return false
	}
	text := source[start:end]
	return text == "$HOME" || text == "${HOME}"
}

// parentStep reports a .. component, which the kernel resolves through
// symlinks where a lexical comparison would not.
func parentStep(path string) bool {
	return slices.Contains(strings.Split(path, "/"), "..")
}

func literalArgs(call *syntax.CallExpr) []string {
	words, _ := staticWords(call.Args)
	return words
}

func staticWords(args []*syntax.Word) ([]string, bool) {
	words := make([]string, 0, len(args))
	for _, arg := range args {
		word, ok := staticWord(arg.Parts)
		if !ok {
			return nil, false
		}
		words = append(words, word)
	}
	return words, true
}

func staticWord(parts []syntax.WordPart) (string, bool) {
	var out strings.Builder
	if !literalWord(&out, parts, false) {
		return "", false
	}
	return out.String(), true
}

func literalWord(out *strings.Builder, parts []syntax.WordPart, quoted bool) bool {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(part.Value, "\\!") || (!quoted && strings.ContainsAny(part.Value, "*?[]{}~")) {
				return false
			}
			out.WriteString(part.Value)
		case *syntax.SglQuoted:
			if part.Dollar {
				return false
			}
			out.WriteString(part.Value)
		case *syntax.DblQuoted:
			if part.Dollar || !literalWord(out, part.Parts, true) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
