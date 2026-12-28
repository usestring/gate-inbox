package grant

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Grants on a session Gate Inbox did not launch.
//
// A launched session reads its grants from the settings file on its command
// line. A session adopted from outside the board loaded no such file, and
// Claude Code reads settings only as a session starts, so what reaches it
// live is what its PreToolUse hook can say: allow one call. Live is the line
// between what that covers and what waits for a resume, and Allows is the
// check the hook runs on each call.
//
// Allows is deliberately narrower than Claude Code's own matching. A call it
// does not let through is not refused; it goes to the session's own
// permission flow, exactly as it would have without the grant. So every case
// it cannot read for certain -- a compound shell command, a path rule written
// relative to a settings file, a tool whose rule syntax it does not know --
// falls through to asking.

// Call is one tool call as a PreToolUse hook payload carries it.
type Call struct {
	Tool  string
	Input map[string]any
	// Cwd is the session's working directory, and Home the user's.
	Cwd, Home string
	// OwnHosts are the machines the user named as their own. Rules ignore
	// them; the pi gate's danger list reads them for ssh.
	OwnHosts []string
	// RuleBase is where a rule written as /path is read from: the root of
	// the settings file the rule came from. A grant has none, so such a rule
	// matches nothing.
	RuleBase string
	// Parsed is set on one command Parts read out of a shell line. A Bash
	// rule then matches it by what it runs (argv.go) instead of by its text.
	// Cwd is then the directory it runs in, "" when that is not known, and
	// Session the session's own directory, which a rule's relative path is
	// read from.
	Parsed  *Simple
	Session string
}

// fileTools are the tools each file rule covers, as Claude Code applies them:
// a Read rule to every tool that reads, an Edit rule to every tool that
// edits.
var fileTools = map[string][]string{
	"Read":         {"Read", "Grep", "Glob", "LS", "NotebookRead"},
	"Edit":         {"Edit", "MultiEdit", "Write", "NotebookEdit"},
	"Write":        {"Write"},
	"MultiEdit":    {"MultiEdit"},
	"NotebookEdit": {"NotebookEdit"},
}

// searchTools take a directory and read what is under it.
var searchTools = []string{"Grep", "Glob", "LS"}

// Live splits what g does for an adopted session: live is what its hook
// applies from the next tool call, resume what only a resume on the board
// brings, each "" when there is none.
func Live(g Grant) (live, resume string) {
	g = Normalise(g)
	switch g.Kind {
	case KindRule:
		if liveRule(g.Value) {
			return Describe(g), ""
		}
		return "", fmt.Sprintf("the permission rule %s, which a hook cannot apply (Gate Inbox applies Bash, "+
			"file and WebFetch rules live, and file rules only with an absolute, home or working-directory path)", g.Value)
	case KindUnsandboxed:
		return fmt.Sprintf("running commands that start with %q without asking (the rule %s), including when "+
				"the session asks to run one outside the sandbox", g.Value, Rules(g)[0]),
			fmt.Sprintf("the sandbox exclusion that runs %q outside the sandbox on its own", g.Value)
	case KindDomain:
		return "", Describe(g)
	case KindSoft:
		return Describe(g), ""
	}
	return "", Describe(g)
}

// Allows reports whether g lets call through without asking. Only rule and
// unsandboxed-command grants allow anything; a rule grant never allows a
// shell command the session asked to run outside the sandbox, which only an
// unsandboxed-command grant was approved for.
func Allows(g Grant, call Call) bool {
	g = Normalise(g)
	if Check(g) != nil {
		return false
	}
	switch g.Kind {
	case KindRule:
		if outsideSandbox(call) {
			return false
		}
		return ruleAllows(g.Value, call)
	case KindUnsandboxed:
		return ruleAllowsMode(Rules(g)[0], call, true)
	}
	return false
}

func outsideSandbox(call Call) bool {
	bypass, _ := call.Input["dangerouslyDisableSandbox"].(bool)
	return bypass
}

