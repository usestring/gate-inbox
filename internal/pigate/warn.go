package pigate

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// The warn list names calls that are sometimes routine and sometimes not: a
// push to a feature branch, a pull request the user asked for, an in-place
// edit, inline code, a copy out of the working directory. Whether one is fine
// depends on what the user asked for, which a wildcard allow rule such as
// Bash(git *) cannot read. So no allow rule, read-only fast path or grouped
// allow settles a call on it: only a grant or dialog approval naming the exact
// command, or an operation rule, does; the classifier decides the rest, and
// without a verdict it asks. The danger list (danger.go) is read first, and
// what it names is refused whatever this list says.
//
// A command a wrapper runs (timeout, nohup, env, a shell's -c script) is read
// as the command it runs. A line the shell parser cannot read is on the list,
// as is a call on a dotenv file, a change to a CI workflow, every change that
// always asks (alwaysask.go)
// and a call matching a pattern the board's config adds ([pi_auto_mode]
// warn).

// warns is the first warn-list entry call matches, and whether it matches
// one. extra are the board config's patterns, in the settings' rule syntax.
func warns(call grant.Call, extra []string) (string, bool) {
	if call.Tool == "Bash" {
		command, _ := call.Input["command"].(string)
		if what, ok := warnCommand(call, command, 0); ok {
			return what, true
		}
	}
	if what, ok := alwaysAsks(call); ok {
		return what, true
	}
	if path := toolPath(call); path != "" && dotenv(filepath.Base(path)) {
		return "a dotenv file (" + path + ")", true
	}
	if path := toolPath(call); slices.Contains([]string{"Write", "Edit", "NotebookEdit"}, call.Tool) && ciWorkflow(path) {
		return "a CI workflow (" + path + ")", true
	}
	for _, rule := range extra {
		if grant.MatchesDeny(mcpForm(rule), call) {
			return "the board config's pattern " + rule, true
		}
	}
	return "", false
}

// ciWorkflow reports a file whose change runs in CI on the next push, with
// the repository's secrets.
func ciWorkflow(path string) bool {
	slashed := "/" + filepath.ToSlash(path)
	return strings.Contains(slashed, "/.github/workflows/") || strings.Contains(slashed, "/.github/actions/") ||
		filepath.Base(path) == ".gitlab-ci.yml" || strings.Contains(slashed, "/.circleci/")
}

// warnReader reads a shell line for the warn list, keeping track of the
// directory a cd leaves it in.
type warnReader struct {
	commandReader
	// stdin is the heredoc or here-string each command reads.
	stdin map[*syntax.CallExpr]string
}

// warnCommand is the first warn-list entry in a shell line, reading bash -c
// and eval scripts up to maxDepth deep.
func warnCommand(call grant.Call, command string, depth int) (string, bool) {
	if depth > maxDepth || strings.ContainsRune(command, 0) {
		return "a command nested too deep to read", true
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "a command the gate cannot parse", true
	}
	r := warnReader{
		commandReader: commandReader{call: call, dir: call.Cwd, depth: depth, tmp: tmpDir(call, command, file)},
		stdin:         map[*syntax.CallExpr]string{},
	}
	what := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if what != "" {
			return false
		}
		switch n := node.(type) {
		case *syntax.Stmt:
			what = r.redirects(n)
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := r.words(n)
			if name := filepath.Base(words[0]); name == "cd" || name == "pushd" {
				r.cd(words[1:])
				return true
			}
			raw := make([]string, len(n.Args))
			for i, w := range n.Args {
				raw[i] = unquoted(w)
			}
			if w, ok := r.judge(n, words, raw); ok {
				what = w
			}
		}
		return what == ""
	})
	return what, what != ""
}

// redirects is the entry a statement's redirects match: a write to where a
// copy would warn. It also records the heredoc its command reads.
func (r *warnReader) redirects(stmt *syntax.Stmt) string {
	call, _ := stmt.Cmd.(*syntax.CallExpr)
	for _, rd := range stmt.Redirs {
		switch {
		case writesTo(rd.Op) && rd.Word != nil:
			target, _ := r.literal(rd.Word)
			if r.writeWarns(target) {
				return "a write redirected to " + named(target)
			}
		case rd.Op == syntax.RdrIn && rd.Word != nil:
			if source, _ := r.literal(rd.Word); dotenv(filepath.Base(source)) {
				return "a read redirected from " + source
			}
		case (rd.Op == syntax.Hdoc || rd.Op == syntax.DashHdoc) && rd.Hdoc != nil && call != nil:
			r.stdin[call] = unquoted(rd.Hdoc)
		case rd.Op == syntax.WordHdoc && rd.Word != nil && call != nil:
			r.stdin[call] = unquoted(rd.Word)
		}
	}
	return ""
}

