package pigate

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// Before the classifier, a shell call nothing else settled is sorted by what
// each command on it can reach:
//
//   - A local read searches or prints files (readOnlyCommands). Inside the
//     sandbox it may read anywhere but a credential store or the board's own
//     configuration; outside, only inside the working directory.
//   - A remote read only fetches from GitHub, a git remote or Google Cloud
//     (remoteReads). Inside the sandbox it runs; outside, only when the
//     settings' sandbox.excludedCommands lists it.
//   - A local change builds, tests or commits in the working tree
//     (localChanges). It runs without asking only inside the sandbox.
//   - A production change writes to a shared or remote system
//     (production.go). It asks, unless a rule settled it before this point.
//
// A line whose every command is a local read, remote read or local change it
// may run where it runs is allowed; anything else is the classifier's. A
// command that mentions tmux is never grouped: a tmux server runs what it is
// sent outside every sandbox.
//
// Outside the sandbox no git command is grouped. pi's sandbox keeps the model
// from writing .git/config and .git/hooks, but not the .git file of a worktree
// or a gitdir's commondir, either of which can point git at a configuration
// the model wrote, with a core.fsmonitor, diff driver or ssh command that git
// would then run uncontained.

const (
	localRead   = "local read"
	remoteRead  = "remote read"
	localChange = "local change"
)

// groupedAllow reports whether every command a shell call runs is in a group
// it may run without asking, with the reason naming the groups. reads says
// every command is a local read. contained says the call runs inside the
// sandbox, and configDir is the board's configuration directory, which no
// read reaches.
func groupedAllow(call grant.Call, contained bool, rules []Rules, configDir string) (reason string, reads, ok bool) {
	if call.Tool != "Bash" || call.Cwd == "" || !filepath.IsAbs(call.Cwd) {
		return "", false, false
	}
	command, _ := call.Input["command"].(string)
	parts, ok := groupParts(command, call.Cwd)
	if !ok || len(parts) == 0 {
		return "", false, false
	}
	var groups, from []string
	reads = true
	for _, part := range parts {
		group, label := commandGroup(call, part, contained, rules, configDir)
		if group == "" {
			return "", false, false
		}
		reads = reads && group == localRead
		if !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
		if label != "" && !slices.Contains(from, label) {
			from = append(from, label)
		}
	}
	reason = "every command it runs is a " + strings.Join(groups, " or a ")
	if contained {
		return reason + ", inside the sandbox", reads, true
	}
	reason += ", outside the sandbox"
	if slices.Contains(groups, localRead) {
		reason += ", reading only inside the working directory"
	}
	if len(from) != 0 {
		reason += ", and sandbox.excludedCommands in the " + strings.Join(from, " and ") + " lists its remote reads"
	}
	return reason, reads, true
}

// groupPart is one command on a line: its words, every directory it may run
// in after the cds before it, each of which may have failed, and whether a
// cd came before it at all.
type groupPart struct {
	words []string
	dirs  []string
	moved bool
}

// commandGroup is the group one command falls in where it runs, or "" for
// none, with the settings file whose sandbox.excludedCommands lets a remote
// read run outside the sandbox.
func commandGroup(call grant.Call, part groupPart, contained bool, rules []Rules, configDir string) (group, from string) {
	words := part.words
	// groupParts refused every word the shell would expand, so a word reaches
	// tmux, or its tmux-<uid> socket directory, only by spelling it. A jq
	// filter such as .items[].title is not a glob here. An excluded remote
	// read outside the sandbox still passes excludable's stricter check.
	if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(strings.ToLower(word), "tmux") }) {
		return "", ""
	}
	// A sed print is on the fast path only for files inside the working
	// directory, in the sandbox too: it is the scope the read was proved
	// for, not the sandbox-wide read the older commands group under.
	sed := false
	if inner, ok := unwrapReadWrapper(words); ok && len(inner) > 0 && inner[0] == "sed" {
		sed = true
	}
	// readable is whether a path, read from every directory the command may
	// run in, stays clear of secrets and, outside the sandbox, inside the
	// working directory.
	readable := func(path string) bool {
		for _, dir := range part.dirs {
			at := call
			at.Cwd = dir
			if holdsSecrets(at, path, configDir) {
				return false
			}
			if contained && !sed {
				continue
			}
			abs := path
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(dir, abs)
			}
			if !within(call.Cwd, abs) {
				return false
			}
		}
		return true
	}
	if contained {
		switch {
		case readable(".") && readsOnly(words, true, readable):
			return localRead, ""
		case remoteReads(words):
			return remoteRead, ""
		case localChanges(words):
			return localChange, ""
		}
		return "", ""
	}
	if inner, ok := unwrapReadWrapper(words); ok && len(inner) > 0 && programName(inner[0]) == "git" {
		return "", ""
	}
	if readable(".") && readsOnly(words, false, readable) {
		return localRead, ""
	}
	// Claude Code excludes no command after a cd, so neither does this.
	if !part.moved && remoteReads(words) && excludable(words) {
		if label, ok := excludingSource(strings.Join(words, " "), rules); ok {
			return remoteRead, label
		}
	}
	return "", ""
}

