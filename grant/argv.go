package grant

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Matching a Bash rule against what a command runs.
//
// A command readLine reads is matched in every form that runs the same thing:
//
//   - as written, wrappers and all, so a rule for `timeout *` still reads it;
//   - with each wrapper that only changes how the command runs peeled off
//     (timeout, time, nice, nohup, stdbuf, env with assignments, command,
//     builtin, bare xargs), as Claude Code peels them;
//   - with its leading assignments dropped.
//
// The words that name code -- a program written as a path, and the script a
// shell is handed -- are also matched as the files they name. Each is read
// from the directory the command runs in, through ~ and $HOME and every
// symlink, and so is the same word in a rule, read from the session's own
// directory. So `cd dir && ./x.sh` matches a rule for dir/x.sh written any way
// that names that file.
//
// A deny or ask rule reads every one of those forms and the line's own text,
// so neither a wrapper nor a symlink hides a command from it.

// unnamed stands for a word no rule can name: what xargs reads from its input,
// or a code word that names no file the matcher can read. Only a * matches it.
const unnamed = "\x01"

var unnamedWord = Word{Text: unnamed, Value: unnamed}

// form is one way to read a simple command.
type form struct {
	assigns []Assign
	words   []Word
}

// unwrap is a command followed by each command its wrappers run, outermost
// first.
func unwrap(f form) []form {
	chain := []form{f}
	for range 8 {
		next, ok := peel(chain[len(chain)-1])
		if !ok {
			break
		}
		chain = append(chain, next)
	}
	return chain
}

// readings are the forms a deny or ask rule reads a command in: each one
// unwrap gives, with its assignments and without them.
func readings(assigns []Assign, words []Word) []form {
	var out []form
	for _, f := range unwrap(form{assigns, words}) {
		out = append(out, f)
		if len(f.assigns) != 0 {
			out = append(out, form{words: f.words})
		}
	}
	return out
}

// peel is the command a wrapper runs, when f is one the matcher reads: every
// word the wrapper itself takes written plainly, and a program after them.
func peel(f form) (form, bool) {
	w := f.words
	if len(w) < 2 || !w[0].Literal {
		return f, false
	}
	assigns := f.assigns
	var tail []Word
	i := 1
	switch w[0].Value {
	case "timeout":
		i = timeoutArgs(w)
	case "time":
		if w[1].Value == "-p" {
			i = 2
		}
	case "nice":
		for i < len(w) {
			v := w[i].Value
			switch {
			case v == "-n" && i+1 < len(w) && integer.MatchString(w[i+1].Value):
				i += 2
				continue
			case strings.HasPrefix(v, "--adjustment=") && integer.MatchString(v[len("--adjustment="):]),
				strings.HasPrefix(v, "-n") && integer.MatchString(v[2:]),
				strings.HasPrefix(v, "-") && integer.MatchString(v[1:]):
				i++
				continue
			}
			break
		}
	case "stdbuf":
		for i < len(w) {
			v := w[i].Value
			switch {
			case v == "-i" || v == "-o" || v == "-e":
				i += 2
				continue
			case len(v) > 2 && (strings.HasPrefix(v, "-i") || strings.HasPrefix(v, "-o") || strings.HasPrefix(v, "-e")),
				strings.HasPrefix(v, "--input="), strings.HasPrefix(v, "--output="), strings.HasPrefix(v, "--error="):
				i++
				continue
			}
			break
		}
	case "env":
		// Only assignments: an option to env can clear or rewrite what the
		// command sees.
		assigns = slices.Clone(assigns)
		for ; i < len(w) && w[i].Literal; i++ {
			name, value, ok := strings.Cut(w[i].Value, "=")
			if !ok || !envName.MatchString(name) {
				break
			}
			assigns = append(assigns, Assign{Name: name, Value: Word{
				Text: w[i].Text[len(name)+1:], Value: value, Literal: true, Param: w[i].Param, Meta: w[i].Meta,
			}})
		}
	case "command":
		// command -v and -V look a program up; -p runs it from a default PATH.
	case "nohup", "builtin", "noglob":
	case "xargs":
		// Bare xargs runs the command with arguments it reads from its input,
		// which no rule can name.
		tail = []Word{unnamedWord}
	default:
		return f, false
	}
	if i < 1 || i >= len(w) || strings.HasPrefix(w[i].Value, "-") || !program(w[i]) {
		return f, false
	}
	for _, x := range w[:i] {
		if !x.Literal {
			return f, false
		}
	}
	return form{assigns: assigns, words: append(slices.Clone(w[i:]), tail...)}, true
}