// splitRule is a rule's tool and the pattern between its parentheses.
func splitRule(rule string) (tool, pattern string, ok bool) {
	rule = strings.TrimSpace(rule)
	open := strings.Index(rule, "(")
	if open <= 0 || !strings.HasSuffix(rule, ")") {
		return "", "", false
	}
	return rule[:open], strings.TrimSpace(rule[open+1 : len(rule)-1]), true
}

// liveRule reports whether Allows can read rule at all.
func liveRule(rule string) bool {
	tool, pattern, ok := splitRule(rule)
	if !ok {
		return false
	}
	switch {
	case tool == "Bash":
		return true
	case tool == "WebFetch":
		return strings.HasPrefix(pattern, "domain:")
	case fileTools[tool] != nil:
		return !singleSlash(pattern)
	}
	return false
}

// singleSlash is a path pattern Claude Code reads relative to the settings
// file it sits in, which an adopted session never loaded.
func singleSlash(pattern string) bool {
	return strings.HasPrefix(pattern, "/") && !strings.HasPrefix(pattern, "//")
}

func ruleAllows(rule string, call Call) bool {
	return ruleAllowsMode(rule, call, false)
}

// ruleAllowsMode is ruleAllows, with strict matching a command Parts read only
// as written: no wrapper peeled and no assignment dropped.
func ruleAllowsMode(rule string, call Call, strict bool) bool {
	tool, pattern, ok := splitRule(rule)
	if !ok || pattern == "" {
		return false
	}
	switch {
	case tool == "Bash" && call.Parsed != nil:
		return call.Tool == "Bash" && argvAllows(pattern, call, strict)
	case tool == "Bash":
		command, _ := call.Input["command"].(string)
		return call.Tool == "Bash" && commandAllowed(pattern, command)
	case tool == "WebFetch":
		host, ok := strings.CutPrefix(pattern, "domain:")
		raw, _ := call.Input["url"].(string)
		u, err := url.Parse(raw)
		return ok && call.Tool == "WebFetch" && err == nil && u.Hostname() != "" &&
			strings.EqualFold(u.Hostname(), strings.TrimSpace(host))
	case slices.Contains(fileTools[tool], call.Tool):
		return pathAllowed(pattern, call)
	}
	return false
}

// commandAllowed matches one shell command against a Bash rule's pattern:
// "prefix:*" for the prefix as a whole word, a pattern with * for anything in
// its place, and anything else for the exact command. A command that is more
// than one command -- a separator, a pipe, a substitution, a redirect, a
// second line -- matches nothing, since a prefix would otherwise allow
// whatever is chained after it.
func commandAllowed(pattern, command string) bool {
	command = strings.TrimSpace(command)
	if command == "" || HasMeta(command) {
		return false
	}
	return commandMatches(pattern, command)
}

// HasMeta reports a separator, pipe, substitution or redirect left in command's
// own text. An escaped one does not count: the shell removes the backslash and
// still runs one command, so a rule covering what comes before it covers the
// whole line.
//
// A parenthesis counts too: bash opens a subshell with one, and zsh runs a
// command for =(...) and for a glob qualifier such as *(e:...:). A comment
// is read as the shell reads it, to the end of its line with no escapes, so a
// backslash before its newline does not join the next line to it. A # starts
// a comment only where the shell starts a word: unquoted, after an unescaped
// blank or at the start.
//
// Quotes are read as bash and zsh read them. Inside single quotes everything
// is text. Inside double quotes only $ and a backquote still substitute, so a
// parenthesis or separator there is text. A line break counts wherever it
// is, and a quote left open counts, since the scan cannot be sure what the
// shell makes of either.
func HasMeta(command string) bool {
	var quote byte
	blank := true
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '\n' || c == '\r':
			return true
		case quote != 0 && c == quote:
			quote = 0
		case quote == '\'':
		case c == '\\':
			i++
		case quote == '"':
			if c == '$' || c == '`' {
				return true
			}
		case c == '#' && blank:
			return strings.ContainsAny(command[i:], "\n\r")
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == ')' || strings.ContainsRune(CommandMeta, rune(c)):
			return true
		}
		blank = quote == 0 && (c == ' ' || c == '\t')
	}
	return quote != 0
}

