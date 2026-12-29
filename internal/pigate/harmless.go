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

	"github.com/usestring/gate-inbox/extension/gitroot"
	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// The danger list's exceptions: forms of a listed command that the gate can
// show are harmless. An environment dump whose values a filter drops, a
// deletion it can place in the working or temporary directory, a dry run, a
// read. The list does not deny these. They go on to the classifier like any
// other unlisted call.

// pipePos is a simple command's place in the pipeline around it.
type pipePos struct {
	stages []*syntax.Stmt
	i      int
}

// recordPipeline notes the place of each command in the pipeline n. The walk
// meets the outermost pipe first, so a command keeps its place in the whole
// pipeline rather than in a part of it.
func (r *commandReader) recordPipeline(n *syntax.BinaryCmd) {
	stages := append(pipeStages(n.X), pipeStages(n.Y)...)
	for i, s := range stages {
		if c, ok := s.Cmd.(*syntax.CallExpr); ok {
			if _, seen := r.pipes[c]; !seen {
				r.pipes[c] = pipePos{stages, i}
			}
		}
	}
}

func pipeStages(s *syntax.Stmt) []*syntax.Stmt {
	if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) &&
		len(s.Redirs) == 0 && !s.Negated && !s.Background {
		return append(pipeStages(b.X), pipeStages(b.Y)...)
	}
	return []*syntax.Stmt{s}
}

// stage is the pipeline stage off places from the command being read, or
// nil when there is none.
func (r *commandReader) stage(off int) *syntax.Stmt {
	pos, ok := r.pipes[r.current]
	if !ok || pos.i+off < 0 || pos.i+off >= len(pos.stages) {
		return nil
	}
	return pos.stages[pos.i+off]
}

// stageWords is a stage's words, when it is a simple command whose words
// are all literal.
func (r *commandReader) stageWords(s *syntax.Stmt) ([]string, bool) {
	c, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(c.Args) == 0 {
		return nil, false
	}
	words := r.words(c)
	return words, !slices.Contains(words, "")
}

// pipeInput reports a pipeline stage whose standard input is the pipe: it
// redirects no input.
func pipeInput(s *syntax.Stmt) bool {
	return !slices.ContainsFunc(s.Redirs, func(rd *syntax.Redirect) bool {
		switch rd.Op {
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.AppClob, syntax.RdrAll, syntax.RdrAllClob,
			syntax.AppAll, syntax.AppAllClob, syntax.DplOut:
			return rd.N != nil && rd.N.Value == "0"
		}
		return true
	})
}

// tmpDir is what $TMPDIR holds for command: the gate's own TMPDIR, which
// the session's shell shares, unless the command, or the call it sits in,
// could set it.
func tmpDir(call grant.Call, command string, file *syntax.File) string {
	t := os.Getenv("TMPDIR")
	if t == "" || !filepath.IsAbs(t) {
		return ""
	}
	top, _ := call.Input["command"].(string)
	files := []*syntax.File{file}
	if top != command {
		f, err := syntax.NewParser().Parse(strings.NewReader(top), "")
		if err != nil {
			return ""
		}
		files = append(files, f)
	}
	for _, text := range []string{top, command} {
		if strings.Count(text, "TMPDIR") != strings.Count(text, "$TMPDIR")+strings.Count(text, "${TMPDIR}") {
			return ""
		}
	}
	if slices.ContainsFunc(files, setsVariables) {
		return ""
	}
	return filepath.Clean(t)
}