// groupParts is every command a shell line runs, and whether the line is only
// plain commands joined by ;, &&, || or a pipe, none with an assignment, a
// word the shell would expand, or a redirect other than to /dev/null or an
// open descriptor. A cd to a literal directory runs nothing of its own; each
// command after it may run in that directory or, had it failed, the one
// before.
func groupParts(command, cwd string) ([]groupPart, bool) {
	if command == "" || strings.ContainsRune(command, 0) {
		return nil, false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, false
	}
	dirs := []string{filepath.Clean(cwd)}
	moved := false
	var parts []groupPart
	var read func(stmt *syntax.Stmt) bool
	read = func(stmt *syntax.Stmt) bool {
		if stmt.Background || stmt.Coprocess || stmt.Negated {
			return false
		}
		if _, ok := redirectText(stmt.Redirs); !ok {
			return false
		}
		switch cmd := stmt.Cmd.(type) {
		case *syntax.BinaryCmd:
			switch cmd.Op {
			case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
				return read(cmd.X) && read(cmd.Y)
			}
		case *syntax.TimeClause:
			return cmd.Stmt != nil && read(cmd.Stmt)
		case *syntax.CallExpr:
			if len(cmd.Assigns) != 0 || len(cmd.Args) == 0 {
				return false
			}
			words := make([]string, 0, len(cmd.Args))
			for _, arg := range cmd.Args {
				word, ok := groupWord(arg)
				if !ok {
					return false
				}
				words = append(words, word)
			}
			if words[0] == "cd" {
				target, ok := cdTarget(words[1:])
				if !ok {
					return false
				}
				moved = true
				for _, dir := range dirs {
					next := target
					if !filepath.IsAbs(next) {
						next = filepath.Join(dir, next)
					}
					if next = filepath.Clean(next); !slices.Contains(dirs, next) {
						dirs = append(dirs, next)
					}
				}
				return true
			}
			parts = append(parts, groupPart{words: words, dirs: slices.Clone(dirs), moved: moved})
			return true
		}
		return false
	}
	for _, stmt := range file.Stmts {
		if !read(stmt) {
			return nil, false
		}
	}
	return parts, true
}

// cdTarget is the directory a cd's arguments name, when they name one
// literally: not the home directory, the last directory or an option.
func cdTarget(args []string) (string, bool) {
	if len(args) == 2 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "~") {
		return "", false
	}
	return args[0], true
}

// groupWord is one word as the command receives it, when the shell expands
// nothing in it. A brace pair in a plain word with no comma and no range is
// passed as written, which is how gh api fills {owner} and {repo} itself.
func groupWord(word *syntax.Word) (string, bool) {
	if len(word.Parts) == 1 {
		if lit, ok := word.Parts[0].(*syntax.Lit); ok && strings.ContainsAny(lit.Value, "{}") {
			v := lit.Value
			if strings.ContainsAny(v, `\!*?[]~,`) || strings.Contains(v, "..") {
				return "", false
			}
			return v, true
		}
	}
	var out strings.Builder
	if !literalWord(&out, word.Parts, false) {
		return "", false
	}
	return out.String(), true
}

// remoteReads reports whether a command only reads from GitHub, a git remote
// or Google Cloud.
func remoteReads(words []string) bool {
	if len(words) < 2 {
		return false
	}
	switch words[0] {
	case "gh":
		return ghReads(words[1:])
	case "git":
		return gitFetches(words[1:])
	case "gcloud":
		return gcloudReads(words[1:])
	}
	return false
}

// ghReads reports whether a gh command only reads. --web opens a browser,
// and a jq filter or template that reads the environment could print the
// GitHub token.
func ghReads(args []string) bool {
	if args[0] == "api" {
		return ghAPIReads(args[1:])
	}
	reads := map[string][]string{
		"pr":    {"view", "list", "checks", "diff", "status"},
		"run":   {"view", "list"},
		"issue": {"view", "list"},
		"repo":  {"view"},
	}
	if len(args) < 2 || !slices.Contains(reads[args[0]], args[1]) {
		return false
	}
	rest := args[2:]
	for i, a := range rest {
		flag, value, attached := strings.Cut(a, "=")
		switch {
		case strings.HasPrefix(flag, "--w"), strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "w"):
			return false
		case flag == "--jq" || flag == "--template" || a == "-q" || a == "-t":
			if !attached {
				if i+1 >= len(rest) {
					return false
				}
				value = rest[i+1]
			}
			if readsEnv(value) {
				return false
			}
		case strings.HasPrefix(a, "-q") || strings.HasPrefix(a, "-t"):
			if readsEnv(a[2:]) {
				return false
			}
		}
	}
	return true
}

