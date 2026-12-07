package pigate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// The read-only fast path is what Claude Code's default mode runs without
// asking: reading and searching inside the working directory. Everything it
// cannot read for certain asks.

// readOnlyTools read or search the path they are given.
var readOnlyTools = []string{"Read", "Grep", "Glob", "LS"}

// readOnlyCommands are shell commands that only read, each with the
// subcommands that keep it so ("" for the bare command, nil for any). The
// options that would make one write or run a program are refused in
// optionsOnlyRead.
var readOnlyCommands = map[string][]string{
	"ls": nil, "pwd": nil, "cat": nil, "head": nil, "tail": nil, "wc": nil,
	"file": nil, "stat": nil, "which": nil, "echo": nil, "grep": nil, "rg": nil,
	"tree": nil, "du": nil, "diff": nil, "find": nil, "df": nil, "jq": nil, "sort": nil,
	"uniq": nil, "cut": nil, "basename": nil, "dirname": nil, "realpath": nil, "date": nil,
	"git": {"status", "log", "diff", "show", "branch", "rev-parse", "ls-files", "blame", "rev-list", "show-ref", "ls-tree", "merge-base", "describe", "grep"},
	"go":  {"version", "env", "list"},
}

// readOnly reports whether call is on the fast path, and why.
func readOnly(call grant.Call, hint bool) (string, bool) {
	switch {
	case strings.HasPrefix(call.Tool, "mcp__"):
		if hint {
			return "its MCP server marks it read-only", true
		}
	case slices.Contains(readOnlyTools, call.Tool):
		if insideCwd(call) {
			return "it reads inside the working directory", true
		}
	case call.Tool == "Bash":
		if readOnlyCommand(call) {
			return "a read-only command inside the working directory", true
		}
	}
	return "", false
}

// insideCwd reports whether a file or search tool's target, and for a glob
// its pattern, stays inside the working directory, symlinks resolved.
func insideCwd(call grant.Call) bool {
	if call.Cwd == "" || !filepath.IsAbs(call.Cwd) {
		return false
	}
	target, _ := call.Input["path"].(string)
	if target == "" {
		target, _ = call.Input["file_path"].(string)
	}
	if target == "" {
		target = "."
	}
	for _, field := range []string{"pattern", "glob"} {
		if call.Tool == "Grep" && field == "pattern" {
			continue // a regular expression, not a path
		}
		if p, _ := call.Input[field].(string); filepath.IsAbs(p) || strings.HasPrefix(p, "~") || strings.Contains(p, "..") {
			return false
		}
	}
	return within(call.Cwd, target)
}

// within reports whether path, read from cwd, is cwd or under it, both
// before and after symlinks are resolved.
func within(cwd, path string) bool {
	if strings.HasPrefix(path, "~") {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	path = filepath.Clean(path)
	root := filepath.Clean(cwd)
	under := func(p, dir string) bool {
		return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
	}
	if !under(path, root) {
		return false
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	// A path that does not exist yet is judged by the nearest directory
	// above it that does, which is where a symlink out would be.
	for p := path; ; p = filepath.Dir(p) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return under(resolved, resolvedRoot)
		}
		if p == root || filepath.Dir(p) == p {
			return false
		}
	}
}

// Compound reads need the same path and side-effect checks as individual reads.
func readOnlyCommand(call grant.Call) bool {
	if outside, _ := call.Input["dangerouslyDisableSandbox"].(bool); outside {
		return false
	}
	command, _ := call.Input["command"].(string)
	if strings.ContainsRune(command, 0) {
		return false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}
	return !slices.ContainsFunc(file.Stmts, func(stmt *syntax.Stmt) bool {
		return !readOnlyStatement(call, stmt)
	})
}

func readOnlyStatement(call grant.Call, stmt *syntax.Stmt) bool {
	if len(stmt.Redirs) != 0 || stmt.Background || stmt.Coprocess || stmt.Negated {
		return false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return readOnlyStatement(call, cmd.X) && readOnlyStatement(call, cmd.Y)
		}
	case *syntax.CallExpr:
		return len(cmd.Assigns) == 0 && readOnlyArgs(call, literalArgs(cmd))
	}
	return false
}

func readOnlyArgs(call grant.Call, words []string) bool {
	if call.Cwd == "" || !filepath.IsAbs(call.Cwd) {
		return false
	}
	return readsOnly(words, false, func(path string) bool {
		// A credential file in the tree is still the danger list's.
		return !secretPath(call, path) && within(call.Cwd, path)
	})
}

