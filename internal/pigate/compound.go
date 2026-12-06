package pigate

import (
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// A pi session's shell command is read part by part, the way Claude Code reads
// a compound command: every command the line runs has to be allowed, and a
// `cd` before them needs no rule of its own. Without that, no settings rule
// could allow the shape every pi session writes -- `cd <dir> && sed ...` -- so
// a rule the operator already granted Claude asked again on pi.
//
// A part is spelled as a rule matches it: quotes and escapes removed, a glob
// kept as written. Anything a rule cannot read that way asks: a word the shell
// would expand, a heredoc, a redirect to a file; and after a `cd`, a program
// named by a relative path asks, since the rule allowing it was written for
// another directory's copy.
//
// One command on its own is still matched as the agent wrote it, so a rule
// covering exactly that line keeps deciding it.

// allowsEveryPart reports whether allows covers every command a shell call
// runs. Each part is handed over with the directory it runs in, and inside says
// that directory is still inside the call's own: a cd within it rebases the
// parts after it, and a cd out of it means no caller can treat them as local.
func allowsEveryPart(call grant.Call, allows func(part grant.Call, inside bool) bool) bool {
	if call.Tool != "Bash" {
		return allows(call, true)
	}
	parts, compound, ask := commandParts(call)
	if ask {
		return false
	}
	if !compound {
		return allows(call, true)
	}
	dir, inside := call.Cwd, true
	for _, part := range parts {
		if target, ok := onlyChangesDirectory(part); ok {
			if next, ok := insideDir(call.Cwd, dir, target); ok {
				dir = next
			} else {
				inside = false
			}
			continue
		}
		if inside {
			part.Cwd = dir
			if relativeProgram(part) {
				return false
			}
		}
		if !allows(part, inside) {
			return false
		}
	}
	return len(parts) != 0
}

// insideDir is the directory a cd part moves to, when it stays inside root. A
// directory it cannot read for certain is not inside, and the shell expands a
// leading ~ that filepath leaves as a name.
func insideDir(root, dir, target string) (string, bool) {
	if strings.HasPrefix(target, "~") {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	if !within(root, target) {
		return "", false
	}
	return filepath.Clean(target), true
}

// commandParts is every simple command a shell call runs, each as a call of its
// own, with compound reporting the line runs more than one. ask reports a line
// no rule can read part by part, which is every line that is not only simple
// commands joined by &&, ||, ; or |, and any line carrying something a rule
// cannot see through.
func commandParts(call grant.Call) (parts []grant.Call, compound, ask bool) {
	command, _ := call.Input["command"].(string)
	if command == "" || strings.ContainsRune(command, 0) {
		return nil, false, true
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return nil, false, true
	}
	var lines []string
	for _, stmt := range file.Stmts {
		if !simpleCommands(stmt, &lines) {
			return nil, false, true
		}
	}
	parts = make([]grant.Call, 0, len(lines))
	for _, line := range lines {
		// A part keeps everything else the call carries -- a sandbox bypass,
		// which no rule speaks for -- and changes only what it runs.
		input := make(map[string]any, len(call.Input))
		for key, value := range call.Input {
			input[key] = value
		}
		input["command"] = line
		parts = append(parts, grant.Call{
			Tool:     call.Tool,
			Input:    input,
			Cwd:      call.Cwd,
			Home:     call.Home,
			RuleBase: call.RuleBase,
		})
	}
	return parts, len(lines) > 1, false
}

// simpleCommands adds the simple commands stmt runs to out, reporting false for
// a statement that is more than plain commands: a background job, a coprocess, a
// subshell, or anything else a rule could not read.
func simpleCommands(stmt *syntax.Stmt, out *[]string) bool {
	if stmt.Background || stmt.Coprocess || stmt.Negated {
		return false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return simpleCommands(cmd.X, out) && simpleCommands(cmd.Y, out)
		}
		return false
	case *syntax.CallExpr:
		words := make([]string, 0, len(cmd.Assigns)+len(cmd.Args))
		for _, assign := range cmd.Assigns {
			word, ok := ruleWord(assign.Value, false)
			if !ok || assign.Name == nil {
				return false
			}
			words = append(words, assign.Name.Value+"="+word)
		}
		for i, arg := range cmd.Args {
			// The command's own word is resolved against PATH, and a glob or an
			// escape in it could name another program than the one a rule
			// spells, so only its literal spelling is read.
			word, ok := ruleWord(arg, i != 0)
			if !ok {
				return false
			}
			words = append(words, word)
		}
		if len(cmd.Args) == 0 {
			return false
		}
		// A redirect is checked and then left off the part: no rule speaks for
		// one, and the ones kept here write nothing a rule would have to name.
		if _, ok := redirectText(stmt.Redirs); !ok {
			return false
		}
		*out = append(*out, strings.Join(words, " "))
		return true
	}
	return false
}

// ruleWord spells one word as a rule matches it: quotes and escapes removed, and
// globs kept, since a glob in an argument only picks among files the command was
// pointed at. expanded says the word may carry them; a negative glob class, a
// parameter or a substitution never is.
func ruleWord(word *syntax.Word, expanded bool) (string, bool) {
	if word == nil {
		return "", true
	}
	var out strings.Builder
	if !ruleWordParts(&out, word.Parts, expanded) {
		return "", false
	}
	return out.String(), true
}

func ruleWordParts(out *strings.Builder, parts []syntax.WordPart, expanded bool) bool {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			if !expanded && strings.ContainsAny(part.Value, `*?[]{}\`) {
				return false
			}
			out.WriteString(spellLiteral(part.Value))
		case *syntax.SglQuoted:
			if part.Dollar {
				return false
			}
			out.WriteString(part.Value)
		case *syntax.DblQuoted:
			if part.Dollar || !ruleWordParts(out, part.Parts, true) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// spellLiteral is a word's text as a rule reads it: an escape the shell would
// have removed is dropped, and a character that would otherwise look like a
// separator stays escaped, since the shell runs one command whatever it sits
// between.
func spellLiteral(value string) string {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		char := value[i]
		if char == '\\' && i+1 < len(value) {
			i++
			char = value[i]
		}
		if strings.ContainsRune(grant.CommandMeta, rune(char)) {
			out.WriteByte('\\')
		}
		out.WriteByte(char)
	}
	return out.String()
}

// redirectText spells the redirects a rule can read: one that writes nowhere but
// /dev/null, or that duplicates a file descriptor the command already has. Any
// other redirect writes a file, which no rule speaks for.
func redirectText(redirs []*syntax.Redirect) (string, bool) {
	var out strings.Builder
	for _, redir := range redirs {
		op := ""
		switch redir.Op {
		case syntax.RdrOut:
			op = ">"
		case syntax.AppOut:
			op = ">>"
		case syntax.RdrIn:
			op = "<"
		case syntax.DplOut:
			op = ">&"
		case syntax.DplIn:
			op = "<&"
		case syntax.ClbOut:
			op = ">|"
		default:
			return "", false
		}
		word, ok := ruleWord(redir.Word, false)
		if !ok || !readableRedirect(op, word) {
			return "", false
		}
		if out.Len() != 0 {
			out.WriteString(" ")
		}
		if redir.N != nil {
			out.WriteString(redir.N.Value)
		}
		out.WriteString(op)
		out.WriteString(word)
	}
	return out.String(), true
}

// readableRedirect reports whether a redirect writes nothing a rule would need
// to name: /dev/null, or a file descriptor that already exists.
func readableRedirect(op, target string) bool {
	switch op {
	case ">&", "<&":
		return target != "" && !strings.HasPrefix(target, "-") && strings.Trim(target, "0123456789") == ""
	}
	return target == "/dev/null"
}

// onlyChangesDirectory reports the directory a cd part moves to. It writes
// nothing, and every part after it still has to be covered by a rule.
func onlyChangesDirectory(part grant.Call) (string, bool) {
	command, _ := part.Input["command"].(string)
	words := strings.Fields(command)
	switch {
	case len(words) == 2:
		if words[0] == "cd" && !strings.HasPrefix(words[1], "-") {
			return words[1], true
		}
	case len(words) == 3:
		if words[0] == "cd" && words[1] == "--" {
			return words[2], true
		}
	}
	return "", false
}

// relativeProgram reports whether a part names its program by a relative path,
// which the directory a cd set decides: the rule allowing it may have been
// written for another directory's copy.
func relativeProgram(part grant.Call) bool {
	command, _ := part.Input["command"].(string)
	words := strings.Fields(command)
	for len(words) != 0 && strings.Contains(words[0], "=") {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	return strings.Contains(words[0], "/") && !filepath.IsAbs(words[0])
}
