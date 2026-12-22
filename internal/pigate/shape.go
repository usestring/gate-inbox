package pigate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// Shape is a call's pattern for the Pi gate proposals trial (package
// piproposals): what blocks are counted by, so that `rm -rf build
// node_modules` and `rm -rf dist coverage` count as one thing the gate keeps
// blocking. A shell command keeps its program, the subcommands of a tool that
// has them, its flags sorted, and a class for every other word (<build>,
// <tmp>, <home>, <url>, ...); a file tool keeps its tool and a class for the
// path. It only groups blocks: no decision is ever made from a shape.
func Shape(call grant.Call) string {
	switch call.Tool {
	case "Bash":
		command, _ := call.Input["command"].(string)
		return "Bash " + shapeCommand(call, command)
	case "Write", "Edit", "Read", "NotebookEdit":
		path := toolPath(call)
		if path == "" {
			return call.Tool
		}
		return call.Tool + " " + argClass(call, path)
	}
	return call.Tool
}

// ShapeOf is Shape of the call req makes, with ~ read as home.
func ShapeOf(req Request, home string) string {
	return Shape(grant.Call{Tool: mcpForm(ToolName(req)), Input: req.ToolInput, Cwd: req.Cwd, Home: home})
}

func shapeCommand(call grant.Call, command string) string {
	if strings.TrimSpace(command) == "" {
		return "<empty>"
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "<unreadable>"
	}
	parts := make([]string, 0, len(file.Stmts))
	for _, stmt := range file.Stmts {
		parts = append(parts, shapeStmt(call, stmt))
	}
	return strings.Join(parts, " ; ")
}

func shapeStmt(call grant.Call, stmt *syntax.Stmt) string {
	var out string
	switch cmd := stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		out = shapeStmt(call, cmd.X) + " " + cmd.Op.String() + " " + shapeStmt(call, cmd.Y)
	case *syntax.CallExpr:
		out = shapeCall(call, cmd)
	case nil:
		out = ""
	default:
		// A loop, subshell or function is grouped by its kind alone: its
		// blocks are rare and seldom alike.
		out = "<compound>"
	}
	for _, rd := range stmt.Redirs {
		target := "<var>"
		if word, ok := shapeWord(rd.Word); ok {
			target = argClass(call, word)
			if word == "/dev/null" || strings.Trim(word, "0123456789-") == "" {
				target = word
			}
		}
		out += " " + rd.Op.String() + target
	}
	if stmt.Background {
		out += " &"
	}
	if stmt.Negated {
		out = "! " + out
	}
	return strings.TrimSpace(out)
}

// subcommandDepth is how many words after the program name what a tool does,
// and so are kept as written; more for the subcommands that nest further.
var subcommandDepth = map[string]int{
	"git": 1, "gh": 2, "npm": 1, "pnpm": 1, "yarn": 1, "bun": 1, "go": 1, "cargo": 1,
	"docker": 1, "kubectl": 1, "aws": 2, "gcloud": 3, "brew": 1, "pip": 1, "pip3": 1, "uv": 1,
	"terraform": 1, "systemctl": 1, "ufw": 1, "launchctl": 1, "make": 1, "helm": 1, "az": 2,
}

var nestedSubcommand = map[string]bool{
	"git remote": true, "git stash": true, "git worktree": true, "git submodule": true,
	"npm run": true, "pnpm run": true, "yarn run": true, "bun run": true, "go mod": true,
	"docker compose": true, "uv pip": true,
}

// shapeWrappers run the command after them; the wrapper is kept and the command
// shaped as its own.
var shapeWrappers = map[string]bool{"sudo": true, "doas": true, "nohup": true, "time": true, "nice": true, "command": true, "exec": true}

func shapeCall(call grant.Call, cmd *syntax.CallExpr) string {
	words := make([]string, 0, len(cmd.Args))
	literal := make([]bool, 0, len(cmd.Args))
	for _, arg := range cmd.Args {
		w, ok := shapeWord(arg)
		words, literal = append(words, w), append(literal, ok)
	}
	var out []string
	if len(cmd.Assigns) > 0 {
		out = append(out, "<env>")
	}
	for len(words) > 0 {
		if !literal[0] {
			return strings.Join(append(out, "<var>"), " ")
		}
		program := filepath.Base(words[0])
		if !shapeWrappers[program] && !(program == "env" && len(words) > 1) {
			break
		}
		out = append(out, program)
		words, literal = words[1:], literal[1:]
		// A wrapper's own flags and env's assignments go with it.
		for len(words) > 0 && literal[0] && (strings.HasPrefix(words[0], "-") || program == "env" && strings.Contains(words[0], "=")) {
			words, literal = words[1:], literal[1:]
		}
	}
	if len(words) == 0 {
		return strings.Join(out, " ")
	}
	program := filepath.Base(words[0])
	out = append(out, program)
	words, literal = words[1:], literal[1:]
	depth := subcommandDepth[program]
	sub := program
	for depth > 0 && len(words) > 0 && literal[0] && !strings.HasPrefix(words[0], "-") {
		sub += " " + words[0]
		out = append(out, words[0])
		words, literal = words[1:], literal[1:]
		depth--
		if depth == 0 && nestedSubcommand[sub] && len(words) > 0 && literal[0] && !strings.HasPrefix(words[0], "-") {
			depth = 1
		}
	}
	var flags, args []string
	for i, w := range words {
		switch {
		case !literal[i]:
			args = append(args, "<var>")
		case w == "--" || strings.HasPrefix(w, "-") && len(w) > 1 && !numeric.MatchString(w):
			name, _, hasValue := strings.Cut(w, "=")
			if hasValue {
				name += "=<v>"
			}
			flags = append(flags, name)
		default:
			args = append(args, argClass(call, w))
		}
	}
	slices.Sort(flags)
	return strings.Join(slices.Concat(out, slices.Compact(flags), args), " ")
}