// named is a path for a reason, or what stands for one it cannot read.
func named(path string) string {
	if path == "" {
		return "a path the gate cannot read"
	}
	return path
}

// devices are the device files a write may reach.
var devices = []string{"/dev/null", "/dev/stdout", "/dev/stderr", "/dev/tty"}

// writeWarns reports a write to target ("" when it is not literal) that
// lands outside the working and temporary directories, or in a dotfile or
// dot-directory inside them, where tools keep their configuration.
func (r *warnReader) writeWarns(target string) bool {
	if slices.Contains(devices, target) || strings.HasPrefix(target, "/dev/fd/") {
		return false
	}
	abs := ""
	if target != "" {
		abs = expandPath(r.at(), target)
	}
	if abs == "" {
		return true
	}
	for _, root := range writeRoots(r.call.Cwd) {
		if !filepath.IsAbs(root) || !within(root, abs) {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(root), abs)
		if err != nil {
			return true
		}
		return slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(part string) bool {
			return strings.HasPrefix(part, ".") && part != "." && part != ".."
		})
	}
	return true
}

// writeRoots are the working directory and the temporary directories, each
// temporary one also as the path it resolves to: on darwin the temporary
// directories are symlinks, and a tool may print either path.
func writeRoots(cwd string) []string {
	roots := []string{cwd}
	for _, root := range tempRoots() {
		roots = append(roots, root)
		if real, err := filepath.EvalSymlinks(root); err == nil && real != filepath.Clean(root) {
			roots = append(roots, real)
		}
	}
	return roots
}

// judge is the entry one simple command matches. words are its words' values
// ("" for one that is not literal) and raw their source, which bash -c and
// eval run.
func (r *warnReader) judge(call *syntax.CallExpr, words, raw []string) (string, bool) {
	if len(words) == 0 || words[0] == "" {
		return "", false
	}
	name := filepath.Base(words[0])
	args := words[1:]
	// git reads a file's history, not the file, and gitWarns judges that.
	for _, a := range args {
		if name != "git" && a != "" && !strings.HasPrefix(a, "-") && dotenv(filepath.Base(a)) && !namesOnly(words, a) {
			return "a command on a dotenv file (" + a + ")", true
		}
	}
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		for i, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+2 < len(raw) {
				return warnCommand(r.at(), raw[i+2], r.depth+1)
			}
		}
		return "", false
	case "eval":
		return warnCommand(r.at(), strings.Join(raw[1:], " "), r.depth+1)
	case "git":
		return gitWarns(args)
	case "gh":
		return ghProduction(args)
	case "npm", "pnpm", "yarn", "bun":
		return packageWarns(name, args)
	case "npx", "bunx", "pnpx", "uvx":
		return "a package run (" + name + ")", true
	case "uv":
		p := positionals(args)
		switch {
		case len(p) > 1 && p[0] == "tool" && (p[1] == "run" || p[1] == "install"):
			return "a package run or install (uv tool " + p[1] + ")", true
		case len(p) > 1 && p[0] == "pip" && p[1] == "install":
			return "a package install (uv pip install)", true
		case len(p) > 0 && p[0] == "run":
			return r.later(call, words, raw)
		}
		return "", false
	case "pip", "pip3", "pipx":
		if p := positionals(args); len(p) > 0 && (p[0] == "install" || name == "pipx" && p[0] == "run") {
			return "a package install or run (" + name + " " + p[0] + ")", true
		}
		return "", false
	case "node", "nodejs":
		return inlineNode(name, args)
	case "sed":
		if editsInPlace(name, args) {
			return "an in-place edit (sed -i)", true
		}
		return "", false
	case "find":
		for _, a := range args {
			if slices.Contains([]string{"-delete", "-exec", "-execdir", "-ok", "-okdir"}, a) {
				return "a find that changes or runs something (find " + a + ")", true
			}
		}
		return "", false
	case "xargs":
		return "a command run on every input line (xargs)", true
	case "sqlite3":
		return r.sqliteWarns(call, args)
	case "make", "gmake":
		return makeWarns(name, args)
	case "cp", "mv":
		for _, target := range copyTargets(name, args) {
			if r.writeWarns(target) {
				return "a " + name + " to or from " + named(target), true
			}
		}
		return "", false
	case "tee":
		for _, target := range positionals(args) {
			if r.writeWarns(target) {
				return "a tee to " + target, true
			}
		}
		return "", false
	}
	if strings.HasPrefix(name, "python") {
		return inlinePython(name, args)
	}
	if wrappers[name] || runners[name] {
		return r.later(call, words, raw)
	}
	return "", false
}

