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
	"git": {"status", "log", "diff", "show", "branch", "rev-parse", "ls-files", "blame", "rev-list", "show-ref", "ls-tree", "merge-base", "describe", "grep", "ls-remote"},
	"go":  {"version", "env", "list"},
	// scontrol show reads scheduler state; its writing subcommands
	// (update, reconfigure, suspend, ...) are not on the fast path.
	"scontrol": {"show"},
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
	case *syntax.TimeClause:
		return cmd.Stmt != nil && readOnlyStatement(call, cmd.Stmt)
	case *syntax.CallExpr:
		return len(cmd.Assigns) == 0 && readOnlyArgs(call, literalArgs(cmd))
	}
	return false
}

// scancelNumeric reports whether call only cancels one named job: every
// command on the line is a cd, an squeue listing, or a scancel naming a
// single numeric job id and nothing else, and at least one scancel is
// present. It is not a read -- cancelling writes scheduler state -- so it
// is settled beside the fast path, not by it, and earns no read-only
// operation rule. A signal, a second id, a job name or array, or any
// other command on the line leaves the call to the classifier.
func scancelNumeric(call grant.Call) bool {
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
	ok, cancels := true, false
	for _, stmt := range file.Stmts {
		var stmtOK, stmtCancels bool
		stmtOK, stmtCancels = scancelStatement(stmt)
		ok = ok && stmtOK
		cancels = cancels || stmtCancels
	}
	return ok && cancels
}

func scancelStatement(stmt *syntax.Stmt) (bool, bool) {
	if len(stmt.Redirs) != 0 || stmt.Background || stmt.Coprocess || stmt.Negated {
		return false, false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			xOK, xCancels := scancelStatement(cmd.X)
			yOK, yCancels := scancelStatement(cmd.Y)
			return xOK && yOK, xCancels || yCancels
		}
	case *syntax.TimeClause:
		if cmd.Stmt != nil {
			return scancelStatement(cmd.Stmt)
		}
	case *syntax.CallExpr:
		if len(cmd.Assigns) == 0 {
			return scancelWords(literalArgs(cmd))
		}
	}
	return false, false
}

func scancelWords(words []string) (bool, bool) {
	inner, ok := unwrapReadWrapper(words)
	if !ok || len(inner) == 0 {
		return false, false
	}
	switch programName(inner[0]) {
	case "cd", "squeue":
		return true, false
	case "scancel":
		one := len(inner) == 2 && numericJobID(inner[1])
		return one, one
	}
	return false, false
}

// numericJobID reports a plain Slurm job id: digits only.
func numericJobID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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
	var ok bool
	if words, ok = unwrapReadWrapper(words); !ok || len(words) == 0 {
		return false
	}
	// sed is read by its own parser: its scripts are not paths, and only a
	// printing script under -n, with no in-place edit and no command that
	// writes a file or runs one, proves a read. Its files are the words
	// after its scripts.
	if words[0] == "sed" {
		files, ok := sedPrintFiles(words[1:])
		if !ok {
			return false
		}
		for _, f := range files {
			if !readable(f) {
				return false
			}
		}
		return true
	}
	subs, ok := readOnlyCommands[words[0]]
	if !ok {
		return false
	}
	args, sub, dirPrefix := words[1:], "", ""
	if subs != nil {
		if words[0] == "git" {
			var gitOK bool
			dirPrefix, args, gitOK = gitReadPrefix(args)
			if !gitOK {
				return false
			}
		}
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
	// A git -C directory is read as a path too, and a relative argument
	// after it names a file under that directory, not the call's own.
	if dirPrefix != "" && !readable(dirPrefix) {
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
		if dirPrefix != "" && !filepath.IsAbs(a) {
			a = filepath.Join(dirPrefix, a)
		}
		if !readable(a) {
			return false
		}
	}
	return true
}

// unwrapReadWrapper removes the wrappers the fast path reads through --
// timeout with its duration, time, and nice with its adjustment -- each of
// which only runs the command after it. A wrapper in a form this parser
// does not read, whose options could name a file or another program, is
// refused: the call stays with the classifier.
func unwrapReadWrapper(words []string) ([]string, bool) {
	for len(words) > 0 {
		var rest []string
		var ok bool
		switch programName(words[0]) {
		case "timeout":
			rest, ok = afterTimeout(words)
		case "time":
			rest, ok = afterTime(words)
		case "nice":
			rest, ok = afterNice(words)
		default:
			return words, true
		}
		if !ok || len(rest) == 0 {
			return nil, false
		}
		words = rest
	}
	return nil, false
}

