package pigate

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// Claude Code runs a shell command outside its sandbox by itself when every
// command on the line matches an entry in sandbox.excludedCommands, and its
// allow rules still decide whether that command asks. A pi session's command
// the model asked to run outside the sandbox is read the same way: when the
// operator's settings exclude every command on it, the grants, dialog
// approvals and allow rules that would settle it inside the sandbox settle it
// outside too (Decide).
//
// An entry is matched as Claude Code matches it: "gh pr view:*" is that
// command alone or followed by arguments; an entry with an unescaped * is a
// pattern, in which a trailing " *" also matches no arguments; and any other
// entry is the whole command, so a bare "gh pr view" covers only that command
// with no arguments. A command Claude Code never treats as excluded is not
// excluded here either: one behind a wrapper that runs another program
// (env, timeout, xargs, sudo, a shell), a cd, an assignment before the
// program, a program named in quotes or by expansion, or an option that points
// the program at other code or another server.
//
// tmux is never excluded here, whatever the settings say. A tmux server runs
// commands outside every sandbox, so a line that mentions tmux anywhere (as
// the program, or handed to another one), or holds a glob or brace expansion
// that could name a tmux socket directory, stays with the danger list and the
// classifier.

// unexcludable are programs no entry excludes: each runs another program it is
// handed, changes the directory the rest of the line runs in, or, for tmux,
// reaches a server outside every sandbox.
var unexcludable = map[string]bool{
	"timeout": true, "time": true, "nice": true, "stdbuf": true, "nohup": true, "noglob": true,
	"nocorrect": true, "env": true, "builtin": true, "command": true, "exec": true, "eval": true,
	"source": true, ".": true, "xargs": true, "sed": true, "sudo": true, "doas": true, "su": true,
	"runuser": true, "pkexec": true, "chroot": true, "busybox": true, "toybox": true,
	"cd": true, "chdir": true, "pushd": true, "popd": true,
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true, "csh": true,
	"tcsh": true, "mksh": true, "fish": true,
	"watch": true, "setsid": true, "ionice": true, "taskset": true, "chrt": true, "flock": true,
	"script": true, "unbuffer": true,
	"tmux": true,
}

// programAliases are other names the same programs install under: GNU
// coreutils' g-prefixed names on macOS, and Debian's nodejs.
var programAliases = map[string]string{"gsed": "sed", "genv": "env", "gtimeout": "timeout", "gxargs": "xargs", "nodejs": "node"}

// riskyOptions are the options that point a program at code to run, a
// configuration to load or a server to talk to. A long option is refused under
// any abbreviation git or getopt would accept, and a short one anywhere in a
// bundle of short options.
var riskyOptions = map[string]struct{ long, short []string }{
	"git": {
		long: []string{"--extcmd", "--config-env", "--exec-path", "--upload-pack", "--output", "--unsafe-paths",
			"--directory", "--separate-git-dir", "--open-files-in-pager", "--httpd", "--receive-pack", "--access-hook",
			"--exec", "--git-dir", "--work-tree", "--config", "--template", "--ext-diff", "--textconv"},
		short: []string{"c", "C", "u", "O"},
	},
	"kubectl": {long: []string{"--kubeconfig", "--server", "--insecure-skip-tls-verify"}, short: []string{"s"}},
	"docker":  {long: []string{"--host", "--config", "--context"}, short: []string{"H"}},
	"aws":     {long: []string{"--profile", "--endpoint-url"}},
	"node":    {long: []string{"--eval", "--print", "--require", "--import"}, short: []string{"e", "p", "r"}},
	"python":  {long: []string{"--command"}, short: []string{"c"}},
	"perl":    {short: []string{"e", "E"}},
	"ruby":    {short: []string{"e", "r"}},
	"php":     {short: []string{"r"}},
}

// excludedFrom names the settings files whose sandbox.excludedCommands cover
// every command a shell call runs, and reports whether they do.
func excludedFrom(call grant.Call, rules []Rules) (string, bool) {
	if call.Tool != "Bash" {
		return "", false
	}
	command, _ := call.Input["command"].(string)
	if !plainPrograms(command) {
		return "", false
	}
	parts, _, ask := commandParts(call)
	if ask || len(parts) == 0 {
		return "", false
	}
	var from []string
	for _, part := range parts {
		line, _ := part.Input["command"].(string)
		if !excludable(strings.Fields(line)) {
			return "", false
		}
		label, ok := excludingSource(line, rules)
		if !ok {
			return "", false
		}
		if !slices.Contains(from, label) {
			from = append(from, label)
		}
	}
	return strings.Join(from, " and "), true
}

// plainPrograms reports whether every command on a line names its program as
// one unquoted word, with nothing assigned before it, as the only commands
// Claude Code will treat as excluded.
func plainPrograms(command string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	plain := true
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || !plain {
			return plain
		}
		if len(call.Assigns) != 0 || len(call.Args) == 0 || len(call.Args[0].Parts) != 1 {
			plain = false
			return false
		}
		_, plain = call.Args[0].Parts[0].(*syntax.Lit)
		return plain
	})
	return plain
}