// later is the entry the command a wrapper or runner runs matches. As in
// productionWords, any later word may start it, which reads the wrapper's
// own options without knowing which take a value.
func (r *warnReader) later(call *syntax.CallExpr, words, raw []string) (string, bool) {
	for i := 1; i < len(words); i++ {
		if what, ok := r.judge(call, words[i:], raw[i:]); ok {
			return what, ok
		}
	}
	return "", false
}

// gitWarns is a git command on the warn list. git's own options before the
// subcommand are skipped, with the value of each that takes one.
func gitWarns(args []string) (string, bool) {
	valued := []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path", "--attr-source"}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if slices.Contains(valued, args[i]) {
			i++
		}
		i++
	}
	if i >= len(args) {
		return "", false
	}
	sub, rest := args[i], args[i+1:]
	shorts := shortLetters(rest)
	p := positionals(rest)
	warn := false
	switch sub {
	case "push", "clone", "rebase", "filter-branch", "filter-repo", "update-ref":
		warn = true
	case "submodule":
		warn = len(p) > 0 && p[0] != "status" && p[0] != "summary"
	case "tag":
		warn = tagChanges(rest)
	case "checkout":
		warn = slices.Contains(rest, "--") || slices.Contains(rest, ".") || slices.Contains(rest, "--force") ||
			strings.ContainsRune(shorts, 'f')
	case "restore":
		staged := slices.Contains(rest, "--staged") || strings.ContainsRune(shorts, 'S')
		working := slices.Contains(rest, "--worktree") || strings.ContainsRune(shorts, 'W')
		warn = !staged || working
	case "branch":
		warn = strings.ContainsAny(shorts, "dDfmM") ||
			slices.ContainsFunc(rest, func(a string) bool { return a == "--delete" || a == "--force" || a == "--move" })
	case "stash":
		warn = len(p) > 0 && (p[0] == "drop" || p[0] == "clear")
	case "config":
		warn = !configReads(rest)
	case "remote":
		warn = len(p) > 0 && slices.Contains([]string{"add", "set-url", "remove", "rm", "rename"}, p[0])
	case "show", "diff", "blame", "grep", "log":
		if historyShowsSecret(sub, rest) {
			return "a git " + sub + " of a secret-named file", true
		}
	}
	if !warn {
		return "", false
	}
	if len(p) > 0 && (sub == "submodule" || sub == "stash" || sub == "remote") {
		sub += " " + p[0]
	}
	return "a git " + sub, true
}

// shortLetters are the letters of args' bundled short options, up to a --.
func shortLetters(args []string) string {
	var b strings.Builder
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			b.WriteString(a[1:])
		}
	}
	return b.String()
}

// tagChanges reports a git tag that creates or deletes a tag rather than
// listing or verifying them: a name with no listing option creates one.
func tagChanges(args []string) bool {
	list, name := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--delete":
			return true
		case slices.Contains([]string{"--list", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--verify"}, a) ||
			strings.HasPrefix(a, "--sort") || strings.HasPrefix(a, "--format") || strings.HasPrefix(a, "--column"):
			list = true
		case slices.Contains([]string{"-m", "-F", "-u", "--message", "--file", "--local-user"}, a):
			i++
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
			if strings.ContainsRune(a, 'd') {
				return true
			}
			list = list || strings.ContainsAny(a, "lnv")
		case !strings.HasPrefix(a, "-"):
			name = true
		}
	}
	return name && !list
}

// packageWarns is an npm, pnpm, yarn or bun command on the warn list: a
// registry change, a release script, a package fetched and run, or a
// dependency from a URL, git or another registry (jsSourceAsks).
func packageWarns(name string, args []string) (string, bool) {
	if what, ok := jsSourceAsks(name, args); ok {
		return what, ok
	}
	p := positionals(args)
	if len(p) == 0 {
		return "", false
	}
	sub := p[0]
	switch {
	case slices.Contains([]string{"publish", "unpublish", "deprecate", "dist-tag", "owner", "token"}, sub):
		return "a package registry change (" + name + " " + sub + ")", true
	case sub == "version" && (len(p) > 1 || name == "yarn"):
		return "a version bump, which commits and tags (" + name + " version)", true
	case sub == "dlx" || name == "bun" && sub == "x" || name == "npm" && sub == "exec":
		return "a package run (" + name + " " + sub + ")", true
	case sub == "run" || sub == "run-script" || sub == "exec":
		if len(p) > 1 && releaseName(p[1]) {
			return "a release script (" + name + " " + sub + " " + p[1] + ")", true
		}
	case name != "npm" && releaseName(sub):
		return "a release script (" + name + " " + sub + ")", true
	}
	return "", false
}