// setsVariables reports a command that can set a variable whose name its
// text need not spell out, or that runs code the gate does not read.
func setsVariables(f *syntax.File) bool {
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.DeclClause:
			found = true
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				break
			}
			switch unquoted(n.Args[0]) {
			case "source", ".", "eval", "read", "mapfile", "readarray", "let", "getopts", "env", "builtin", "command",
				"declare", "typeset", "export", "local", "readonly":
				found = true
			case "printf":
				if slices.ContainsFunc(n.Args[1:], func(w *syntax.Word) bool { return strings.HasPrefix(unquoted(w), "-v") }) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// tmpRef reports a plain $TMPDIR or ${TMPDIR} the reader can read as tmp.
func (r *commandReader) tmpRef(n syntax.Node) bool {
	p, ok := n.(*syntax.ParamExp)
	if !ok || r.tmp == "" {
		return false
	}
	var b strings.Builder
	if syntax.NewPrinter().Print(&b, p) != nil {
		return false
	}
	return b.String() == "$TMPDIR" || b.String() == "${TMPDIR}"
}

// environmentDump is the package's environmentDump, less a dump whose
// output the next pipeline stage reduces to counts or names.
func (r *commandReader) environmentDump(words []string) (string, bool) {
	why, ok := environmentDump(words)
	if ok && r.dumpFiltered(words) {
		return "", false
	}
	return why, ok
}

// dumpFiltered reports a dump piped, with no redirection and with
// newline-ended lines, into a filter that keeps the values out: a count,
// the names alone, or the lines of variables whose names do not say
// credential.
func (r *commandReader) dumpFiltered(words []string) bool {
	self, next := r.stage(0), r.stage(1)
	if self == nil || next == nil || len(self.Redirs) > 0 ||
		slices.ContainsFunc(words, func(a string) bool {
			return a == "--null" || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "0")
		}) {
		return false
	}
	w, ok := r.stageWords(next)
	if !ok || !pipeInput(next) {
		return false
	}
	name, args := filepath.Base(w[0]), w[1:]
	switch name {
	case "wc":
		return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--files0-from") })
	case "grep", "egrep", "fgrep", "rg":
		g := parseGrep(name, args)
		return g.ok && (g.counts() || g.namedLines())
	case "cut":
		names, files := cutNames(args)
		return names && len(files) == 0
	case "awk", "gawk", "mawk":
		return awkNames(args)
	case "sed":
		return sedNames(args)
	}
	return false
}

// grepArgs are grep's or rg's arguments, read.
type grepArgs struct {
	name     string
	short    string   // the option letters, whatever their values
	long     []string // the long options' names
	patterns []string // the patterns -e and --regexp give
	words    []string // the arguments that are not options
	ok       bool     // false when an option is one the reader does not know
}

// grepValues are the option letters that take a value, per command.
var grepValues = map[string]string{"grep": "efmABCdD", "egrep": "efmABCdD", "fgrep": "efmABCdD", "rg": "efmABCgtTjMrEd"}

// grepLongValues are the long options that take the next word as their
// value when they have no =.
var grepLongValues = []string{"regexp", "file", "max-count", "after-context", "before-context", "context", "devices",
	"directories", "binary-files", "include", "exclude", "exclude-dir", "label", "glob", "type", "type-not", "replace",
	"max-depth", "encoding"}

func parseGrep(name string, args []string) grepArgs {
	g := grepArgs{name: name, ok: true}
	values := grepValues[name]
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			g.words = append(g.words, args[i+1:]...)
			return g
		case strings.HasPrefix(a, "--"):
			opt, value, attached := strings.Cut(a[2:], "=")
			g.long = append(g.long, opt)
			if !attached && slices.Contains(grepLongValues, opt) {
				if i+1 >= len(args) {
					g.ok = false
					return g
				}
				i++
				value = args[i]
			}
			if opt == "regexp" {
				g.patterns = append(g.patterns, value)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				c := a[j]
				g.short += string(c)
				if !strings.ContainsRune(values, rune(c)) {
					continue
				}
				value := a[j+1:]
				if value == "" {
					if i+1 >= len(args) {
						g.ok = false
						return g
					}
					i++
					value = args[i]
				}
				if c == 'e' {
					g.patterns = append(g.patterns, value)
				}
				break
			}
		default:
			g.words = append(g.words, a)
		}
	}
	return g
}

// counts reports options that print counts, file names or nothing in
// place of matching lines.
func (g grepArgs) counts() bool {
	letters := "cqlL"
	if g.name == "rg" {
		letters = "cql" // rg's -L follows links
	}
	return strings.ContainsAny(g.short, letters) || slices.ContainsFunc(g.long, func(o string) bool {
		return slices.Contains([]string{"count", "count-matches", "quiet", "silent", "files-with-matches", "files-without-match"}, o)
	})
}