// readsOnly reports whether words run a read-only command whose every path
// argument readable accepts. contained says the command runs inside the
// sandbox, which alone lets go list fetch modules.
func readsOnly(words []string, contained bool, readable func(path string) bool) bool {
	if len(words) == 0 {
		return false
	}
	subs, ok := readOnlyCommands[words[0]]
	if !ok {
		return false
	}
	args, sub := words[1:], ""
	if subs != nil {
		if len(args) == 0 || !slices.Contains(subs, args[0]) {
			return false
		}
		sub, args = args[0], args[1:]
		// An unadorned branch query lists branches. Other forms can
		// change branches, upstreams, or their reflogs.
		if sub == "branch" && len(args) != 0 && !slices.Contains([]string{"--list", "-l", "-a", "--all", "-r", "--remotes", "--show-current"}, strings.Join(args, " ")) {
			return false
		}
		// git and go can be pointed elsewhere, or made to run a program, by
		// their options.
		for _, a := range args {
			if gitWritesOrRuns(a) || strings.HasPrefix(a, "-c") ||
				strings.HasPrefix(a, "--git-dir") || strings.HasPrefix(a, "--work-tree") || a == "-C" {
				return false
			}
		}
		if words[0] == "git" && historyShowsSecret(sub, args) {
			return false
		}
	}
	if !optionsOnlyRead(words[0], sub, args, contained) {
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			_, value, ok := strings.Cut(a, "=")
			if !ok {
				continue
			}
			a = value
		}
		if !readable(a) {
			return false
		}
	}
	return true
}

// optionsOnlyRead reports whether a read-only command's arguments keep it
// one: none writes a file, runs a program, sets the clock, prints the
// environment, or reads paths its arguments do not name. Only the named paths
// are checked, so a recursive read that follows the symlinks it meets, or a
// list of files read from another file, could reach a credential store
// through a link in the tree.
func optionsOnlyRead(name, sub string, args []string, contained bool) bool {
	shortBundle := func(a, letters string) bool {
		return strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], letters)
	}
	refuses := func(long, short []string) bool {
		return !slices.ContainsFunc(args, func(a string) bool { return riskyOption(a, long, short) })
	}
	switch name {
	case "grep":
		// GNU grep -R and BSD grep -S follow every symlink; -r follows none.
		return refuses([]string{"--dereference-recursive"}, []string{"R", "S"})
	case "rg":
		return !slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "--pre") || strings.HasPrefix(a, "--hostname-bin") || riskyOption(a, []string{"--follow"}, []string{"L"})
		})
	case "tree":
		return !slices.ContainsFunc(args, func(a string) bool { return shortBundle(a, "ol") })
	case "ls":
		return refuses([]string{"--dereference"}, []string{"L"})
	case "du":
		return refuses([]string{"--dereference", "--files0-from"}, []string{"L"})
	case "wc":
		return refuses([]string{"--files0-from"}, nil)
	case "diff":
		// diff follows symlinks unless told not to, and -N prints a file
		// missing from one side whole.
		return refuses([]string{"--recursive"}, []string{"r"})
	case "find":
		return !slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fls", "-follow", "-files0-from"}, a) ||
				strings.HasPrefix(a, "-fprint") || shortBundle(a, "L")
		})
	case "git":
		// git grep -O opens the matches in a pager it names.
		return sub != "grep" || !slices.ContainsFunc(args, func(a string) bool { return shortBundle(a, "O") })
	case "go":
		return goOnlyReads(sub, args, contained)
	case "jq":
		// env and $ENV print the environment, credentials included.
		return !slices.ContainsFunc(args, func(a string) bool { return strings.Contains(strings.ToLower(a), "env") })
	case "sort":
		return refuses([]string{"--output", "--compress-program", "--temporary-directory", "--files0-from"}, []string{"o", "T"})
	case "uniq":
		// A second file is where uniq writes.
		files := 0
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--":
				files += len(args) - i - 1
				i = len(args)
			case slices.Contains([]string{"-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars"}, a):
				i++
			case strings.HasPrefix(a, "-") && a != "-":
			default:
				files++
			}
		}
		return files <= 1
	case "date":
		// Any operand but a +format sets the clock.
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case riskyOption(a, []string{"--set"}, []string{"s"}):
				return false
			case slices.Contains([]string{"-d", "--date", "-r", "--reference", "-f", "--file", "-v", "-z"}, a):
				i++
			case strings.HasPrefix(a, "+"), strings.HasPrefix(a, "-") && a != "-" && a != "--":
			default:
				return false
			}
		}
	}
	return true
}