var (
	integer  = regexp.MustCompile(`^-?[0-9]+$`)
	duration = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[smhd]?$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// timeoutArgs is the index of the command timeout runs, or -1.
func timeoutArgs(w []Word) int {
	for i := 1; i < len(w); i++ {
		v := w[i].Value
		switch {
		case v == "--preserve-status", v == "--foreground", v == "-v", v == "--verbose":
		case v == "-s" || v == "-k":
			i++
		case strings.HasPrefix(v, "--signal="), strings.HasPrefix(v, "--kill-after="),
			len(v) > 2 && (strings.HasPrefix(v, "-s") || strings.HasPrefix(v, "-k")) && !strings.HasPrefix(v, "--"):
		default:
			if duration.MatchString(v) {
				return i + 1
			}
			return -1
		}
	}
	return -1
}

// shells read a script named by their first operand.
var shells = []string{"sh", "bash", "zsh", "dash", "ksh"}

// codeWords are the indexes of the words in a command that name code: the
// program, when written as a path, and the script a shell or source reads.
// ok is false for a shell told to read code from a file in a way the matcher
// does not follow.
func codeWords(words []Word) (idx []int, ok bool) {
	if pathLike(words[0]) {
		idx = append(idx, 0)
	}
	switch {
	case slices.Contains(shells, filepath.Base(words[0].Value)):
		j, ok := scriptArg(words)
		if !ok {
			return nil, false
		}
		if j > 0 {
			idx = append(idx, j)
		}
	case words[0].Value == "source" || words[0].Value == ".":
		if len(words) > 1 {
			if strings.HasPrefix(words[1].Value, "-") {
				return nil, false
			}
			idx = append(idx, 1)
		}
	}
	return idx, true
}

func pathLike(w Word) bool {
	return w.Home || strings.Contains(w.Value, "/")
}

// scriptArg is the index of the script a shell runs, or -1 when it runs a
// string (-c) or its input.
func scriptArg(words []Word) (int, bool) {
	for j := 1; j < len(words); j++ {
		v := words[j].Value
		dash := strings.HasPrefix(v, "-") || strings.HasPrefix(v, "+")
		if dash && !words[j].Literal {
			return 0, false
		}
		switch {
		case v == "--" || v == "-":
			if j+1 < len(words) {
				return j + 1, true
			}
			return -1, true
		case strings.HasPrefix(v, "--"):
			if v == "--rcfile" || v == "--init-file" || strings.Contains(v, "=") {
				return 0, false
			}
		case dash:
			flags := v[1:]
			if strings.ContainsAny(flags, "cs") {
				return -1, true
			}
			// -o and -O each take the next word.
			j += strings.Count(flags, "o") + strings.Count(flags, "O")
		default:
			return j, true
		}
	}
	return -1, true
}

// names are the paths a code word may be matched as: the path cleaned by name,
// and the file it resolves to through every symlink. A word that is not one
// plain path has none. lookup says a bare name is a file in dir when there is
// one there, as bash reads its script; otherwise a bare name is searched for
// and names nothing.
func names(w Word, dir, home string, lookup bool) []string {
	if !w.Literal || w.Value == "" || w.Value == unnamed {
		return nil
	}
	if !w.Home && !filepath.IsAbs(w.Value) {
		if !filepath.IsAbs(dir) {
			return nil
		}
		if !strings.Contains(w.Value, "/") {
			if info, err := os.Stat(dir + "/" + w.Value); !lookup || err != nil || info.IsDir() {
				return nil
			}
		}
	}
	return pathNames(wordPath(w, dir, home))
}

// wordPath is the path a word names, read from dir.
func wordPath(w Word, dir, home string) string {
	switch {
	case w.Home && home == "":
		// Without the home directory a rule and a command still name the
		// same file by the same ~, which no command on the line has moved.
		return w.Value
	case w.Home:
		if !filepath.IsAbs(home) {
			return ""
		}
		return home + w.Value[1:]
	case filepath.IsAbs(w.Value):
		return w.Value
	case filepath.IsAbs(dir):
		return dir + "/" + w.Value
	}
	return ""
}

func pathNames(path string) []string {
	if path == "" {
		return nil
	}
	var out []string
	if !hasDotDot(path) {
		out = append(out, cleanPath(path))
	}
	if !strings.HasPrefix(path, "~") {
		if p, ok := physical(path); ok && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func cleanPath(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return "~/" + strings.TrimPrefix(filepath.Clean("/"+rest), "/")
	}
	return filepath.Clean(path)
}

// physical is the file an absolute path reaches, read through every symlink
// the way the kernel walks it, .. included. Of a path that does not exist yet,
// the part that does is resolved and the rest kept, so long as no .. is in it.
func physical(path string) (string, bool) {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p, true
	}
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", false
	}
	dir, base := filepath.Split(trimmed)
	if base == "" || base == "." || base == ".." {
		return "", false
	}
	parent, ok := physical(dir)
	if !ok {
		return "", false
	}
	return filepath.Join(parent, base), true
}