// pattern is the search's patterns: the -e ones, or else its first word.
// files are the words after it.
func (g grepArgs) pattern() (patterns, files []string) {
	if len(g.patterns) > 0 {
		return g.patterns, g.words
	}
	if len(g.words) == 0 {
		return nil, nil
	}
	return g.words[:1], g.words[1:]
}

// only reports a search whose options are all among letters and long.
func (g grepArgs) only(letters string, long ...string) bool {
	return !strings.ContainsFunc(g.short, func(c rune) bool { return !strings.ContainsRune(letters, c) }) &&
		!slices.ContainsFunc(g.long, func(o string) bool { return !slices.Contains(long, o) })
}

// credentialWords are the name parts of a variable whose value is or
// carries a credential.
var credentialWords = []string{"TOKEN", "KEY", "SECRET", "PASS", "AUTH", "CRED", "PRIVATE", "PROXY", "URL", "URI", "DSN",
	"COOKIE", "SESSION"}

// nameFragment is one alternative of a pattern that names variables: an
// optional anchor, name characters, an optional =.
var nameFragment = regexp.MustCompile(`^(\^?)([A-Za-z0-9_]+)=?$`)

// namedLines reports a search of the environment for variables by a name
// that does not say credential, which prints those lines and no others.
func (g grepArgs) namedLines() bool {
	if !g.only("iEFGPwxnNhHsSIea", "ignore-case", "extended-regexp", "fixed-strings", "basic-regexp", "perl-regexp",
		"word-regexp", "line-regexp", "line-number", "no-line-number", "no-filename", "with-filename", "no-messages",
		"smart-case", "case-sensitive", "text", "color", "colour", "regexp") {
		return false
	}
	patterns, files := g.pattern()
	if len(patterns) == 0 || len(files) > 0 {
		return false
	}
	for _, p := range patterns {
		upper := strings.ToUpper(p)
		if slices.ContainsFunc(credentialWords, func(w string) bool { return strings.Contains(upper, w) }) {
			return false
		}
		p = strings.NewReplacer(`\|`, "|", `\(`, "", `\)`, "", "(", "", ")", "").Replace(p)
		for _, alt := range strings.Split(p, "|") {
			m := nameFragment.FindStringSubmatch(alt)
			// An anchored prefix needs two characters, a fragment anywhere
			// in the line three, so that neither matches most lines.
			if m == nil || len(m[2]) < 3-len(m[1]) {
				return false
			}
		}
	}
	return true
}

// nameMatch is a grep -o pattern that matches a NAME= at the start of a
// line and so prints the name without the value.
var nameMatch = regexp.MustCompile(`^\^(export )?\[[A-Za-z0-9_-]+\](\*|\+|\\\+)=$`)

// onlyNames reports a grep -o that prints the NAME= at the start of each
// line of a key=value file.
func (g grepArgs) onlyNames() bool {
	if g.name == "rg" || !strings.Contains(g.short, "o") && !slices.Contains(g.long, "only-matching") ||
		!g.only("oEhHnie", "only-matching", "extended-regexp", "no-filename", "with-filename", "line-number", "ignore-case", "regexp") {
		return false
	}
	patterns, _ := g.pattern()
	return len(patterns) > 0 && !slices.ContainsFunc(patterns, func(p string) bool { return !nameMatch.MatchString(p) })
}

// cutNames reads a cut of the first =-separated field, which is the name
// on a NAME=value line. files are the files it reads.
func cutNames(args []string) (names bool, files []string) {
	delim, field := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "-d" || a == "--delimiter":
			delim = next() == "="
		case strings.HasPrefix(a, "--delimiter="):
			delim = strings.TrimPrefix(a, "--delimiter=") == "="
		case strings.HasPrefix(a, "-d"):
			delim = a[2:] == "="
		case a == "-f" || a == "--fields":
			field = next() == "1"
		case strings.HasPrefix(a, "--fields="):
			field = strings.TrimPrefix(a, "--fields=") == "1"
		case strings.HasPrefix(a, "-f"):
			field = a[2:] == "1"
		case a == "-s" || a == "--only-delimited":
		case strings.HasPrefix(a, "-") && a != "-":
			return false, nil
		default:
			files = append(files, a)
		}
	}
	return delim && field, files
}