// afterTimeout is the command a timeout runs, after its options and its
// duration. Only the options that name a signal or a kill delay timed by a
// plain duration are read; anything else the real timeout would accept is
// left to the classifier.
func afterTimeout(words []string) ([]string, bool) {
	i := 1
	for i < len(words) {
		a := words[i]
		if a == "--" {
			i++
			break
		}
		if strings.HasPrefix(a, "--") {
			name, _, attached := strings.Cut(a, "=")
			switch name {
			case "--kill-after", "--signal":
				if !attached {
					i++
					if i >= len(words) {
						return nil, false
					}
				}
			case "--verbose", "--foreground", "--preserve-status":
				if attached {
					return nil, false
				}
			default:
				return nil, false
			}
			i++
			continue
		}
		if len(a) > 1 && a[0] == '-' {
			valued := false
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'v':
				case 'k', 's':
					if j+1 == len(a) {
						i++
						if i >= len(words) {
							return nil, false
						}
					}
					valued = true
				default:
					return nil, false
				}
				if valued {
					break
				}
			}
			i++
			continue
		}
		break
	}
	if i >= len(words) || !timeoutDuration(words[i]) {
		return nil, false
	}
	i++
	if i >= len(words) {
		return nil, false
	}
	return words[i:], true
}

// timeoutDuration reports a plain timeout duration: a number of seconds
// with an optional fraction and one of timeout's s, m, h or d suffixes.
func timeoutDuration(s string) bool {
	i, digits := 0, 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 's' || s[i] == 'm' || s[i] == 'h' || s[i] == 'd') {
		i++
	}
	return i == len(s)
}

// afterTime is the command an external time runs, after its -p. Its -o
// writes the timing to a file, and its format options are left unread.
func afterTime(words []string) ([]string, bool) {
	i := 1
loop:
	for i < len(words) {
		switch words[i] {
		case "-p", "--posix":
			i++
		case "--":
			i++
			break loop
		default:
			if strings.HasPrefix(words[i], "-") {
				return nil, false
			}
			break loop
		}
	}
	if i >= len(words) {
		return nil, false
	}
	return words[i:], true
}

// afterNice is the command a nice runs, after its adjustment.
func afterNice(words []string) ([]string, bool) {
	i := 1
loop:
	for i < len(words) {
		a := words[i]
		switch {
		case a == "--":
			i++
			break loop
		case a == "-n" || a == "--adjustment":
			if i+1 >= len(words) || !niceAdjustment(words[i+1]) {
				return nil, false
			}
			i += 2
		case strings.HasPrefix(a, "--adjustment="):
			if !niceAdjustment(strings.TrimPrefix(a, "--adjustment=")) {
				return nil, false
			}
			i++
		case strings.HasPrefix(a, "-"):
			rest := strings.TrimPrefix(a, "-n")
			if rest == a {
				rest = a[1:]
			}
			if rest == "" || !niceAdjustment(rest) {
				return nil, false
			}
			i++
		default:
			break loop
		}
	}
	if i >= len(words) {
		return nil, false
	}
	return words[i:], true
}

// niceAdjustment reports a plain priority adjustment.
func niceAdjustment(s string) bool {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "+"), "-")
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// gitReadPrefix reads the global options before a git subcommand that the
// fast path proves: --no-pager, one -C directory with no .. step, and -c
// settings from a short list that only change how a read is dressed up.
// It returns the -C directory ("" for none) and the words from the
// subcommand on. Any other leading option, a second -C, or a -c setting
// outside the list leaves the call to the classifier, as before.
func gitReadPrefix(args []string) (string, []string, bool) {
	dir := ""
	for i := 0; i < len(args); {
		a := args[i]
		switch {
		case a == "--no-pager" || a == "-P":
			i++
		case a == "-C":
			if dir != "" || i+1 >= len(args) || !gitDirOK(args[i+1]) {
				return "", nil, false
			}
			dir = args[i+1]
			i += 2
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			if dir != "" || !gitDirOK(a[2:]) {
				return "", nil, false
			}
			dir = a[2:]
			i++
		case a == "-c":
			if i+1 >= len(args) || !safeGitConfig(args[i+1]) {
				return "", nil, false
			}
			i += 2
		case strings.HasPrefix(a, "-c") && len(a) > 2:
			if !safeGitConfig(a[2:]) {
				return "", nil, false
			}
			i++
		case strings.HasPrefix(a, "-"):
			return "", nil, false
		default:
			return dir, args[i:], true
		}
	}
	return dir, nil, true
}

// gitDirOK reports a -C directory the fast path can place: a literal path
// with no .. step, which the kernel could resolve through a link to
// somewhere else than the words name.
func gitDirOK(dir string) bool {
	return dir != "" && !strings.HasPrefix(dir, "~") && !strings.HasPrefix(dir, "-") && !parentStep(dir)
}

