package grant

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Reading a shell line as the commands it runs.
//
// A Bash rule is matched against what a command runs, not the characters the
// agent typed. readLine parses a line with a real shell parser and hands back
// each simple command on it, spelled the way a rule matches it -- quotes and
// escapes removed, a glob kept as written -- with the directories it may run
// in. It reads no line with anything a rule cannot read ahead of time: a
// substitution, a parameter other than $? and $HOME, a subshell, a background
// job, a heredoc whose body the shell would expand. A deny rule still matches
// such a line by its text.
//
// The reader follows `cd DIR` the way bash does by default, through && and ||
// as well as ;, so a command after `cd a || cd b` may run in either. It stops
// following where it cannot be sure: a line that may set HOME, CDPATH or PWD, a
// cd whose .. would land elsewhere read through the links it passes, any other
// command that moves the shell (pushd, source, eval).

// Simple is one simple command a shell line runs.
type Simple struct {
	// Assigns are the NAME=value words in front of the program.
	Assigns []Assign
	// Words are the program and its arguments. A command run under bash's
	// time keyword starts with a time word, which a rule reads as the wrapper
	// it is.
	Words []Word
	// Redirects are the command's redirects, a heredoc aside. Which of them a
	// rule may leave unnamed is the caller's to judge.
	Redirects []Redirect
	// Stdin reports a heredoc or here-string with nothing in it the shell
	// expands: data the command reads, which no rule has to name.
	Stdin bool
	// Cd reports `cd DIR` or `cd -- DIR`, which runs nothing of its own.
	Cd bool
	// Dirs are the directories the command may run in: one when every way the
	// line reaches it leaves the shell in the same place, more when a cd before
	// it may have failed, and nil when that is unknown.
	Dirs []string

	// moves reports a command that may change the shell's directory.
	moves bool
}

// Assign is one NAME=value in front of a command.
type Assign struct {
	Name  string
	Value Word
}

// Word is one shell word as a rule reads it.
type Word struct {
	// Text is the word spelled as a rule matches it: quotes and escapes
	// removed, a glob kept, and a character that would otherwise end a
	// command escaped, since the shell passes it as part of one word. A ~ the
	// shell keeps as a character is escaped too, so it never reads as home.
	Text string
	// Value is what the shell passes, with a leading ~ standing for the home
	// directory when Home is set. It is exact only when Literal is.
	Value string
	// Literal reports a word the shell passes as written: no glob, no
	// parameter other than $HOME, no ~user.
	Literal bool
	// Home reports a Value starting with a ~ the shell expands to the home
	// directory, written as ~ or $HOME.
	Home bool
	// Param reports a word that read a parameter, $? or $HOME.
	Param bool
	// Meta reports a character that would end a command -- one of
	// ; & | ` $ < > or a line break -- passed as part of the word because it
	// is quoted or escaped: a script or other code inside an argument, which
	// an allow rule's * was not written to read.
	Meta bool
}

// Redirect is one redirect a command carries.
type Redirect struct {
	// FD is the descriptor written before the operator, if any.
	FD string
	// Op is the operator: >, >>, >|, &>, &>>, <, >& or <&.
	Op     string
	Target Word
}

// readLine is every simple command on a line run from cwd. rule reads a rule's
// pattern, where a glob may stand anywhere and a comment is not one.
func readLine(command, cwd, home string, rule bool) ([]Simple, bool) {
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return nil, false
	}
	file, err := syntax.NewParser(syntax.KeepComments(true)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, false
	}
	if rule && hasComment(file) {
		return nil, false
	}
	set := maySet(file)
	r := reader{
		sp:     speller{home: !set["HOME"] && plainHome(home), rule: rule},
		home:   home,
		follow: !set["CDPATH"] && !set["PWD"],
	}
	var dirs []string
	if filepath.IsAbs(cwd) {
		dirs = []string{filepath.Clean(cwd)}
	}
	for _, stmt := range file.Stmts {
		succ, fail, ok := r.stmt(stmt, dirs, nil)
		if !ok {
			return nil, false
		}
		dirs = merge(succ, fail)
	}
	return r.out, len(r.out) != 0
}

type reader struct {
	sp     speller
	home   string
	follow bool
	out    []Simple
}