// texts are a form spelled as written and, when it has code words, spelled
// with each renamed as the files it names, read from dir. A code word that
// names no file the matcher can read is renamed unnamed, and so is all a shell
// is given when it reads its code in a way codeWords does not follow.
func (f form) texts(dir, home string) (written string, named []string) {
	words := f.words
	code, ok := codeWords(words)
	if !ok {
		words = []Word{words[0], unnamedWord}
		code = nil
		if pathLike(words[0]) {
			code = []int{0}
		}
	}
	written = spell(f.assigns, words, nil)
	if len(code) == 0 {
		return written, nil
	}
	files := make(map[int][]string, len(code))
	for _, i := range code {
		files[i] = names(words[i], dir, home, i != 0 && words[0].Value != "source" && words[0].Value != ".")
	}
	for k := range 2 {
		text := spell(f.assigns, words, func(i int) (string, bool) {
			ns, ok := files[i]
			switch {
			case !ok:
				return "", false
			case len(ns) == 0:
				return unnamed, true
			}
			return escapeName(ns[min(k, len(ns)-1)]), true
		})
		if !slices.Contains(named, text) {
			named = append(named, text)
		}
	}
	return written, named
}

// spell joins a command's words as a rule matches them, sub giving the text of
// any word it renames.
func spell(assigns []Assign, words []Word, sub func(int) (string, bool)) string {
	parts := make([]string, 0, len(assigns)+len(words))
	for _, a := range assigns {
		parts = append(parts, a.Name+"="+a.Value.Text)
	}
	for i, w := range words {
		if sub != nil {
			if text, ok := sub(i); ok {
				parts = append(parts, text)
				continue
			}
		}
		parts = append(parts, w.Text)
	}
	return strings.Join(parts, " ")
}

// escapeName spells a path the way a word's Text spells its characters.
func escapeName(path string) string {
	if !strings.ContainsAny(path, CommandMeta) {
		return path
	}
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if strings.IndexByte(CommandMeta, path[i]) >= 0 {
			out.WriteByte('\\')
		}
		out.WriteByte(path[i])
	}
	return out.String()
}

// ruleShape is a Bash rule's pattern read as a command.
type ruleShape struct {
	assigns []Assign
	words   []Word
	prefix  bool
	code    []int
}

var (
	ruleShapesMu sync.Mutex
	ruleShapes   = map[string]*ruleShape{}
)