// goOnlyReads reports whether a go version, go env or go list keeps to
// reading. go env -w and -u write the go environment file; go list builds
// with -export or -compiled, runs a program with -toolexec, rewrites go.mod
// with -mod=mod, and can fetch modules, so it reads only inside the sandbox.
func goOnlyReads(sub string, args []string, contained bool) bool {
	if sub == "list" && !contained {
		return false
	}
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		flag, value, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		switch {
		case flag == "C":
			return false
		case sub == "env" && (flag == "w" || flag == "u"):
			return false
		case sub == "list" && slices.Contains([]string{"toolexec", "exec", "export", "compiled", "overlay"}, flag):
			return false
		case sub == "list" && flag == "mod" && (value == "mod" || value == "" && i+1 < len(args) && args[i+1] == "mod"):
			return false
		}
	}
	return true
}

// secretRoots are the credential stores under the home directory that a read
// outside the working directory must not reach, on its own or inside a
// directory tree it searches.
var secretRoots = []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".npmrc", ".config/gcloud", ".azure",
	".config/gh", ".claude.json", ".claude", ".netrc", ".git-credentials", ".pgpass", ".pypirc",
	".bash_secrets", ".zsh_secrets"}

// holdsSecrets reports whether reading path, or searching the tree under it,
// could reach a credential: a secret file itself, a directory that holds a
// credential store, or the board's configuration directory, before and after
// symlinks are resolved. A path it cannot place holds secrets.
func holdsSecrets(call grant.Call, path, configDir string) bool {
	home := call.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	abs := expandPath(call, path)
	if abs == "" || home == "" || !filepath.IsAbs(home) {
		return true
	}
	var roots []string
	for _, h := range withResolved(filepath.Clean(home)) {
		for _, rel := range secretRoots {
			roots = append(roots, filepath.Join(h, rel))
		}
	}
	if configDir != "" {
		roots = append(roots, withResolved(filepath.Clean(configDir))...)
	}
	sep := string(filepath.Separator)
	for _, p := range withResolved(abs) {
		if secretPath(call, p) {
			return true
		}
		for _, root := range roots {
			if p == root || p == sep || strings.HasPrefix(root, p+sep) || strings.HasPrefix(p, root+sep) {
				return true
			}
		}
	}
	return false
}

// withResolved is path, and the path its symlinks lead to when that differs.
func withResolved(path string) []string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		return []string{path, resolved}
	}
	return []string{path}
}

func gitWritesOrRuns(arg string) bool {
	option, _, _ := strings.Cut(arg, "=")
	if !strings.HasPrefix(option, "--") || option == "--" {
		return false
	}
	return slices.ContainsFunc([]string{"--output", "--ext-diff", "--textconv", "--open-files-in-pager"}, func(flag string) bool {
		return strings.HasPrefix(flag, option)
	})
}

// historyShowsSecret reports a git read that prints what a secret-named file
// held in some commit: git show, blame or grep naming one, a diff of one, or
// a log of one with its patches. The working directory's copy may be gone or
// rewritten, and a secret that was ever committed is still a secret, so the
// classifier sees these rather than the fast path.
func historyShowsSecret(sub string, args []string) bool {
	switch sub {
	case "show", "diff", "blame", "grep":
	case "log":
		patches := slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains([]string{"--patch", "--patch-with-stat", "--patch-with-raw", "--color-words", "--full-diff"}, a) ||
				strings.HasPrefix(a, "--word-diff") || strings.HasPrefix(a, "-L") ||
				strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "pu")
		})
		if !patches {
			return false
		}
	default:
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		// REV:path names a file as that commit had it.
		if _, path, ok := strings.Cut(a, ":"); ok {
			a = path
		}
		if secretNamed(a) {
			return true
		}
	}
	return false
}

// secretNamed reports a path whose name says it holds a credential: a
// dotenv file, a key or certificate store, or a name with secret,
// credential or password in it.
func secretNamed(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if dotenv(base) || strings.HasSuffix(base, ".env") {
		return true
	}
	if slices.ContainsFunc([]string{"secret", "credential", "password", "passwd", "id_rsa", "id_ed25519", "id_ecdsa", ".netrc", ".npmrc", ".pypirc"},
		func(word string) bool { return strings.Contains(base, word) }) {
		return true
	}
	return slices.Contains([]string{"token.json", "tokens.json", ".token"}, base) ||
		slices.ContainsFunc([]string{".pem", ".key", ".p12", ".pfx", ".keystore", ".jks"}, func(ext string) bool { return strings.HasSuffix(base, ext) })
}