// stmt reads one statement run from any of dirs, and reports where the shell
// may be after it: succ when it succeeded, fail when it failed. timed are the
// words a time keyword around it stands for.
func (r *reader) stmt(stmt *syntax.Stmt, dirs []string, timed []Word) (succ, fail []string, ok bool) {
	if stmt.Background || stmt.Coprocess || stmt.Negated {
		return nil, nil, false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		if len(stmt.Redirs) != 0 {
			return nil, nil, false
		}
		switch cmd.Op {
		case syntax.AndStmt:
			// What runs after && runs only where what came before succeeded.
			xs, xf, ok := r.stmt(cmd.X, dirs, timed)
			if !ok {
				return nil, nil, false
			}
			ys, yf, ok := r.stmt(cmd.Y, xs, timed)
			return ys, merge(xf, yf), ok
		case syntax.OrStmt:
			// What runs after || runs only where what came before failed,
			// which a cd that failed leaves in the directory it never left.
			xs, xf, ok := r.stmt(cmd.X, dirs, timed)
			if !ok {
				return nil, nil, false
			}
			ys, yf, ok := r.stmt(cmd.Y, xf, timed)
			return merge(xs, ys), yf, ok
		case syntax.Pipe, syntax.PipeAll:
			// Each command in a pipeline runs in a subshell of its own, so a cd
			// in one moves nothing after it -- unless lastpipe runs the last
			// one in this shell, which is not followed.
			before := len(r.out)
			if _, _, ok := r.stmt(cmd.X, dirs, timed); !ok {
				return nil, nil, false
			}
			if _, _, ok := r.stmt(cmd.Y, dirs, timed); !ok {
				return nil, nil, false
			}
			if slices.ContainsFunc(r.out[before:], func(s Simple) bool { return s.moves }) {
				return nil, nil, true
			}
			return dirs, dirs, true
		}
		return nil, nil, false
	case *syntax.TimeClause:
		if cmd.Stmt == nil || len(stmt.Redirs) != 0 {
			return nil, nil, false
		}
		words := append(slices.Clone(timed), literal("time"))
		if cmd.PosixFormat {
			words = append(words, literal("-p"))
		}
		return r.stmt(cmd.Stmt, dirs, words)
	case *syntax.CallExpr:
		if len(cmd.Args) == 0 {
			return nil, nil, false
		}
		var assigns []Assign
		for _, a := range cmd.Assigns {
			if a.Name == nil || a.Append || a.Naked || a.Index != nil || a.Array != nil {
				return nil, nil, false
			}
			value := Word{Literal: true}
			if a.Value != nil {
				var ok bool
				if value, ok = r.sp.word(a.Value); !ok {
					return nil, nil, false
				}
			}
			assigns = append(assigns, Assign{Name: a.Name.Value, Value: value})
		}
		words := make([]Word, 0, len(cmd.Args))
		for _, arg := range cmd.Args {
			w, ok := r.sp.word(arg)
			if !ok {
				return nil, nil, false
			}
			words = append(words, w)
		}
		return r.simple(assigns, words, stmt.Redirs, dirs, timed)
	case *syntax.DeclClause:
		// export, declare, local, readonly, typeset: a command whose arguments
		// the parser reads as assignments, spelled back as the words they are.
		words := []Word{literal(cmd.Variant.Value)}
		for _, a := range cmd.Args {
			if a.Append || a.Index != nil || a.Array != nil {
				return nil, nil, false
			}
			switch {
			case a.Naked && a.Name == nil:
				w, ok := r.sp.word(a.Value)
				if !ok {
					return nil, nil, false
				}
				words = append(words, w)
			case a.Naked:
				words = append(words, literal(a.Name.Value))
			default:
				value := Word{Literal: true}
				if a.Value != nil {
					var ok bool
					if value, ok = r.sp.word(a.Value); !ok {
						return nil, nil, false
					}
				}
				words = append(words, Word{
					Text:    a.Name.Value + "=" + value.Text,
					Value:   a.Name.Value + "=" + value.Value,
					Literal: value.Literal,
					Param:   value.Param,
					Meta:    value.Meta,
				})
			}
		}
		return r.simple(nil, words, stmt.Redirs, dirs, timed)
	}
	return nil, nil, false
}