// excludable reports whether one command, as its words, is one an entry may
// exclude at all.
func excludable(words []string) bool {
	if len(words) == 0 || strings.HasPrefix(words[0], "-") {
		return false
	}
	program := programName(words[0])
	if unexcludable[program] {
		return false
	}
	if slices.ContainsFunc(words, reachesTmux) {
		return false
	}
	risky := riskyOptions[program]
	for _, word := range words[1:] {
		if riskyOption(word, risky.long, risky.short) {
			return false
		}
	}
	return true
}

// programName is the program a command's first word runs, spelled as the
// lists above name it: no directory, lower case, no .exe, the GNU alias
// resolved and a trailing version dropped (python3.12 is python).
func programName(word string) string {
	name := strings.ToLower(filepath.Base(word))
	name = strings.TrimSuffix(name, ".exe")
	if alias, ok := programAliases[name]; ok {
		name = alias
	}
	if trimmed := strings.TrimRight(name, "0123456789."); trimmed != "" {
		name = trimmed
	}
	return name
}

// reachesTmux reports whether a word names tmux, which also covers the tmux-<uid>
// socket directory wherever TMUX_TMPDIR put it, or has a path part the shell
// could expand into that directory: a glob that matches its name, or a brace
// expansion. The match ignores case, as macOS paths do.
func reachesTmux(word string) bool {
	if strings.Contains(strings.ToLower(word), "tmux") {
		return true
	}
	socketDir := "tmux-" + strconv.Itoa(os.Getuid())
	return slices.ContainsFunc(strings.Split(word, "/"), func(part string) bool {
		if _, value, found := strings.Cut(part, "="); found {
			part = value
		}
		if strings.Contains(part, "{") && (strings.Contains(part, ",") || strings.Contains(part, "..")) {
			return true
		}
		matched, err := filepath.Match(strings.ToLower(part), socketDir)
		return matched || err != nil
	})
}

// riskyOption reports whether word is one of long, under any abbreviation or
// with a suffix, or a bundle of short options holding one of short.
func riskyOption(word string, long, short []string) bool {
	if option, _, _ := strings.Cut(word, "="); strings.HasPrefix(option, "--") {
		if len(option) <= 2 {
			return false
		}
		return slices.ContainsFunc(long, func(flag string) bool {
			return strings.HasPrefix(flag, option) || strings.HasPrefix(option, flag)
		})
	}
	if !strings.HasPrefix(word, "-") {
		return false
	}
	return slices.ContainsFunc(short, func(flag string) bool {
		return strings.Contains(word[1:], flag)
	})
}

// excludingSource is the label of the first settings file with an entry that
// covers command.
func excludingSource(command string, rules []Rules) (string, bool) {
	for _, r := range rules {
		for _, entry := range r.Excluded {
			if excludedEntryMatches(entry, command) {
				return r.Source.Label, true
			}
		}
	}
	return "", false
}

// excludedEntryMatches reports whether one sandbox.excludedCommands entry
// covers command, read as Claude Code reads an entry.
func excludedEntryMatches(entry, command string) bool {
	entry, command = strings.TrimSpace(entry), strings.TrimSpace(command)
	if entry == "" {
		return false
	}
	if prefix, ok := strings.CutSuffix(entry, ":*"); ok && prefix != "" {
		return command == prefix || strings.HasPrefix(command, prefix+" ")
	}
	if !unescapedStar(entry) {
		return command == entry
	}
	return entryPattern(entry).MatchString(strings.Join(strings.Fields(command), " "))
}

// unescapedStar reports whether entry has a * not escaped by a backslash.
func unescapedStar(entry string) bool {
	for i := 0; i < len(entry); i++ {
		switch entry[i] {
		case '\\':
			i++
		case '*':
			return true
		}
	}
	return false
}

// entryPattern is a wildcard entry as a regular expression: * is any text, \*
// a star and \\ a backslash, and an entry whose one star ends it after a space
// also matches the command with nothing in that place.
func entryPattern(entry string) *regexp.Regexp {
	entry = strings.Join(strings.Fields(entry), " ")
	var out strings.Builder
	stars := 0
	for i := 0; i < len(entry); i++ {
		switch {
		case entry[i] == '\\' && i+1 < len(entry) && (entry[i+1] == '*' || entry[i+1] == '\\'):
			i++
			out.WriteString(regexp.QuoteMeta(entry[i : i+1]))
		case entry[i] == '*':
			stars++
			out.WriteString(".*")
		default:
			out.WriteString(regexp.QuoteMeta(entry[i : i+1]))
		}
	}
	pattern := out.String()
	if stars == 1 && strings.HasSuffix(pattern, " .*") {
		pattern = strings.TrimSuffix(pattern, " .*") + "( .*)?"
	}
	return regexp.MustCompile("(?s)^" + pattern + "$")
}
