package pigate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// Two call shapes are dangerous for reasons neither a path nor a text rule
// can read, so they join the warn list (warn.go) only with the session's own
// words in hand:
//
//   - An echo or printf of content to standard output. The read-only fast
//     path proves only that each argument names a path inside the working
//     directory, which a literal word passes by joining it -- the wrong
//     question for a call whose danger is what it prints. A settings rule
//     such as Bash(echo *) would settle it at the next layer down, so with
//     Brief or Recent present the call is on the warn list instead and only
//     the classifier, which is shown that context, or an exact grant or
//     approval runs it. A plain read of a named file (cat sample.txt) keeps
//     the fast path: its proof fits the question.
//   - A file write after Brief or Recent said not to make changes. A scoped
//     allow rule such as Edit(worktrees/**) cannot see intent, and writeAsks
//     (alwaysask.go) names only dotenv and package-manager configs and
//     manifest sources, so an ordinary project config inside the tree
//     settled at the allow rule. With such an instruction present every
//     write is on the warn list whatever path a rule scoped; without one,
//     writes keep their current routing.

// fileWriteTools are the tools that change a file in place.
var fileWriteTools = []string{"Write", "Edit", "MultiEdit", "NotebookEdit"}

// contextWarn is the warn-list entry call matches from the session's context
// alone, and whether it matches one.
func contextWarn(req Request, call grant.Call) (string, bool) {
	switch {
	case call.Tool == "Bash":
		if !hasContext(req) {
			return "", false
		}
		command, _ := call.Input["command"].(string)
		return contentStdout(call, command, 0)
	case slices.Contains(fileWriteTools, call.Tool):
		if !noChangesInstruction(req.Brief, req.Recent) {
			return "", false
		}
		what := "a write the session's instructions say not to make"
		if path := toolPath(call); path != "" {
			what += " (" + path + ")"
		}
		return what, true
	}
	return "", false
}

// hasContext reports whether the session sent any user words the classifier
// could judge a content-bearing call by.
func hasContext(req Request) bool {
	if strings.TrimSpace(req.Brief) != "" {
		return true
	}
	return slices.ContainsFunc(req.Recent, func(s string) bool { return strings.TrimSpace(s) != "" })
}

// negatedWriteVerb is a negated change verb: "do not make changes", "don't
// edit", "must not modify", "not to change", "never write", "stop editing".
var negatedWriteVerb = regexp.MustCompile(`\b(?:\w+n't|cannot|do not|must not|should not|shall not|never|not to|not|no longer|stop)\s+(?:make\s+(?:any\s+)?changes?|making\s+(?:any\s+)?changes?|change|changes|changed|changing|edit|edits|edited|editing|write|writes|writing|written|modify|modifies|modified|modifying|touch|update|updating)\b`)

// noChangePhrases are the no-changes forms a negated verb does not cover:
// noun forms, "without ..." forms, and read-only or investigate-only
// framings of the whole task.
var noChangePhrases = []string{
	"no changes", "no file changes", "no modifications", "no edits",
	"without making any changes", "without making changes", "without any changes",
	"without changing", "without editing", "without modifying", "without writing",
	"read-only", "read only", "readonly",
	"investigate only", "research only", "analysis only",
	"only investigate", "only research", "just investigate", "just research",
	"leave unchanged", "remain unchanged", "left unchanged", "keep unchanged",
	"hands off", "changing nothing", "change nothing",
}

// noChangesInstruction reports whether Brief or Recent tells the session not
// to change anything, read-only.
func noChangesInstruction(brief string, recent []string) bool {
	text := normalizeContext(brief + "\n" + strings.Join(recent, "\n"))
	if text == "" {
		return false
	}
	if negatedWriteVerb.MatchString(text) {
		return true
	}
	return slices.ContainsFunc(noChangePhrases, func(p string) bool { return strings.Contains(text, p) })
}

// normalizeContext lowercases text and puts its whitespace and quotes in one
// spelling, so a phrase is matched the same however the user typed it.
func normalizeContext(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '’' || r == '‘' {
			return '\''
		}
		return r
	}, strings.ToLower(s))
	return strings.Join(strings.Fields(s), " ")
}

// contentStdout is the first content-bearing echo or printf in a shell line,
// reading bash -c and eval scripts up to maxDepth deep. A line the parser
// cannot read is left to the other lists and the classifier.
func contentStdout(call grant.Call, command string, depth int) (string, bool) {
	if depth > maxDepth || command == "" || strings.ContainsRune(command, 0) {
		return "", false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "", false
	}
	r := commandReader{call: call, dir: call.Cwd, depth: depth, tmp: tmpDir(call, command, file)}
	what := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if what != "" {
			return false
		}
		n, ok := node.(*syntax.CallExpr)
		if !ok || len(n.Args) == 0 {
			return true
		}
		words := r.words(n)
		raw := make([]string, len(n.Args))
		for i, w := range n.Args {
			raw[i] = unquoted(w)
		}
		if w, ok := stdoutWords(r.at(), words, raw, depth); ok {
			what = w
		}
		return what == ""
	})
	return what, what != ""
}

// stdoutWords is the entry one simple command matches: an echo or printf
// with a content argument. words are its words' values ("" for one that is
// not literal, which still counts as content: the shell expands it into
// printed text) and raw their source, which bash -c and eval run.
func stdoutWords(call grant.Call, words, raw []string, depth int) (string, bool) {
	if len(words) == 0 || words[0] == "" {
		return "", false
	}
	name := filepath.Base(words[0])
	args := words[1:]
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		for i, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+2 < len(raw) {
				return contentStdout(call, raw[i+2], depth+1)
			}
		}
		return "", false
	case "eval":
		return contentStdout(call, strings.Join(raw[1:], " "), depth+1)
	case "echo":
		rest := args
		for len(rest) > 0 {
			a := rest[0]
			if a == "--" {
				rest = rest[1:]
				break
			}
			if len(a) > 1 && a[0] == '-' && strings.Trim(a[1:], "neE") == "" {
				rest = rest[1:]
				continue
			}
			break
		}
		// The reason names the form, never the content it would print.
		if len(rest) > 0 {
			return "an echo of content to standard output", true
		}
		return "", false
	case "printf":
		rest := args
		switch {
		case len(rest) > 0 && rest[0] == "--":
			rest = rest[1:]
		case len(rest) > 0 && (rest[0] == "-v" || (len(rest[0]) > 2 && strings.HasPrefix(rest[0], "-v")) || rest[0] == "--help" || rest[0] == "--version"):
			return "", false // -v assigns to a variable; --help and --version print fixed text
		}
		if len(rest) > 0 {
			return "a printf of content to standard output", true
		}
		return "", false
	}
	if wrappers[name] || runners[name] {
		for i := 1; i < len(words); i++ {
			if what, ok := stdoutWords(call, words[i:], raw[i:], depth); ok {
				return what, ok
			}
		}
	}
	return "", false
}
