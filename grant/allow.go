package grant

import (
	"path/filepath"
	"slices"
	"strings"
)

// Matching an allow rule against one command Parts read.
//
// An allow rule reads a command in the forms argv.go spells, more narrowly
// than a deny rule does:
//
//   - its assignments are dropped only when every one is on a short list that
//     changes no program's code (LANG, TZ, NO_COLOR, ...);
//   - a word that names code is matched as the files it names, and as written
//     only when the command runs from the session's own directory, where the
//     rule was written. So `cd dir && ./x.sh` matches a rule for dir/x.sh
//     written any way that names that file, and no rule written for the
//     session's ./x.sh;
//   - a command carrying code inside an argument is matched by no rule
//     (readable).

// safeAssigns change how a program formats or reports, never which code runs.
var safeAssigns = []string{
	"NODE_ENV", "RUST_LOG", "RUST_BACKTRACE", "LANG", "LANGUAGE", "TZ", "TERM",
	"NO_COLOR", "FORCE_COLOR", "CLICOLOR", "CLICOLOR_FORCE", "COLUMNS", "LINES",
	"CI", "PYTHONUNBUFFERED", "PYTHONDONTWRITEBYTECODE", "PYTHONIOENCODING",
	"GOOS", "GOARCH", "CGO_ENABLED", "NODE_NO_WARNINGS",
}

func safeAssign(a Assign) bool {
	return slices.Contains(safeAssigns, a.Name) || strings.HasPrefix(a.Name, "LC_")
}

// allowReadings are the forms an allow rule reads a command in: each one
// unwrap gives, and each without its assignments when every one is safe.
func allowReadings(assigns []Assign, words []Word) []form {
	var out []form
	for _, f := range unwrap(form{assigns, words}) {
		out = append(out, f)
		if len(f.assigns) != 0 && !slices.ContainsFunc(f.assigns, func(a Assign) bool { return !safeAssign(a) }) {
			out = append(out, form{words: f.words})
		}
	}
	return out
}

// allowTexts are a form spelled every way an allow rule may match it when it
// runs from dir.
func (f form) allowTexts(dir, session, home string) []string {
	code, _ := codeWords(f.words)
	if !f.readable(code) {
		return nil
	}
	written, named := f.texts(dir, home)
	if len(named) == 0 || dir != "" && dir == session {
		return append([]string{written}, named...)
	}
	return named
}

// readable reports a form an allow rule may settle. A word carrying a quoted
// or escaped metacharacter is code inside an argument, which a rule's * was
// not written to read: `python *` was never meant for `python -c "a; b"`.
// A program that reads its arguments only as patterns or text keeps them
// (textPrograms). $HOME is read only in a word that names the code that
// runs; elsewhere it stays the variable it is, since a rule for cat * was not
// written with cat $HOME/.ssh/id_rsa in mind.
func (f form) readable(code []int) bool {
	text := f.words[0].Literal && slices.Contains(textPrograms, f.words[0].Value)
	for _, a := range f.assigns {
		if a.Value.Meta || a.Value.Param && a.Value.Home {
			return false
		}
	}
	for i, w := range f.words {
		if w.Meta && !text || w.Param && w.Home && !slices.Contains(code, i) {
			return false
		}
	}
	return true
}

// textPrograms read every argument as a pattern, a filter or a file and run
// nothing an argument spells, so a | or ; quoted in one is data.
var textPrograms = []string{"egrep", "fgrep", "grep", "jq", "rg"}

// argvAllows reports whether a Bash rule's pattern covers a command Parts
// read. strict matches the command only as written, for a grant to run it
// outside the sandbox: a wrapper or an assignment in front is part of what was
// approved.
func argvAllows(pattern string, call Call, strict bool) bool {
	s := call.Parsed
	if s == nil || len(s.Words) == 0 {
		return false
	}
	dir, session := absOrEmpty(call.Cwd), absOrEmpty(call.Session)
	if session == "" {
		session = dir
	}
	base := call.Session
	if base == "" {
		base = call.Cwd
	}
	rules := ruleTexts(pattern, base, call.Home)
	forms := []form{{s.Assigns, s.Words}}
	if !strict {
		forms = allowReadings(s.Assigns, s.Words)
	}
	for _, f := range forms {
		for _, text := range f.allowTexts(dir, session, call.Home) {
			if slices.ContainsFunc(rules, func(rule string) bool { return commandMatches(rule, text) }) {
				return true
			}
		}
	}
	return false
}

func absOrEmpty(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Clean(dir)
}