// shapeWord is a word's text when the shell would not expand anything in
// it: quotes removed, globs kept.
func shapeWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	var out strings.Builder
	var walk func(parts []syntax.WordPart) bool
	walk = func(parts []syntax.WordPart) bool {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				out.WriteString(p.Value)
			case *syntax.SglQuoted:
				out.WriteString(p.Value)
			case *syntax.DblQuoted:
				if !walk(p.Parts) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if !walk(word.Parts) {
		return "", false
	}
	return out.String(), true
}

// keptWords are spelled as written: which remote or branch a git command
// names is most of what it does.
var keptWords = map[string]bool{"main": true, "master": true, "HEAD": true, "origin": true, "upstream": true, ".": true, "..": true}

var buildDirs = map[string]bool{
	"build": true, "dist": true, "node_modules": true, "coverage": true, "out": true, "target": true,
	".next": true, ".cache": true, ".turbo": true, "__pycache__": true, ".pytest_cache": true, "tmp": true,
}

var (
	numeric   = regexp.MustCompile(`^-?[0-9][0-9.]*$`)
	scheme    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)
	extension = regexp.MustCompile(`\.([a-zA-Z0-9]{1,6})$`)
)

// fileExtensions are the extensions that make a dotted word a file rather
// than a key such as user.name.
var fileExtensions = map[string]bool{
	"json": true, "js": true, "mjs": true, "cjs": true, "ts": true, "tsx": true, "jsx": true, "go": true, "py": true,
	"rb": true, "rs": true, "md": true, "txt": true, "log": true, "yaml": true, "yml": true, "toml": true, "sh": true,
	"tmp": true, "bak": true, "lock": true, "html": true, "css": true, "sql": true, "csv": true, "xml": true, "zip": true,
	"tar": true, "gz": true, "tgz": true, "db": true, "sqlite": true, "pem": true, "key": true, "conf": true, "cfg": true,
	"ini": true, "env": true, "png": true, "jpg": true, "pdf": true, "c": true, "h": true, "java": true, "swift": true,
}

// argClass is the class of one argument word.
func argClass(call grant.Call, w string) string {
	switch {
	case keptWords[w]:
		return w
	case w == "":
		return "<empty>"
	case numeric.MatchString(w):
		return "<n>"
	case strings.HasPrefix(w, "s3://") || strings.HasPrefix(w, "gs://") || strings.HasPrefix(w, "az://"):
		return "<cloud-url>"
	case scheme.MatchString(w):
		host := w[strings.Index(w, "://")+3:]
		if strings.HasPrefix(host, "localhost") || strings.HasPrefix(host, "127.0.0.1") || strings.HasPrefix(host, "[::1]") {
			return "<url-local>"
		}
		return "<url>"
	case strings.HasPrefix(w, "git@"):
		return "<url>"
	case strings.ContainsAny(w, " \t\n'\"(){};"):
		return "<text>"
	case strings.ContainsAny(w, "*?["):
		return "<glob>"
	}
	path := w
	if strings.HasPrefix(path, "~/") || path == "~" {
		path = filepath.Join(call.Home, strings.TrimPrefix(path, "~"))
	}
	base := filepath.Base(path)
	switch {
	case base == ".env" || strings.HasPrefix(base, ".env."):
		return "<dotenv>"
	case filepath.IsAbs(path):
		switch {
		case call.Home != "" && within(call.Home, path) && strings.HasPrefix(base, ".") && filepath.Dir(path) == filepath.Clean(call.Home):
			return "<dotfile>"
		case tempPath(path):
			return "<tmp>"
		case call.Home != "" && within(call.Home, path):
			return "<home>"
		}
		return "<abs>"
	case buildDirs[strings.TrimSuffix(strings.TrimPrefix(w, "./"), "/")]:
		return "<build>"
	}
	if m := extension.FindStringSubmatch(base); m != nil && fileExtensions[strings.ToLower(m[1])] {
		return "<file:." + strings.ToLower(m[1]) + ">"
	}
	if strings.Contains(w, "/") {
		return "<path>"
	}
	return "<arg>"
}

func tempPath(path string) bool {
	for _, root := range []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders", "/var/tmp"} {
		if within(root, path) {
			return true
		}
	}
	return false
}