// shapeOf reads a rule's pattern as one command, nil when it is not one.
func shapeOf(pattern, home string) *ruleShape {
	key := home + "\x00" + pattern
	ruleShapesMu.Lock()
	shape, seen := ruleShapes[key]
	ruleShapesMu.Unlock()
	if seen {
		return shape
	}
	shape = readShape(pattern, home)
	ruleShapesMu.Lock()
	if len(ruleShapes) >= 4096 {
		clear(ruleShapes)
	}
	ruleShapes[key] = shape
	ruleShapesMu.Unlock()
	return shape
}

func readShape(pattern, home string) *ruleShape {
	body, prefix := strings.CutSuffix(pattern, ":*")
	simples, ok := readLine(body, "", home, true)
	if !ok || len(simples) != 1 {
		return nil
	}
	s := simples[0]
	if len(s.Redirects) != 0 || s.Stdin || len(s.Words) == 0 {
		return nil
	}
	shape := &ruleShape{assigns: s.Assigns, words: s.Words, prefix: prefix}
	shape.code, _ = codeWords(s.Words)
	return shape
}

// ruleTexts are a Bash rule's pattern spelled every way a command's text may
// match it: as written, as its words spell it, and with each code word in it
// renamed as the file it names, read from base, the session's directory.
func ruleTexts(pattern, base, home string) []string {
	out := []string{pattern}
	shape := shapeOf(pattern, home)
	if shape == nil {
		return out
	}
	suffix := ""
	if shape.prefix {
		suffix = ":*"
	}
	add := func(text string) {
		if text += suffix; !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	add(spell(shape.assigns, shape.words, nil))
	if len(shape.code) == 0 {
		return out
	}
	named := make(map[int][]string, len(shape.code))
	for _, i := range shape.code {
		if named[i] = ruleNames(shape.words[i], base, home); len(named[i]) == 0 {
			return out
		}
	}
	for k := range 2 {
		add(spell(shape.assigns, shape.words, func(i int) (string, bool) {
			ns, ok := named[i]
			if !ok {
				return "", false
			}
			return escapeName(ns[min(k, len(ns)-1)]), true
		}))
	}
	return out
}

// ruleNames are the paths a rule's code word names, where a * matches
// anything. The physical name resolves the directories before the first *.
func ruleNames(w Word, base, home string) []string {
	path := wordPath(w, base, home)
	star := strings.Index(path, "*")
	if path == "" || star < 0 {
		return pathNames(path)
	}
	var out []string
	if !hasDotDot(path) {
		clean := cleanPath(path)
		if strings.HasSuffix(path, "/") && !strings.HasSuffix(clean, "/") {
			clean += "/"
		}
		out = append(out, clean)
	}
	cut := strings.LastIndex(path[:star], "/")
	if cut < 0 || strings.HasPrefix(path, "~") || hasDotDot(path[cut:]) {
		return out
	}
	dir := path[:cut]
	if dir == "" {
		dir = "/"
	}
	if p, ok := physical(dir); ok && !strings.Contains(p, "*") {
		name := strings.TrimSuffix(p, "/") + path[cut:]
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// denyTexts are every spelling of a shell call a deny or ask rule is matched
// against: each piece of its text between separators, each with its wrappers
// peeled, and, when the line parses, each command it runs in every form
// readings gives, with code words as written and as the files they name.
func denyTexts(call Call) []string {
	command, _ := call.Input["command"].(string)
	var out []string
	add := func(texts ...string) {
		for _, t := range texts {
			if t != "" && !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	for _, piece := range Commands(command) {
		add(piece)
		fields := strings.Fields(piece)
		words := make([]Word, len(fields))
		for i, f := range fields {
			words[i] = Word{Text: f, Value: f, Literal: !strings.ContainsAny(f, "*?[]{}$`\"'\\~")}
		}
		for _, f := range readings(nil, words)[1:] {
			add(spell(f.assigns, f.words, nil))
		}
	}
	simples, _ := readLine(command, call.Cwd, call.Home, false)
	for _, s := range simples {
		dirs := s.Dirs
		if dirs == nil {
			dirs = []string{""}
		}
		for _, f := range readings(s.Assigns, s.Words) {
			for _, dir := range dirs {
				written, named := f.texts(dir, call.Home)
				add(written)
				add(named...)
			}
		}
	}
	return out
}