// ghAPIReads reports whether gh api arguments make one GET or HEAD request:
// no fields, no request body, no method but GET or HEAD, no header that
// overrides the method, and one endpoint on the configured host. Any option
// not named here is refused.
func ghAPIReads(args []string) bool {
	endpoints := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		flag, value, attached := strings.Cut(a, "=")
		takesValue := slices.Contains([]string{"--jq", "--template", "--preview", "--header", "--method"}, flag) ||
			slices.Contains([]string{"-q", "-t", "-p", "-H", "-X"}, a)
		switch {
		case slices.Contains([]string{"--paginate", "--slurp", "-i", "--include", "--silent", "--verbose"}, a):
			continue
		case takesValue:
			if !attached {
				if i++; i >= len(args) {
					return false
				}
				value = args[i]
			}
		case strings.HasPrefix(a, "-"):
			return false
		default:
			endpoints++
			if strings.Contains(a, "://") {
				return false
			}
			continue
		}
		switch flag {
		case "--jq", "-q", "--template", "-t":
			if readsEnv(value) {
				return false
			}
		case "--header", "-H":
			if lower := strings.ToLower(value); strings.Contains(lower, "method") || strings.Contains(lower, "override") {
				return false
			}
		case "--method", "-X":
			if !strings.EqualFold(value, "GET") && !strings.EqualFold(value, "HEAD") {
				return false
			}
		}
	}
	return endpoints == 1
}

// readsEnv reports whether a jq filter or Go template could read the
// environment.
func readsEnv(value string) bool {
	return strings.Contains(strings.ToLower(value), "env")
}

// gitFetches reports whether a git command is a fetch or ls-remote with no
// option that runs a program or loads other configuration, and no remote
// helper (ext::, fd::) that would run one.
func gitFetches(args []string) bool {
	if args[0] != "fetch" && args[0] != "ls-remote" {
		return false
	}
	risky := riskyOptions["git"]
	return !slices.ContainsFunc(args[1:], func(a string) bool {
		return riskyOption(a, risky.long, risky.short) || strings.Contains(a, "::")
	})
}

// gcloudReads reports whether a gcloud command reads logs or lists or
// describes resources, and changes nothing. A secret version access prints
// the secret, so it is not a read here.
func gcloudReads(args []string) bool {
	if _, writes := cloudWrites("gcloud", args); writes {
		return false
	}
	if slices.ContainsFunc(args, func(a string) bool {
		lower := strings.ToLower(a)
		return strings.Contains(lower, "access") || strings.HasPrefix(lower, "--flags-file")
	}) {
		return false
	}
	var leading []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		leading = append(leading, a)
	}
	if len(leading) >= 2 && leading[0] == "logging" && leading[1] == "read" {
		return true
	}
	// A resource can be named list or describe, so no other verb may come
	// before one: gcloud functions call list calls a function.
	for i, a := range leading {
		if a == "list" || a == "describe" {
			return true
		}
		if i > 0 && (slices.Contains([]string{"call", "execute", "exec", "connect", "attach", "run"}, a) ||
			slices.ContainsFunc([]string{"create-", "delete-", "update-", "set-", "add-", "remove-"}, func(p string) bool { return strings.HasPrefix(a, p) })) {
			return false
		}
	}
	return false
}

// localChanges reports whether a command is a build, test, format or local
// commit known to change nothing outside the working tree and its
// repository: go test, build, vet and fmt without a program of the caller's
// to run, gofmt, and git add, commit and a switch that keeps local changes.
func localChanges(words []string) bool {
	switch words[0] {
	case "gofmt":
		return true
	case "go":
		if len(words) < 2 || !slices.Contains([]string{"test", "build", "vet", "fmt"}, words[1]) {
			return false
		}
		return !slices.ContainsFunc(words[2:], func(a string) bool {
			flag, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
			return strings.HasPrefix(a, "-") && slices.Contains([]string{"exec", "toolexec", "vettool", "C", "overlay", "modfile"}, flag)
		})
	case "git":
		if len(words) < 2 {
			return false
		}
		switch words[1] {
		case "add", "commit":
			return true
		case "switch":
			return !slices.ContainsFunc(words[2:], func(a string) bool {
				return riskyOption(a, []string{"--discard-changes", "--force", "--force-create"}, []string{"f", "C"})
			})
		}
	}
	return false
}