// commandMatches matches one command, already trimmed, against a Bash rule's
// pattern, with no regard for what else the command carries.
func commandMatches(pattern, command string) bool {
	if prefix, ok := strings.CutSuffix(pattern, ":*"); ok {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || !strings.HasPrefix(command, prefix) {
			return false
		}
		if len(command) == len(prefix) || command[len(prefix)] == ' ' {
			return true
		}
		last := prefix[len(prefix)-1]
		return !(last >= 'a' && last <= 'z' || last >= 'A' && last <= 'Z' || last >= '0' && last <= '9' || last == '_' || last == '-')
	}
	if strings.Contains(pattern, "*") {
		re := starRegexp(pattern)
		return re != nil && re.MatchString(command)
	}
	return command == pattern
}

var (
	starRegexpsMu sync.Mutex
	starRegexps   = map[string]*regexp.Regexp{}
)

// starRegexp is a pattern with * compiled to a regexp. A deny rule is matched
// against many spellings of each call, so each pattern is compiled once.
//
// A pattern whose one * ends it after a space also matches the command with
// nothing in that place, as Claude Code reads it and as internal/pigate reads
// an excludedCommands entry: Bash(ls *) covers ls, but not lsof.
func starRegexp(pattern string) *regexp.Regexp {
	starRegexpsMu.Lock()
	defer starRegexpsMu.Unlock()
	if re, ok := starRegexps[pattern]; ok {
		return re
	}
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	expr := strings.Join(parts, ".*")
	if prefix, ok := strings.CutSuffix(parts[0], " "); ok && len(parts) == 2 && parts[1] == "" {
		expr = prefix + "( .*)?"
	}
	re, err := regexp.Compile("^" + expr + "$")
	if err != nil {
		re = nil
	}
	if len(starRegexps) >= 4096 {
		clear(starRegexps)
	}
	starRegexps[pattern] = re
	return re
}

// pathAllowed matches the path a file tool is given against an allow rule's
// path pattern. The path and the file it resolves to must both match, so a
// link inside an allowed directory does not reach a file outside it. A search
// tool is matched as reaching everything under the directory it is given, so a
// rule covering only some of it covers none.
func pathAllowed(pattern string, call Call) bool {
	return pathMatches(pattern, call, false)
}

// pathDenied matches the path a file tool is given against a deny or ask
// rule's path pattern, as Claude Code does: the rule applies when either the
// path or the file it resolves to matches, and a rule written through a
// symlinked directory applies at the directory's real location too. So a rule
// for a file under /tmp, a link on macOS, also covers the file where /tmp
// points, and a link to a denied file is denied.
func pathDenied(pattern string, call Call) bool {
	return pathMatches(pattern, call, true)
}

