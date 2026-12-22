package grant

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Parts reads a shell call's line as the simple commands it runs, each a call
// of its own: Parsed is the command, Cwd the one directory it runs in ("" when
// that is not one known directory) and Session the directory a rule's relative
// path is read from. Input["command"] is the command as Shell writes it. ok is
// false for a line that is more than simple commands joined by &&, ||, ; or a
// pipe, or that carries a word no rule can read (shell.go).
func Parts(call Call) ([]Call, bool) {
	if call.Tool != "Bash" {
		return nil, false
	}
	command, _ := call.Input["command"].(string)
	simples, ok := readLine(command, call.Cwd, call.Home, false)
	if !ok {
		return nil, false
	}
	session := call.Session
	if session == "" {
		session = call.Cwd
	}
	parts := make([]Call, 0, len(simples))
	for i := range simples {
		// A part keeps everything else the call carries -- a sandbox bypass,
		// which no rule speaks for -- and changes only what it runs.
		input := make(map[string]any, len(call.Input))
		for key, value := range call.Input {
			input[key] = value
		}
		input["command"] = simples[i].Shell()
		part := call
		part.Input = input
		part.Cwd = ""
		if len(simples[i].Dirs) == 1 {
			part.Cwd = simples[i].Dirs[0]
		}
		part.Session = session
		part.Parsed = &simples[i]
		parts = append(parts, part)
	}
	return parts, true
}

// Shell is the command written back as a shell line that passes the same
// words, its redirects left off, for a reader that parses it again. A word
// that is not literal keeps its rule spelling.
func (s *Simple) Shell() string {
	quote := func(w Word) string {
		if w.Literal && !w.Home {
			if q, err := syntax.Quote(w.Value, syntax.LangBash); err == nil {
				return q
			}
		}
		return w.Text
	}
	parts := make([]string, 0, len(s.Assigns)+len(s.Words))
	for _, a := range s.Assigns {
		parts = append(parts, a.Name+"="+quote(a.Value))
	}
	for _, w := range s.Words {
		parts = append(parts, quote(w))
	}
	return strings.Join(parts, " ")
}