// simple records one simple command run from dirs and reports where the shell
// may be after it.
func (r *reader) simple(assigns []Assign, words []Word, redirs []*syntax.Redirect, dirs []string, timed []Word) (succ, fail []string, ok bool) {
	// The program is looked up as written, so a word the shell would expand
	// could name another program than the one a rule spells.
	if !r.sp.rule && !program(words[0]) {
		return nil, nil, false
	}
	s := Simple{Assigns: assigns, Dirs: dirs}
	if !r.redirects(&s, redirs) {
		return nil, nil, false
	}
	s.moves = movesDir(words)
	if s.moves && len(assigns) == 0 && words[0].Value == "cd" {
		args := words[1:]
		s.Cd = len(args) == 1 && !strings.HasPrefix(args[0].Value, "-") ||
			len(args) == 2 && args[0].Value == "--"
	}
	s.Words = append(slices.Clone(timed), words...)
	r.out = append(r.out, s)
	switch {
	case s.Cd:
		return r.cd(dirs, words[len(words)-1]), dirs, true
	case s.moves:
		return nil, nil, true
	}
	return dirs, dirs, true
}

func (r *reader) redirects(s *Simple, redirs []*syntax.Redirect) bool {
	for _, redir := range redirs {
		fd := ""
		if redir.N != nil {
			if redir.N.Value == "" || strings.Trim(redir.N.Value, "0123456789") != "" {
				return false
			}
			fd = redir.N.Value
		}
		switch redir.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if !literalBody(redir.Hdoc) {
				return false
			}
			s.Stdin = true
			continue
		case syntax.WordHdoc:
			w, ok := r.sp.word(redir.Word)
			if !ok || !w.Literal || w.Param {
				return false
			}
			s.Stdin = true
			continue
		}
		op, ok := redirectOps[redir.Op]
		if !ok {
			return false
		}
		target, ok := r.sp.word(redir.Word)
		if !ok {
			return false
		}
		s.Redirects = append(s.Redirects, Redirect{FD: fd, Op: op, Target: target})
	}
	return true
}

var redirectOps = map[syntax.RedirOperator]string{
	syntax.RdrOut: ">",
	syntax.AppOut: ">>",
	syntax.ClbOut: ">|",
	syntax.RdrAll: "&>",
	syntax.AppAll: "&>>",
	syntax.RdrIn:  "<",
	syntax.DplOut: ">&",
	syntax.DplIn:  "<&",
}

// program reports a word the shell looks up as one program a rule can name.
func program(w Word) bool {
	return w.Value == "[" || w.Literal && w.Value != "" && !strings.ContainsAny(w.Value, "*?[]{}")
}

// movesDir reports a command that may change the shell's directory.
func movesDir(words []Word) bool {
	switch words[0].Value {
	case "cd", "pushd", "popd", "source", ".", "eval":
		return true
	case "builtin", "command":
		return len(words) > 1 && slices.Contains([]string{"cd", "pushd", "popd"}, words[1].Value)
	}
	return false
}