func pathMatches(pattern string, call Call, deny bool) bool {
	root, ok := resolvePattern(pattern, call)
	if !ok {
		return false
	}
	re, err := globRegexp(root)
	if err != nil {
		return false
	}
	res := []*regexp.Regexp{re}
	// The rule's own directory read through its links is where the files it
	// names really are.
	if real, ok := physicalGlob(root); ok && real != root {
		if re, err := globRegexp(real); err == nil {
			res = append(res, re)
		}
	}
	target := ""
	for _, field := range []string{"file_path", "notebook_path", "path"} {
		if v, _ := call.Input[field].(string); v != "" {
			target = v
			break
		}
	}
	search := slices.Contains(searchTools, call.Tool)
	if target == "" {
		if !search {
			return false
		}
		target = call.Cwd
	}
	// A Glob reaching outside its directory is too wide to allow, but still
	// searches the directory a deny rule names.
	if search && !deny {
		if glob, _ := call.Input["pattern"].(string); call.Tool == "Glob" && (filepath.IsAbs(glob) || strings.Contains(glob, "..")) {
			return false
		}
	}
	path, ok := resolvePath(target, call)
	if !ok {
		return false
	}
	candidates := []string{path}
	if deny {
		// A file not written yet is reached through the directories that are.
		if resolved, ok := physical(path); ok && resolved != path {
			candidates = append(candidates, resolved)
		}
	} else if resolved, ok := physical(path); ok && resolved != path {
		// The same read for an allow: a file not written yet through a
		// linked directory lands wherever that link points.
		candidates = append(candidates, resolved)
	}
	matches := func(c string, res []*regexp.Regexp) bool {
		if search {
			c = filepath.Join(c, "\x01", "\x01")
		}
		return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(c) })
	}
	if deny {
		return slices.ContainsFunc(candidates, func(c string) bool { return matches(c, res) })
	}
	// An allow needs the path as written to match the rule as written, and the
	// file it reaches to match the rule at either spelling.
	if !matches(candidates[0], res[:1]) {
		return false
	}
	for _, c := range candidates[1:] {
		if !matches(c, res) {
			return false
		}
	}
	return true
}

// physicalGlob is an absolute path pattern with the directories before its
// first wildcard read through every symlink, as physical reads a path.
func physicalGlob(pattern string) (string, bool) {
	star := strings.IndexAny(pattern, "*?")
	if star < 0 {
		return physical(pattern)
	}
	cut := strings.LastIndex(pattern[:star], "/")
	if cut < 0 {
		return "", false
	}
	dir := pattern[:cut]
	if dir == "" {
		dir = "/"
	}
	p, ok := physical(dir)
	if !ok || strings.ContainsAny(p, "*?") {
		return "", false
	}
	return strings.TrimSuffix(p, "/") + pattern[cut:], true
}

// resolvePattern makes a rule's path pattern absolute the way Claude Code
// reads it: //path from the root, ~/path from the home directory, and a bare
// or ./ path from the working directory.
func resolvePattern(pattern string, call Call) (string, bool) {
	switch {
	case strings.HasPrefix(pattern, "//"):
		return "/" + strings.TrimLeft(pattern, "/"), true
	case singleSlash(pattern):
		if call.RuleBase == "" || !filepath.IsAbs(call.RuleBase) {
			return "", false
		}
		return filepath.Clean(call.RuleBase) + pattern, true
	case strings.HasPrefix(pattern, "~/"):
		if call.Home == "" {
			return "", false
		}
		return call.Home + "/" + pattern[2:], true
	case strings.HasPrefix(pattern, "~"):
		return "", false
	}
	if call.Cwd == "" || !filepath.IsAbs(call.Cwd) {
		return "", false
	}
	return filepath.Clean(call.Cwd) + "/" + strings.TrimPrefix(pattern, "./"), true
}

func resolvePath(path string, call Call) (string, bool) {
	if strings.HasPrefix(path, "~/") {
		if call.Home == "" {
			return "", false
		}
		path = filepath.Join(call.Home, path[2:])
	}
	if !filepath.IsAbs(path) {
		if call.Cwd == "" || !filepath.IsAbs(call.Cwd) {
			return "", false
		}
		path = filepath.Join(call.Cwd, path)
	}
	return filepath.Clean(path), true
}

// globRegexp reads an absolute path pattern: ** for any run of directories, *
// and ? within one name. A pattern with no wildcard names a file or a
// directory and everything under it.
func globRegexp(pattern string) (*regexp.Regexp, error) {
	if strings.Contains(pattern, "/../") || strings.HasSuffix(pattern, "/..") {
		return nil, fmt.Errorf("grant: %q climbs out of its directory", pattern)
	}
	if !strings.ContainsAny(pattern, "*?") {
		pattern = strings.TrimSuffix(pattern, "/")
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '*' && strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case c == '*' && strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if !strings.ContainsAny(pattern, "*?") {
		b.WriteString("(?:/.*)?")
	} else if strings.HasSuffix(pattern, "/") {
		b.WriteString(".*")
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