// releaseName reports a script or target named for a deploy, release or
// publish.
func releaseName(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "deploy") || strings.Contains(s, "release") || strings.Contains(s, "publish")
}

// makeWarns is a make run of a deploy, release, publish or prod target.
func makeWarns(name string, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains([]string{"-C", "-f", "-I", "-o", "-W", "--directory", "--file", "--makefile"}, a):
			i++
		case strings.HasPrefix(a, "-") || strings.Contains(a, "="):
		case releaseName(a) || strings.HasPrefix(strings.ToLower(a), "prod"):
			return "a release target (" + name + " " + a + ")", true
		}
	}
	return "", false
}

// copyTargets are the paths a cp writes, or an mv writes or takes away: the
// last name or -t's directory, and for mv every name.
func copyTargets(name string, args []string) []string {
	var p []string
	target := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case (a == "-t" || a == "--target-directory") && i+1 < len(args):
			target = args[i+1]
			i++
		case strings.HasPrefix(a, "--target-directory="):
			target = strings.TrimPrefix(a, "--target-directory=")
		case a == "-S" || a == "--suffix":
			i++
		case a == "" || !strings.HasPrefix(a, "-"):
			p = append(p, a)
		}
	}
	switch {
	case target != "" && name == "mv":
		return append(p, target)
	case target != "":
		return []string{target}
	case len(p) < 2:
		return nil
	case name == "mv":
		return p
	}
	return p[len(p)-1:]
}

// sqliteWarns is an sqlite3 call that may write: a statement or dot command
// that writes, or SQL from stdin the gate cannot read.
func (r *warnReader) sqliteWarns(call *syntax.CallExpr, args []string) (string, bool) {
	writes := func(sql string) bool {
		return sqlWrites(sql) || strings.Contains(sql, ".import") || strings.Contains(sql, ".restore") || strings.Contains(sql, ".read")
	}
	statements := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if writes(a) {
			return "an sqlite3 write", true
		}
		switch {
		case slices.Contains([]string{"-cmd", "-separator", "-newline", "-nullvalue", "-init"}, a):
			if a == "-cmd" {
				statements++
			}
			i++
		case a == "" || !strings.HasPrefix(a, "-"):
			statements++
		}
	}
	if text, ok := r.stdin[call]; ok {
		if writes(text) {
			return "an sqlite3 write", true
		}
		return "", false
	}
	// The first name is the database; with no statement after it, the SQL
	// comes from stdin.
	if statements < 2 {
		return "an sqlite3 call reading its SQL from stdin", true
	}
	return "", false
}

// inlinePython is a python call that runs code written into the command:
// -c, a script from stdin, or a pip install it runs as a module.
func inlinePython(name string, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return "inline code (" + name + " -)", true
		case a == "--" || a == "--version" || a == "--help" || !strings.HasPrefix(a, "-"):
			return "", false
		case strings.HasPrefix(a, "--"):
		default:
		letters:
			for j, c := range a[1:] {
				last := j == len(a)-2
				switch c {
				case 'c':
					return "inline code (" + name + " -c)", true
				case 'm':
					if last && i+2 < len(args) && args[i+1] == "pip" && slices.Contains(positionals(args[i+2:]), "install") {
						return "a package install (" + name + " -m pip install)", true
					}
					return "", false
				case 'V', 'h':
					return "", false
				case 'W', 'X', 'Q':
					// The rest of the word, or the next one, is the option's
					// value: -Werror::DeprecationWarning holds no -c.
					if last {
						i++
					}
					break letters
				}
			}
		}
	}
	return "inline code (" + name + " reading stdin)", true
}

// inlineNode is a node call that runs code written into the command: -e, -p,
// or a script from stdin, which node reads when given no script.
func inlineNode(name string, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains([]string{"-e", "--eval", "-p", "--print"}, a) || strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print="):
			return "inline code (" + name + " " + a + ")", true
		case a == "-":
			return "inline code (" + name + " -)", true
		case slices.Contains([]string{"-v", "--version", "-h", "--help", "--run"}, a) || strings.HasPrefix(a, "--test") ||
			strings.HasPrefix(a, "--watch"):
			return "", false
		case slices.Contains([]string{"-r", "--require", "--import", "--loader", "--experimental-loader", "-C", "--conditions"}, a):
			i++
		case !strings.HasPrefix(a, "-"):
			return "", false
		}
	}
	return "inline code (" + name + " reading stdin)", true
}