// cd is where `cd target` lands from each of dirs, nil when that is unknown
// from any of them.
func (r *reader) cd(dirs []string, target Word) []string {
	if !r.follow || !target.Literal || target.Value == "" {
		return nil
	}
	var raw []string
	switch {
	case target.Home:
		if !filepath.IsAbs(r.home) {
			return nil
		}
		raw = []string{r.home + target.Value[1:]}
	case filepath.IsAbs(target.Value):
		raw = []string{target.Value}
	case dirs == nil:
		return nil
	default:
		for _, d := range dirs {
			raw = append(raw, d+"/"+target.Value)
		}
	}
	var out []string
	for _, path := range raw {
		dir, ok := cdTo(path)
		if !ok {
			return nil
		}
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// cdTo is where bash's cd lands for path: the path cleaned of . and .. by name,
// as bash sets PWD. A directory that does not exist, which the cd would fail to
// reach, is unknown, and so is a .. that lands elsewhere read through the links
// before it, as `set -P` or a retry of the raw path would read it.
func cdTo(path string) (string, bool) {
	dir := filepath.Clean(path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", false
	}
	if hasDotDot(path) {
		raw, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", false
		}
		clean, err := filepath.EvalSymlinks(dir)
		if err != nil || raw != clean {
			return "", false
		}
	}
	return dir, true
}

// merge is where the shell may be after either of two ways through a line.
// Past a few directories the set stops being worth following.
func merge(a, b []string) []string {
	if a == nil || b == nil {
		return nil
	}
	out := slices.Clone(a)
	for _, d := range b {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if len(out) > 4 {
		return nil
	}
	return out
}

func hasDotDot(path string) bool {
	return slices.Contains(strings.Split(path, "/"), "..")
}

// literalBody reports a heredoc body with nothing in it the shell expands: a
// quoted delimiter's body, or an unquoted one with no parameter or
// substitution.
func literalBody(body *syntax.Word) bool {
	if body == nil {
		return true
	}
	for _, part := range body.Parts {
		if _, ok := part.(*syntax.Lit); !ok {
			return false
		}
	}
	return true
}

func hasComment(file *syntax.File) bool {
	found := len(file.Last) != 0
	syntax.Walk(file, func(node syntax.Node) bool {
		if stmt, ok := node.(*syntax.Stmt); ok && len(stmt.Comments) != 0 {
			found = true
		}
		return !found
	})
	return found
}

// watched are the variables the reader takes as the session left them: HOME,
// which ~ and $HOME read, and CDPATH and PWD, which decide where a cd lands.
var watched = []string{"HOME", "CDPATH", "PWD"}

// setters are the builtins that set a variable named by an argument.
var setters = []string{
	"read", "mapfile", "readarray", "getopts", "let", "unset", "export",
	"declare", "typeset", "local", "readonly", "nameref",
}

// maySet reports each watched variable the line may set before a later command
// reads it: an assignment to it, a word that names it, or a setter given a word
// the shell would expand into a name. eval, source and . run code the line does
// not show, so they may set any of them.
func maySet(file *syntax.File) map[string]bool {
	set := map[string]bool{}
	all := func() {
		for _, name := range watched {
			set[name] = true
		}
	}
	scan := func(text string) {
		for _, name := range watched {
			if strings.Contains(text, name) {
				set[name] = true
			}
		}
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Redirect:
			// A heredoc's body is data, whatever it names.
			if n.Word != nil {
				scan(flat(n.Word))
			}
			return false
		case *syntax.Assign:
			if n.Name != nil {
				scan(n.Name.Value)
			}
		case *syntax.ParamExp:
			if n.Param != nil && slices.Contains(watched, n.Param.Value) && !simpleParam(n) {
				set[n.Param.Value] = true
			}
		case *syntax.Word:
			scan(flat(n))
		case *syntax.CallExpr:
			args := n.Args
			for len(args) > 1 && slices.Contains([]string{"builtin", "command"}, flat(args[0])) {
				args = args[1:]
			}
			if len(args) == 0 {
				break
			}
			switch name := flat(args[0]); {
			case name == "eval" || name == "source" || name == ".":
				all()
			case slices.Contains(setters, name) || name == "printf" && slices.ContainsFunc(args[1:], func(w *syntax.Word) bool {
				return strings.HasPrefix(flat(w), "-")
			}):
				if slices.ContainsFunc(args[1:], func(w *syntax.Word) bool { return !plainWord(w) }) {
					all()
				}
			}
		case *syntax.DeclClause:
			for _, a := range n.Args {
				if a.Value != nil && !plainWord(a.Value) {
					all()
				}
			}
		}
		return true
	})
	return set
}

