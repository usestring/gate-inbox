package pigate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// A pi session's shell command is read part by part, the way Claude Code reads
// a compound command: every command the line runs has to be allowed, and a
// `cd` before them needs no rule of its own. Without that, no settings rule
// could allow the shape every pi session writes -- `cd <dir> && sed ...` -- so
// a rule the operator already granted Claude asked again on pi.
//
// grant.Parts reads the line with a shell parser and follows each cd, so every
// command is matched by what it runs from the directories it may run in: a
// script named by a relative path is the file in that directory, and a rule
// written for the session's own copy does not cover another's (grant/argv.go).
// Anything the reader cannot follow asks: a word the shell would expand, a
// heredoc whose body it would expand, a subshell, a background job.
//
// A redirect is the one thing a rule never names, so each is judged here:
// /dev/null and a copy of a descriptor the command already has are harmless,
// a write into the temp directory is allowed when it lands on a plain file
// that no dotfile or other link can make somewhere else, and anything else
// asks. A command with any write, or with a heredoc, is never on the read-only
// fast path, only covered by a rule.

// allowsEveryPart reports whether allows covers every command a shell call
// runs. Each part is handed over once for each directory it may run in, and
// inside says that directory is inside the call's own and the part writes
// nothing and reads no heredoc, so a caller may treat it as a local read.
func allowsEveryPart(call grant.Call, allows func(part grant.Call, inside bool) bool) bool {
	if call.Tool != "Bash" {
		return allows(call, true)
	}
	parts, ok := grant.Parts(call)
	if !ok {
		return false
	}
	temp := realTempRoots()
	for _, part := range parts {
		s := part.Parsed
		quiet := true
		for _, r := range s.Redirects {
			harmless, ok := redirectAllowed(r, s.Dirs, call.Cwd, temp)
			if !ok {
				return false
			}
			quiet = quiet && harmless
		}
		// A cd needs no rule of its own, but the shell still opens what it
		// redirects to, so that is checked first.
		if s.Cd && len(parts) > 1 {
			continue
		}
		dirs := s.Dirs
		if dirs == nil {
			dirs = []string{""}
		}
		for _, dir := range dirs {
			p := part
			p.Cwd = dir
			inside := dir != "" && quiet && !s.Stdin && filepath.IsAbs(call.Cwd) && within(call.Cwd, dir)
			if !allows(p, inside) {
				return false
			}
		}
	}
	return len(parts) != 0
}

// redirectAllowed judges one redirect on a command run from dirs: harmless
// for one that writes nothing, and ok for one a rule covering the command may
// leave unnamed.
func redirectAllowed(r grant.Redirect, dirs []string, session string, temp []string) (harmless, ok bool) {
	t := r.Target
	digits := t.Literal && t.Value != "" && strings.Trim(t.Value, "0123456789") == ""
	switch {
	case t.Literal && !t.Home && t.Value == "/dev/null":
		return true, true
	case r.Op == ">&" || r.Op == "<&":
		if digits {
			return true, true
		}
		if r.Op == "<&" || t.Value == "-" || strings.HasSuffix(t.Value, "-") {
			// closing a descriptor, or moving one, is left to asking
			return false, false
		}
		// >& with a file is &>, a write
		return false, writable(t, dirs, temp)
	case r.Op == "<":
		return false, readable(t, dirs, session, temp)
	}
	return false, writable(t, dirs, temp)
}

// writable reports whether a write lands, from every directory the command
// may run in, on a plain file in the temp directory: one no dot in its path
// hides, and that no symlink or second hard link makes another file.
func writable(t grant.Word, dirs, temp []string) bool {
	paths, ok := targetPaths(t, dirs)
	if !ok {
		return false
	}
	for _, path := range paths {
		real, ok := writeTarget(path)
		if !ok || !underPlain(real, temp) {
			return false
		}
	}
	return true
}

// readable reports whether a read from a file lands on a plain file in the
// temp directory or the session's own, and is not one the danger list keeps
// for itself.
func readable(t grant.Word, dirs []string, session string, temp []string) bool {
	paths, ok := targetPaths(t, dirs)
	if !ok {
		return false
	}
	roots := slices.Clone(temp)
	if filepath.IsAbs(session) {
		if real, err := filepath.EvalSymlinks(session); err == nil {
			roots = append(roots, real)
		}
	}
	for _, path := range paths {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || !plainFile(real) || !underPlain(real, roots) ||
			secretPath(grant.Call{Cwd: session}, real) {
			return false
		}
	}
	return true
}

// targetPaths are the absolute paths a redirect's target names from each of
// dirs. A target the shell expands, or one under the home directory, has
// none.
func targetPaths(t grant.Word, dirs []string) ([]string, bool) {
	if !t.Literal || t.Home || t.Value == "" {
		return nil, false
	}
	if filepath.IsAbs(t.Value) {
		return []string{t.Value}, true
	}
	if dirs == nil {
		return nil, false
	}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		out = append(out, filepath.Join(dir, t.Value))
	}
	return out, true
}

// writeTarget is the file a write to path lands on, read through every link:
// a file that exists must be a plain file with one name, and one that does
// not is created in its parent directory as resolved.
func writeTarget(path string) (string, bool) {
	if _, err := os.Lstat(path); err == nil {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || !plainFile(real) {
			return "", false
		}
		return real, true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	base := filepath.Base(path)
	if base == "" || base == "." || base == ".." || base == "/" || strings.HasSuffix(path, "/") {
		return "", false
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", false
	}
	return filepath.Join(parent, base), true
}

// plainFile reports a regular file with no second hard link, which a write
// could otherwise reach under another name.
func plainFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}

// underPlain reports a resolved path strictly under one of roots, with no part
// of it below the root starting with a dot.
func underPlain(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
			continue
		}
		if !slices.ContainsFunc(strings.Split(rel, "/"), func(p string) bool { return strings.HasPrefix(p, ".") }) {
			return true
		}
	}
	return false
}

// realTempRoots are the temp directories as the kernel names them.
func realTempRoots() []string {
	var out []string
	for _, dir := range tempRoots() {
		if !filepath.IsAbs(dir) {
			continue
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil && !slices.Contains(out, real) {
			out = append(out, real)
		}
	}
	return out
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