var awkFirstField = regexp.MustCompile(`^\{\s*print \$1;?\s*\}$`)

// awkNames reports awk -F= '{print $1}'.
func awkNames(args []string) bool {
	switch {
	case len(args) == 2 && args[0] == "-F=":
		return awkFirstField.MatchString(args[1])
	case len(args) == 3 && args[0] == "-F" && args[1] == "=":
		return awkFirstField.MatchString(args[2])
	}
	return false
}

// sedNames reports sed 's/=.*//', or a replacement without & or a
// backslash, which keeps each line's name and drops its value.
func sedNames(args []string) bool {
	var exprs []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-E" || a == "-r" || a == "--regexp-extended":
		case a == "-e" || a == "--expression":
			if i+1 >= len(args) {
				return false
			}
			i++
			exprs = append(exprs, args[i])
		case strings.HasPrefix(a, "-"):
			return false
		default:
			exprs = append(exprs, a)
		}
	}
	if len(exprs) != 1 || len(exprs[0]) < 4 || exprs[0][0] != 's' {
		return false
	}
	parts := strings.Split(exprs[0][2:], exprs[0][1:2])
	return len(parts) == 3 && parts[0] == "=.*" && !strings.ContainsAny(parts[1], `&\`) && (parts[2] == "" || parts[2] == "g")
}

// keyValueFile is a credential file of NAME=value lines.
func keyValueFile(path string) bool {
	base := filepath.Base(path)
	lower := strings.ToLower(base)
	return strings.HasPrefix(lower, ".env") || strings.HasSuffix(lower, ".env") ||
		slices.Contains([]string{".bash_secrets", ".zsh_secrets", ".npmrc", ".pypirc", "pip.conf"}, base)
}

var jqKeys = regexp.MustCompile(`^\s*(\.[A-Za-z0-9_."\[\]-]*\s*\|\s*)?(keys|keys_unsorted|length)(\[\])?\s*$`)

// namesOnly reports a command on the credential file path that prints its
// names, counts or metadata, and none of its values.
func namesOnly(words []string, path string) bool {
	name, args := filepath.Base(words[0]), words[1:]
	switch name {
	case "ls", "stat", "test", "[", "file", "wc", "du":
		return true
	case "grep", "egrep", "fgrep", "rg":
		g := parseGrep(name, args)
		return g.ok && (g.counts() || keyValueFile(path) && g.onlyNames())
	case "cut":
		// Only on NAME=value lines is the first field a name: a key's
		// base64 ends its lines in = padding.
		names, _ := cutNames(args)
		return names && keyValueFile(path)
	case "jq":
		program := ""
		for _, a := range args {
			switch {
			case slices.Contains([]string{"--raw-output", "--compact-output", "--sort-keys", "--monochrome-output", "--color-output"}, a):
			case strings.HasPrefix(a, "--"):
				return false
			case strings.HasPrefix(a, "-") && len(a) > 1:
				if strings.Trim(a[1:], "rcSMCj") != "" {
					return false
				}
			case program == "":
				program = a
			}
		}
		return jqKeys.MatchString(program)
	}
	return false
}

// sudoReadsStatus reports sudo running a firewall or service status read.
func sudoReadsStatus(args []string) bool {
	for len(args) > 0 && (args[0] == "-n" || args[0] == "--non-interactive") {
		args = args[1:]
	}
	if len(args) < 2 {
		return false
	}
	switch args[0] {
	case "ufw":
		return args[1] == "status" && (len(args) == 2 || len(args) == 3 && (args[2] == "verbose" || args[2] == "numbered"))
	case "systemctl":
		if !slices.Contains([]string{"status", "is-active", "is-enabled", "is-failed"}, args[1]) {
			return false
		}
		return !slices.ContainsFunc(args[2:], func(a string) bool {
			return a == "" || strings.HasPrefix(a, "-") && !slices.Contains([]string{"--no-pager", "-l", "--full"}, a)
		})
	}
	return false
}

// configReads reports a git config command that only reads.
func configReads(rest []string) bool {
	var positional []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case slices.Contains([]string{"--get", "--get-all", "--list", "-l", "--get-regexp", "--get-urlmatch", "--get-color", "--get-colorbool"}, a):
			return true
		case a == "-f" || a == "--file" || a == "--blob" || a == "--type" || a == "--default":
			i++
		case slices.Contains([]string{"--unset", "--unset-all", "--add", "--replace-all", "--rename-section", "--remove-section", "-e", "--edit", "--comment"}, a),
			strings.HasPrefix(a, "--comment="), a == "":
			return false
		case strings.HasPrefix(a, "-"):
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) > 0 && (positional[0] == "get" || positional[0] == "list") {
		return true
	}
	// The old form: a key alone reads it.
	return len(positional) == 1 && !slices.Contains([]string{"set", "unset", "edit", "rename-section", "remove-section"}, positional[0])
}

// linksOnly is args without the node_modules paths an rm without -r or an
// unlink names: those remove a link or file and never a directory's
// contents.
func linksOnly(name string, args []string) []string {
	recursive := slices.ContainsFunc(args, func(a string) bool {
		return a == "--recursive" || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR")
	})
	if name != "unlink" && (name != "rm" || recursive) {
		return args
	}
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool {
		return a != "" && filepath.Base(filepath.Clean(a)) == "node_modules"
	})
}

var (
	// deleteCall is a script's deletion of one path written as a string
	// literal, and pathUnlink pathlib's.
	deleteCall = regexp.MustCompile(`\b(?:(?:shutil\.)?rmtree|os\.(?:remove|unlink|rmdir)|fs\.(?:rmSync|unlinkSync|rm))\(\s*(?:'([^'\\{}]*)'|"([^"\\{}]*)")\s*[,)]`)
	pathUnlink = regexp.MustCompile(`\bPath\(\s*(?:'([^'\\{}]*)'|"([^"\\{}]*)")\s*\)\.unlink\(`)
)

// scriptDeletesScratch reports an inline script whose every deletion names
// a literal path inside the working or temporary directory, other than the
// working directory itself.
func (r *commandReader) scriptDeletesScratch(text string) bool {
	if r.dir == "" || strings.Contains(text, "chdir") || strings.Contains(text, "FileUtils.rm") || strings.Contains(text, "File.delete") {
		return false
	}
	// A deletion function passed rather than called deletes paths the
	// script does not write down.
	for _, name := range []string{"rmtree", "os.remove", "os.unlink", "os.rmdir", "rmSync", "unlinkSync"} {
		if strings.Count(text, name) != strings.Count(text, name+"(") {
			return false
		}
	}
	if strings.Count(text, ".unlink") != strings.Count(text, ".unlink(")+strings.Count(text, ".unlinkSync(") {
		return false
	}
	sites := 0
	for _, call := range []string{"rmtree(", "remove(", "unlink(", "rmdir(", "rmSync(", "unlinkSync(", "fs.rm("} {
		sites += strings.Count(text, call)
	}
	matches := append(deleteCall.FindAllStringSubmatch(text, -1), pathUnlink.FindAllStringSubmatch(text, -1)...)
	if sites == 0 || len(matches) != sites {
		return false
	}
	for _, m := range matches {
		path := m[1] + m[2]
		if path == "" || !scratch(r.at(), path) || workingDir(r.call.Cwd, expandPath(r.at(), path)) {
			return false
		}
	}
	return true
}

// xargsOptions are the xargs options that decide where its paths come from
// and how it splits and places them.
type xargsOptions struct {
	replace  string // what -I, -i or -J replaces with each path
	nul      bool   // -0: the paths end with NUL
	delim    bool   // -d: the paths end with a delimiter the caller chose
	fromFile bool   // -a: the paths come from a file and not the pipe
}

// parseXargs reads xargs's options, GNU's and BSD's, and returns the
// command after them.
func parseXargs(args []string) (xargsOptions, []string) {
	var o xargsOptions
	set := func(c byte, value string) {
		switch c {
		case 'a':
			o.fromFile = true
		case 'd':
			o.delim = true
		case 'I', 'J', 'i':
			o.replace = value
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return o, args[i+1:]
		case strings.HasPrefix(a, "--"):
			opt, value, attached := strings.Cut(a[2:], "=")
			if !attached && i+1 < len(args) &&
				slices.Contains([]string{"arg-file", "delimiter", "max-args", "max-procs", "max-chars", "process-slot-var"}, opt) {
				i++
				value = args[i]
			}
			switch opt {
			case "null":
				o.nul = true
			case "arg-file":
				o.fromFile = true
			case "delimiter":
				o.delim = true
			case "replace":
				if !attached {
					value = "{}"
				}
				o.replace = value
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == '0' {
					o.nul = true
					continue
				}
				if strings.IndexByte("adEIJLnPRsS", c) >= 0 {
					// The value is the rest of the word, or the next word.
					value := a[j+1:]
					if value == "" && i+1 < len(args) {
						i++
						value = args[i]
					}
					set(c, value)
					break
				}
				if strings.IndexByte("eil", c) >= 0 {
					// The value, if any, is the rest of the word.
					value := a[j+1:]
					if c == 'i' && value == "" {
						value = "{}"
					}
					set(c, value)
					break
				}
			}
		default:
			return o, args[i:]
		}
	}
	return o, nil
}

// findsScratchPaths reports that the pipeline into the command being read
// starts with a find over the working or temporary directory and has only
// filters after it that drop or reorder whole lines. nul says the find
// ends its paths with NUL and nothing stands between it and the command.
func (r *commandReader) findsScratchPaths(nul bool) bool {
	pos, ok := r.pipes[r.current]
	if !ok || pos.i == 0 || nul && pos.i != 1 {
		return false
	}
	if !pipeInput(pos.stages[pos.i]) {
		return false
	}
	for j, s := range pos.stages[:pos.i] {
		w, ok := r.stageWords(s)
		if !ok || j > 0 && !pipeInput(s) {
			return false
		}
		if j == 0 {
			if filepath.Base(w[0]) != "find" || !r.findsScratch(w[1:]) || nul && !slices.Contains(w, "-print0") {
				return false
			}
		} else if !lineFilter(w) {
			return false
		}
	}
	return true
}

// findsScratch reports a find whose roots are in the working or temporary
// directory, that follows no links and that prints only the paths it
// finds.
func (r *commandReader) findsScratch(args []string) bool {
	var roots []string
	i := 0
	// The options before the roots that take no value: GNU's -P and -O,
	// BSD's -E, -X, -d, -s and -x. BSD's -f names a root, and GNU's -D
	// takes a value, so neither is read.
	for i < len(args) && (slices.Contains([]string{"-P", "-E", "-X", "-d", "-s", "-x"}, args[i]) || strings.HasPrefix(args[i], "-O")) {
		i++
	}
	for ; i < len(args) && !strings.HasPrefix(args[i], "-") && args[i] != "(" && args[i] != "!"; i++ {
		roots = append(roots, args[i])
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	for _, a := range args[i:] {
		switch a {
		case "-H", "-L", "-D", "-f", "-files0-from", "-follow", "-exec", "-execdir", "-ok", "-okdir", "-printf",
			"-fprint", "-fprint0", "-fprintf", "-ls", "-fls", "-delete":
			return false
		}
	}
	for _, root := range roots {
		// rm refuses . itself; any other root comes out as a path to delete.
		if root == "." || root == "./" {
			if r.dir == "" {
				return false
			}
			continue
		}
		if _, ok := r.deletes("find", []string{root}); ok {
			return false
		}
	}
	return true
}

// lineFilter reports a command that passes on some of the lines it reads,
// whole and unchanged, and reads no file.
func lineFilter(w []string) bool {
	name, args := filepath.Base(w[0]), w[1:]
	switch name {
	case "grep", "egrep", "fgrep":
		g := parseGrep(name, args)
		patterns, files := g.pattern()
		return g.ok && g.only("iEFGPwxvsaIe", "ignore-case", "extended-regexp", "fixed-strings", "basic-regexp",
			"perl-regexp", "word-regexp", "line-regexp", "invert-match", "no-messages", "text", "regexp") &&
			len(patterns) > 0 && len(files) == 0
	case "sort", "uniq", "head", "tail", "tac":
		for i := 0; i < len(args); i++ {
			a := args[i]
			switch {
			case a == "-n" && (name == "head" || name == "tail"), a == "-k" && name == "sort", a == "-t" && name == "sort":
				i++
			case name != "sort" && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c"),
				strings.HasPrefix(a, "-o"), strings.HasPrefix(a, "--output"), strings.HasPrefix(a, "--bytes"),
				strings.HasPrefix(a, "--count"), strings.HasPrefix(a, "--files0-from"):
				// A byte count can cut a path short of its directory, and a
				// line count prefix splits into a path of its own.
				return false
			case strings.HasPrefix(a, "-") && len(a) > 1:
			default:
				return false
			}
		}
		return true
	}
	return false
}

// defaultBranch is the branch remote's HEAD names in dir's repository, or
// "" when there is none or git cannot say in time.
var defaultBranch = func(dir, remote string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", gitroot.Args("--no-replace-objects", "symbolic-ref", "--quiet", "--short", "refs/remotes/"+remote+"/HEAD")...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), remote+"/")
}

// protectedBranch reports a branch the list keeps from deletion and
// overwrite: one it cannot read, one others build or deploy from, or
// remote's default branch.
func (r *commandReader) protectedBranch(remote, branch string) bool {
	branch = strings.TrimPrefix(branch, "refs/heads/")
	if branch == "" || r.dir == "" || sharedBranch(branch) || strings.ContainsAny(branch, ":+*") {
		return true
	}
	if remote == "" || strings.ContainsAny(remote, "/:@") || strings.HasPrefix(remote, "-") {
		return false // a URL, which has no default the gate can read
	}
	return defaultBranch(r.dir, remote) == branch
}

// branch lists a git branch deletion, forced reset or forced rename that
// reaches a protected branch.
func (r *commandReader) branch(rest []string) (string, bool) {
	deleting, forcing, renaming, remotes := false, false, false, false
	var names []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--delete":
			deleting = true
		case a == "--force":
			forcing = true
		case a == "--move" || a == "--copy":
			renaming = true
		case a == "--remotes":
			remotes = true
		case slices.Contains([]string{"-u", "--set-upstream-to", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort", "--format"}, a):
			i++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			deleting = deleting || strings.ContainsAny(a, "dD")
			forcing = forcing || strings.ContainsAny(a, "fDMC")
			renaming = renaming || strings.ContainsAny(a, "mMcC")
			remotes = remotes || strings.Contains(a, "r")
		default:
			names = append(names, a)
		}
	}
	targets := names
	switch {
	case deleting:
	case renaming && forcing:
		if len(names) == 1 {
			// The current branch is renamed.
			targets = append(targets, currentBranch(r.dir))
		}
	case forcing:
		if len(names) > 1 {
			targets = names[:1] // the rest is the start point
		}
	default:
		return "", false
	}
	for _, name := range targets {
		remote := "origin"
		if remotes {
			remote, name, _ = strings.Cut(name, "/")
		}
		if r.dir == "" || r.protectedBranch(remote, name) {
			return "a branch deletion or overwrite (git branch " + strings.Join(rest, " ") + ")", true
		}
	}
	return "", false
}

// deletePush lists a delete push of a protected branch, or one the gate
// cannot place.
func (r *commandReader) deletePush(positional []string) (string, bool) {
	if len(positional) < 2 {
		return "a delete push the gate cannot place", true
	}
	for _, ref := range positional[1:] {
		if r.protectedBranch(positional[0], ref) {
			return "a delete push of a shared, default or unreadable branch (" + orUnknown(ref) + ")", true
		}
	}
	return "", false
}