// flat is a word's text with its quotes and escapes taken out, close enough to
// tell whether it names a variable.
func flat(word *syntax.Word) string {
	var out strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(ps []syntax.WordPart) {
		for _, part := range ps {
			switch part := part.(type) {
			case *syntax.Lit:
				out.WriteString(strings.ReplaceAll(part.Value, `\`, ""))
			case *syntax.SglQuoted:
				out.WriteString(part.Value)
			case *syntax.DblQuoted:
				parts(part.Parts)
			default:
				out.WriteByte(0)
			}
		}
	}
	parts(word.Parts)
	return out.String()
}

// plainWord reports a word the shell passes as one string it does not expand.
func plainWord(word *syntax.Word) bool {
	for _, part := range word.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(part.Value, "*?[]{}~") {
				return false
			}
		case *syntax.SglQuoted:
			if part.Dollar {
				return false
			}
		case *syntax.DblQuoted:
			for _, inner := range part.Parts {
				if _, ok := inner.(*syntax.Lit); !ok {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// plainHome reports a home directory the shell would pass as one word.
func plainHome(home string) bool {
	return !strings.ContainsAny(home, " \t\n*?[")
}

func simpleParam(p *syntax.ParamExp) bool {
	return p.Param != nil && p.Flags == nil &&
		!p.Excl && !p.Length && !p.Width && !p.IsSet &&
		p.Split == syntax.OptUnset && p.GlobSubst == syntax.OptUnset && p.RcExpand == syntax.OptUnset &&
		p.NestedParam == nil && p.Index == nil &&
		len(p.Modifiers) == 0 && p.Slice == nil &&
		p.Repl == nil && p.Names == 0 && p.Exp == nil
}

// literal is a word written plainly.
func literal(v string) Word {
	return Word{Text: v, Value: v, Literal: true}
}

// speller spells words. home says $HOME and a leading ~ may be read as the
// home directory; rule says a rule's pattern is being read.
type speller struct {
	home, rule bool
}

func (s speller) word(word *syntax.Word) (Word, bool) {
	out := Word{Literal: true}
	if word == nil {
		return out, true
	}
	var text, value strings.Builder
	for i, part := range word.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			v := part.Value
			if i == 0 && strings.HasPrefix(v, "~") {
				switch {
				case v == "~" && len(word.Parts) == 1, strings.HasPrefix(v, "~/"):
					if s.home {
						out.Home = true
					} else {
						out.Literal = false
					}
				default:
					// ~user, or a ~ the shell reads with the quoted text after
					// it, which it leaves alone or expands to another user's
					// home: a rule reads it as written.
					out.Literal = false
				}
				text.WriteString("~")
				value.WriteString("~")
				v = v[1:]
			}
			unquoted(&text, &value, v, &out)
		case *syntax.SglQuoted:
			if part.Dollar {
				return Word{}, false
			}
			quoted(&text, &value, part.Value, &out)
		case *syntax.DblQuoted:
			if part.Dollar {
				return Word{}, false
			}
			for _, inner := range part.Parts {
				switch inner := inner.(type) {
				case *syntax.Lit:
					quoted(&text, &value, doubleQuoted(inner.Value), &out)
				case *syntax.ParamExp:
					if !s.param(&text, &value, inner, &out) {
						return Word{}, false
					}
				default:
					return Word{}, false
				}
			}
		case *syntax.ParamExp:
			if !s.param(&text, &value, part, &out) {
				return Word{}, false
			}
		default:
			return Word{}, false
		}
	}
	out.Text, out.Value = text.String(), value.String()
	if out.Home && out.Value != "~" && !strings.HasPrefix(out.Value, "~/") {
		return Word{}, false
	}
	return out, true
}

// param spells the two parameters a rule can read: $?, an exit status, and
// $HOME at the start of a word, the same directory a ~ there names.
func (s speller) param(text, value *strings.Builder, p *syntax.ParamExp, out *Word) bool {
	if !simpleParam(p) {
		return false
	}
	switch p.Param.Value {
	case "?":
		text.WriteString(`\$?`)
		value.WriteString("$?")
		out.Literal = false
	case "HOME":
		if !s.home || text.Len() != 0 {
			return false
		}
		text.WriteString("~")
		value.WriteString("~")
		out.Home = true
	default:
		return false
	}
	out.Param = true
	return true
}

// unquoted spells text the shell reads unquoted: a backslash escapes the
// character after it, and a glob or a brace is left for the shell to expand.
func unquoted(text, value *strings.Builder, v string, out *Word) {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\\' && i+1 < len(v) {
			i++
			if v[i] == '\n' {
				continue
			}
			putChar(text, value, v[i], out)
			continue
		}
		if strings.IndexByte("*?[]{}", c) >= 0 {
			out.Literal = false
		}
		putChar(text, value, c, out)
	}
}

// quoted spells text the shell passes as it is.
func quoted(text, value *strings.Builder, v string, out *Word) {
	for i := 0; i < len(v); i++ {
		putChar(text, value, v[i], out)
	}
}

func putChar(text, value *strings.Builder, c byte, out *Word) {
	value.WriteByte(c)
	meta := strings.IndexByte(CommandMeta, c) >= 0
	out.Meta = out.Meta || meta
	if meta || c == '~' && text.Len() == 0 {
		text.WriteByte('\\')
	}
	text.WriteByte(c)
}

// doubleQuoted is what the shell makes of text between double quotes: a
// backslash escapes only $, `, ", \ and a newline, and is kept before
// anything else.
func doubleQuoted(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var out strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && strings.IndexByte("$`\"\\\n", v[i+1]) >= 0 {
			i++
			if v[i] == '\n' {
				continue
			}
		}
		out.WriteByte(v[i])
	}
	return out.String()
}