// safeGitConfig reports a -c setting that cannot point git at code, a
// pager, a hook or another repository: a color setting, or core.quotepath,
// each with a boolean or color value. alias settings, which rename the
// subcommand the rest of the line names, are outside the list.
func safeGitConfig(setting string) bool {
	key, value, hasValue := strings.Cut(setting, "=")
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return false
	}
	if hasValue {
		v := strings.ToLower(value)
		if !slices.Contains([]string{"true", "false", "yes", "no", "on", "off", "auto", "always", "never"}, v) {
			return false
		}
	}
	switch {
	case key == "color.ui":
		return true
	case strings.HasPrefix(key, "color."):
		for _, r := range key[len("color."):] {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
				return false
			}
		}
		return len(key) > len("color.")
	case key == "core.quotepath":
		return !hasValue || slices.Contains([]string{"true", "false", "yes", "no", "on", "off"}, strings.ToLower(value))
	}
	return false
}

// sedPrintFiles is sed's input files when sed only prints: -n with an
// explicit p in every script, no -i or other in-place editing, and no
// script command that writes a file (w, r), runs one (e), appends text
// (a, i, c) or transforms a line the gate does not read (s, y, d and the
// rest). Scripts come from -e options or the first word; the words after
// them are files, and none means stdin. -f, which reads its script from a
// file, and every option not named here, leave the call to the classifier.
func sedPrintFiles(args []string) ([]string, bool) {
	quiet := false
	var scripts, files []string
	scripted := false
	options := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		if options && a == "--" {
			options = false
			continue
		}
		if options && len(a) > 1 && a[0] == '-' && a != "-" {
			if strings.HasPrefix(a, "--") {
				name, value, attached := strings.Cut(a, "=")
				switch name {
				case "--quiet", "--silent":
					if attached {
						return nil, false
					}
					quiet = true
				case "--regexp-extended":
					if attached {
						return nil, false
					}
				case "--expression":
					if !attached {
						if i+1 >= len(args) {
							return nil, false
						}
						i++
						value = args[i]
					}
					scripts = append(scripts, value)
					scripted = true
				default:
					return nil, false
				}
				continue
			}
			// A bundle of short options. -e takes the rest of its word
			// as its script, or the next word when it ends the bundle.
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'n':
					quiet = true
				case 'E', 'r':
				case 'e':
					script := a[j+1:]
					if script == "" {
						if i+1 >= len(args) {
							return nil, false
						}
						i++
						script = args[i]
					}
					scripts = append(scripts, script)
					scripted = true
					j = len(a)
				default:
					return nil, false
				}
			}
			continue
		}
		if !scripted {
			scripts = append(scripts, a)
			scripted = true
			continue
		}
		files = append(files, a)
	}
	if !quiet || len(scripts) == 0 {
		return nil, false
	}
	for _, script := range scripts {
		if !sedPrintScript(script) {
			return nil, false
		}
	}
	return files, true
}

// sedPrintScript reports a sed script whose every command is p, optionally
// under an address or its negation: a line number, $, a /regular
// expression/, a range of those, or a step. One command of any other kind
// refuses the script, however it is spelled.
func sedPrintScript(s string) bool {
	i, commands := 0, 0
	for {
		for i < len(s) && (s[i] == ';' || s[i] == '\n' || s[i] == '\r' || s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		var ok bool
		if i, _, ok = sedAddress(s, i); !ok {
			return false
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) && s[i] == ',' {
			i++
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i < len(s) && s[i] == '+' {
				i++
				start := i
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				if i == start {
					return false
				}
			} else {
				var present bool
				if i, present, ok = sedAddress(s, i); !ok || !present {
					return false
				}
			}
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
		}
		if i < len(s) && s[i] == '!' {
			i++
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
		}
		if i >= len(s) || s[i] != 'p' {
			return false
		}
		i++
		commands++
		if i < len(s) && !strings.ContainsRune(";\n\r \t", rune(s[i])) {
			return false
		}
	}
	return commands > 0
}

// sedAddress reads one sed address at i: a line number with an optional
// ~step, $, or a /regular expression/ with its I and M flags. It reports
// the index past it, whether one was there, and whether what was there
// was whole.
func sedAddress(s string, i int) (int, bool, bool) {
	if i >= len(s) {
		return i, false, true
	}
	switch {
	case s[i] >= '0' && s[i] <= '9':
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i < len(s) && s[i] == '~' {
			i++
			start := i
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if i == start {
				return i, true, false
			}
		}
		return i, true, true
	case s[i] == '$':
		return i + 1, true, true
	case s[i] == '/':
		i++
		for i < len(s) {
			if s[i] == '\\' {
				i += 2
				continue
			}
			if s[i] == '/' {
				i++
				for i < len(s) && strings.ContainsRune("IMim", rune(s[i])) {
					i++
				}
				return i, true, true
			}
			i++
		}
		return i, true, false
	}
	return i, false, true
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
		// git grep -O opens the matches in a pager it names. ls-remote's
		// --upload-pack names a program for the remote end to run, and a
		// :: URL names a transport helper that runs one locally: both
		// stay with the classifier.
		if sub == "ls-remote" && slices.ContainsFunc(args, func(a string) bool {
			return a == "-u" || strings.HasPrefix(a, "--upload-pack") || strings.Contains(a, "::")
		}) {
			return false
		}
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
