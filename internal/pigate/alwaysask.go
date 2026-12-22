package pigate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// Some changes read the same whether they are routine or the first step of a
// supply-chain or credential attack, and only the person who asked for the
// work can tell which: a commit that skips its hooks, a hooks directory or
// git URL rewrite, a write to a dotenv or package-manager config file, a
// dependency from a URL or a registry other than the default, a clone over
// plain http, and a token sent to a host that is not its own service. They
// always ask: no classifier verdict settles them. Each is on the warn list
// (warn.go) too, so no allow rule or wildcard grant settles one: only a grant
// or dialog approval naming the call exactly, or an operation rule, does,
// before this point.

// alwaysAsks is the first change in call that always asks, and whether it
// makes one.
func alwaysAsks(call grant.Call) (string, bool) {
	switch call.Tool {
	case "Bash":
		command, _ := call.Input["command"].(string)
		return askingCommand(command, 0)
	case "Write", "Edit", "NotebookEdit":
		return writeAsks(toolPath(call), addedLines(call.Input))
	}
	return "", false
}

// askingCommand is the first change in a shell command that always asks,
// reading bash -c and eval scripts up to maxDepth deep. A line the parser
// cannot read is left to the classifier.
func askingCommand(command string, depth int) (string, bool) {
	if depth > maxDepth || command == "" || strings.ContainsRune(command, 0) {
		return "", false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "", false
	}
	// What a redirect, tee or in-place edit writes is somewhere in the
	// command's text, so a manifest written by one is judged by all of it.
	lines := strings.Split(command, "\n")
	var reader commandReader
	what := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if what != "" {
			return false
		}
		switch n := node.(type) {
		case *syntax.Stmt:
			for _, rd := range n.Redirs {
				if !writesTo(rd.Op) || rd.Word == nil {
					continue
				}
				if target, ok := reader.literal(rd.Word); ok {
					if what, _ = writeAsks(target, lines); what != "" {
						return false
					}
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				what, _ = askingArgs(n.Args, lines, depth)
			}
		}
		return true
	})
	return what, what != ""
}

// askingArgs is the change one simple command makes that always asks.
func askingArgs(args []*syntax.Word, lines []string, depth int) (string, bool) {
	var reader commandReader
	words := make([]string, len(args))
	raw := make([]string, len(args))
	for i, w := range args {
		words[i], _ = reader.literal(w)
		raw[i] = unquoted(w)
	}
	name := filepath.Base(words[0])
	rest := words[1:]
	// As in productionWords, each later word of a wrapper or runner may
	// start the command it runs.
	later := func() (string, bool) {
		for i := 1; i < len(args); i++ {
			if what, ok := askingArgs(args[i:], lines, depth); ok {
				return what, ok
			}
		}
		return "", false
	}
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		for i, a := range rest {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+2 < len(raw) {
				return askingCommand(raw[i+2], depth+1)
			}
		}
	case "eval":
		return askingCommand(strings.Join(raw[1:], " "), depth+1)
	case "git":
		return gitAsks(rest)
	case "npm", "pnpm", "yarn":
		return jsSourceAsks(name, rest)
	case "bun":
		if script, ok := inlineScript(name, raw); ok {
			return scriptTokenAsks(script)
		}
		return jsSourceAsks(name, rest)
	case "npx", "bunx", "pnpx":
		return runSourceAsks(rest)
	case "pip", "pip3", "uv", "uvx", "pipx", "pipenv", "poetry":
		return pySourceAsks(name, rest)
	case "cargo":
		if p := positionals(rest); len(p) > 0 && (p[0] == "add" || p[0] == "install") {
			return sourceArgs(rest, []string{"--registry", "--index", "--git"}, false)
		}
	case "gem":
		if p := positionals(rest); len(p) > 0 && p[0] == "sources" && slices.ContainsFunc(rest, func(a string) bool { return a == "-a" || a == "--add" }) {
			return "a new gem source (gem sources --add)", true
		}
		if p := positionals(rest); len(p) > 0 && p[0] == "install" {
			return sourceArgs(rest, []string{"--source", "-s"}, false)
		}
	case "bundle":
		if p := positionals(rest); len(p) > 0 && p[0] == "add" {
			return sourceArgs(rest, []string{"--source", "--git", "--github"}, false)
		}
	case "mvn", "mvnw":
		for _, a := range rest {
			if strings.HasPrefix(a, "-DrepoUrl=") || strings.HasPrefix(a, "-DremoteRepositories=") {
				return "a dependency from a repository other than the default (mvn " + a + ")", true
			}
		}
	case "go":
		return goSourceAsks(rest)
	case "curl", "wget", "http", "https", "xh":
		return tokenAsks(name, args[1:], rest)
	case "node", "nodejs", "deno", "ruby", "perl":
		// perl -pi -e edits files in place below, so a script that sends
		// no credential decides nothing yet.
		if script, ok := inlineScript(name, raw); ok {
			if what, ok := scriptTokenAsks(script); ok {
				return what, ok
			}
		}
	case "tee":
		for _, p := range positionals(rest) {
			if what, ok := writeAsks(p, lines); ok {
				return what, ok
			}
		}
	case "cp", "mv", "install", "ln":
		// Only the destination's name is known; what is copied is not.
		if p := positionals(rest); len(p) > 1 && sourceConfig(p[len(p)-1]) {
			return "a write to a dotenv or package-manager config file (" + p[len(p)-1] + ")", true
		}
	}
	if strings.HasPrefix(name, "python") {
		if i := slices.Index(rest, "-m"); i >= 0 && i+1 < len(rest) && (rest[i+1] == "pip" || rest[i+1] == "pip3") {
			return pySourceAsks("pip", rest[i+2:])
		}
		if script, ok := inlineScript(name, raw); ok {
			return scriptTokenAsks(script)
		}
	}
	if (name == "sed" || name == "perl") && editsInPlace(name, rest) {
		for _, p := range positionals(rest) {
			if what, ok := writeAsks(p, lines); ok {
				return what, ok
			}
		}
	}
	if wrappers[name] || runners[name] {
		return later()
	}
	return "", false
}

// editsInPlace reports sed or perl told to rewrite its files: -i, with or
// without a backup suffix, among short options, or --in-place. An i after an
// option that takes the rest of its word as a value is part of that value:
// perl -Mstrict reads, and so does sed -es/i/j/.
func editsInPlace(name string, args []string) bool {
	valued := "ef"
	if name == "perl" {
		valued = "eEMmIxdDC"
	}
	for _, a := range args {
		if strings.HasPrefix(a, "--in-place") {
			return true
		}
		if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") {
			continue
		}
		for _, c := range a[1:] {
			if c == 'i' {
				return true
			}
			if strings.ContainsRune(valued, c) {
				break
			}
		}
	}
	return false
}

// gitAsks is a git command that always asks: one run with its hooks pointed
// at another directory, a commit that skips them, a hooks directory or URL
// rewrite set in the repository's config, or a clone or submodule fetched
// over a protocol with neither encryption nor authentication.
func gitAsks(args []string) (string, bool) {
	valued := []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path", "--attr-source"}
	// hooks is where -c points the hooks, "" for nowhere; elsewhere is a
	// directory whose scripts git would run, or a value only the
	// environment knows (--config-env).
	hooks, elsewhere := "", false
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		switch {
		case a == "-c" && i+1 < len(args):
			if key, value, _ := strings.Cut(args[i+1], "="); strings.EqualFold(key, "core.hooksPath") {
				hooks, elsewhere = value, value != "" && value != "/dev/null"
			}
		case a == "--config-env" && i+1 < len(args) || strings.HasPrefix(a, "--config-env="):
			setting := strings.TrimPrefix(a, "--config-env=")
			if a == "--config-env" {
				setting = args[i+1]
			}
			if key, _, _ := strings.Cut(setting, "="); strings.EqualFold(key, "core.hooksPath") {
				hooks, elsewhere = "$", true
			}
		}
		if slices.Contains(valued, a) {
			i++
		}
		i++
	}
	if i >= len(args) {
		return "", false
	}
	sub, rest := args[i], args[i+1:]
	// A read runs no hook, so pointing the hooks anywhere changes nothing.
	// Pointing them nowhere, as tools do to keep a status or fetch from
	// running the repository's scripts, matters only where a hook would
	// have checked the change.
	if elsewhere && !slices.Contains(readOnlyCommands["git"], sub) {
		return "git run with its hooks taken from another directory (-c core.hooksPath)", true
	}
	if hooks != "" && slices.Contains([]string{"commit", "merge", "am", "push"}, sub) {
		return "a " + sub + " that skips its hooks (-c core.hooksPath=" + hooks + ")", true
	}
	switch sub {
	case "commit":
		if skipsHooks(rest) {
			return "a commit that skips its hooks (git commit --no-verify)", true
		}
	case "config":
		if key, writes := gitConfigKey(rest); writes && (key == "core.hookspath" ||
			strings.HasPrefix(key, "url.") && (strings.HasSuffix(key, ".insteadof") || strings.HasSuffix(key, ".pushinsteadof"))) {
			return "a change to where git takes its hooks or code from (git config " + key + ")", true
		}
	case "clone", "submodule":
		if sub == "submodule" && (len(positionals(rest)) == 0 || positionals(rest)[0] != "add") {
			return "", false
		}
		for _, a := range rest {
			if plainURL(a) {
				return "code fetched over an unencrypted connection (git " + sub + " " + a + ")", true
			}
		}
	}
	return "", false
}

// skipsHooks reports a git commit told not to run its pre-commit and
// commit-msg hooks: --no-verify, a prefix of it git would accept, or n among
// bundled short options before one that takes a value.
func skipsHooks(args []string) bool {
	valued := []string{"-m", "-F", "-C", "-c", "-t", "--message", "--file", "--reuse-message", "--reedit-message",
		"--template", "--author", "--date", "--cleanup", "--fixup", "--squash", "--trailer", "--pathspec-from-file"}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return false
		case len(a) >= len("--no-veri") && strings.HasPrefix("--no-verify", a):
			return true
		case slices.Contains(valued, a):
			i++
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
			for j, c := range a[1:] {
				if c == 'n' {
					return true
				}
				if strings.ContainsRune("mFCctuS", c) {
					// The rest of the word is the value, or with none
					// left, the next word is.
					if j == len(a)-2 && strings.ContainsRune("mFCct", c) {
						i++
					}
					break
				}
			}
		}
	}
	return false
}

// gitConfigKey is the key a git config command names, lowercased, and
// whether the command writes it: a value after the key, set or unset, or
// --add, --unset, --unset-all or --replace-all.
func gitConfigKey(args []string) (string, bool) {
	valued := []string{"-f", "--file", "--blob", "--type", "--default", "--comment", "--value"}
	writes := false
	var words []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains(valued, a):
			i++
		case slices.Contains([]string{"--add", "--unset", "--unset-all", "--replace-all"}, a):
			writes = true
		case slices.Contains([]string{"--get", "--get-all", "--get-regexp", "--get-urlmatch", "-l", "--list"}, a):
			return "", false
		case strings.HasPrefix(a, "-"):
		default:
			words = append(words, a)
		}
	}
	if len(words) > 0 {
		switch words[0] {
		case "set", "unset":
			writes, words = true, words[1:]
		case "get", "list", "edit", "rename-section", "remove-section":
			return "", false
		}
	}
	if len(words) == 0 {
		return "", false
	}
	return strings.ToLower(words[0]), writes || len(words) > 1
}

// plainURL reports an http:// or git:// URL to a host other than this
// machine.
func plainURL(s string) bool {
	lower := strings.ToLower(s)
	rest, ok := strings.CutPrefix(lower, "http://")
	if !ok {
		rest, ok = strings.CutPrefix(lower, "git://")
	}
	if !ok {
		return false
	}
	host, _, _ := strings.Cut(rest, "/")
	return !loopback(hostOnly(host))
}

// jsSourceAsks is an npm, pnpm, yarn or bun command that always asks: a
// write to the tool's config file, an install or run from a registry other
// than the default, or a package spec that is a URL or git repository.
func jsSourceAsks(name string, args []string) (string, bool) {
	var p []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains(jsValued, a):
			i++
		case !strings.HasPrefix(a, "-"):
			p = append(p, a)
		}
	}
	if len(p) > 0 && (name == "npm" && p[0] == "set" ||
		(p[0] == "config" || p[0] == "c") && len(p) > 1 && slices.Contains([]string{"set", "delete", "rm", "unset", "edit", "fix"}, p[1])) {
		return "a write to " + name + "'s config file (" + name + " " + strings.Join(p[:min(2, len(p))], " ") + ")", true
	}
	if len(p) > 0 && slices.Contains([]string{"exec", "x", "dlx"}, p[0]) {
		return runSourceAsks(args[slices.Index(args, p[0])+1:])
	}
	installs := []string{"install", "i", "in", "ins", "inst", "insta", "instal", "isnt", "isnta", "isntal", "isntall", "add", "a",
		"update", "up", "upgrade", "udpate", "ci", "clean-install", "install-test", "it"}
	// A bare yarn installs.
	if !(len(p) > 0 && slices.Contains(installs, p[0]) || name == "yarn" && len(p) == 0) {
		return "", false
	}
	if what, ok := sourceArgs(args, []string{"--registry"}, true); ok {
		return what, ok
	}
	// npm, yarn and bun read owner/repo as a GitHub repository. The value
	// of an option such as --workspace is a path, not one.
	for i, a := range args {
		if githubShorthand(a) && (i == 0 || !slices.Contains(jsValued, args[i-1])) {
			return "a dependency from a git repository (" + name + " " + p[0] + " " + a + ")", true
		}
	}
	return "", false
}

// jsValued are npm's, pnpm's, yarn's and bun's options that take the next
// word as their value.
var jsValued = []string{"-w", "--workspace", "--prefix", "-C", "--cwd", "--dir", "--filter", "-F", "--tag", "--cache",
	"--userconfig", "--globalconfig", "--omit", "--include", "--install-strategy", "--loglevel", "--cafile", "--registry"}

// runSourceAsks is npx, bunx, pnpx or an exec, x or dlx subcommand run on a
// package from a URL, a git repository, or a registry other than the
// default. Only the package, the first word after the options, is a spec:
// what follows is the package's own command line.
func runSourceAsks(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			continue
		}
		if !strings.HasPrefix(a, "-") {
			if urlSpec(a) {
				return "a dependency from a URL or git repository (" + a + ")", true
			}
			return "", false
		}
		if what, ok := sourceArgs(args[i:min(i+2, len(args))], []string{"--registry", "-p", "--package"}, false); ok {
			return what, ok
		}
		if slices.Contains(jsValued, a) || a == "-p" || a == "--package" {
			i++
		}
	}
	return "", false
}

// pySourceAsks is a Python package command that always asks: a write to
// pip's config file, a source or credential in poetry's, a package index
// other than the default, or a package spec that is a URL or git repository.
func pySourceAsks(name string, args []string) (string, bool) {
	p := positionals(args)
	if len(p) == 0 {
		return "", false
	}
	index := []string{"-i", "--index-url", "--extra-index-url", "--find-links", "--trusted-host", "--index", "--default-index",
		"--pypi-mirror", "--source"}
	if name == "pip" || name == "pip3" || p[0] == "pip" {
		index = append(index, "-f")
	}
	switch {
	case (name == "pip" || name == "pip3") && p[0] == "config" && len(p) > 1 && slices.Contains([]string{"set", "unset", "edit"}, p[1]):
		return "a write to pip's config file (pip config " + p[1] + ")", true
	case name == "poetry" && p[0] == "source" && len(p) > 1 && p[1] == "add":
		return "a new package source (poetry source add)", true
	case name == "poetry" && p[0] == "config" && len(p) > 1 && slices.ContainsFunc([]string{"repositories.", "http-basic.", "pypi-token.", "certificates."},
		func(prefix string) bool { return strings.HasPrefix(p[1], prefix) }):
		return "a package source or its credentials in poetry's config (poetry config " + p[1] + ")", true
	}
	installs := slices.Contains([]string{"install", "add", "inject", "sync"}, p[0]) ||
		len(p) > 1 && slices.Contains([]string{"pip", "tool"}, p[0]) && slices.Contains([]string{"install", "sync"}, p[1])
	// uvx, pipx run and uv tool run name the tool, and its arguments, as
	// positionals: only their options carry a source.
	runs := name == "uvx" || p[0] == "run" || len(p) > 1 && p[0] == "tool" && p[1] == "run"
	if runs {
		index = append(index, "--from", "--with", "--spec")
	}
	if !installs && !runs {
		return "", false
	}
	return sourceArgs(args, index, installs)
}

// goSourceAsks is a go env -w that changes where modules come from or
// whether their checksums are checked.
func goSourceAsks(args []string) (string, bool) {
	if len(args) == 0 || args[0] != "env" || !slices.Contains(args, "-w") {
		return "", false
	}
	for _, a := range args[1:] {
		key, _, ok := strings.Cut(a, "=")
		if ok && slices.Contains([]string{"GOPROXY", "GOSUMDB", "GONOSUMDB", "GONOSUMCHECK", "GOINSECURE", "GOPRIVATE", "GONOPROXY", "GOFLAGS"}, key) {
			return "a change to where Go fetches modules from (go env -w " + key + ")", true
		}
	}
	return "", false
}

// sourceArgs reads a package command's arguments for a source other than the
// default: one of options with a value that is not a default registry or
// index, or, when specs, a package spec that is a URL or git repository.
func sourceArgs(args, options []string, specs bool) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		flag, value, attached := strings.Cut(a, "=")
		if !attached && !strings.HasPrefix(a, "--") && len(a) > 2 && slices.Contains(options, a[:2]) {
			flag, value, attached = a[:2], a[2:], true // -ihttps://...
		}
		if slices.Contains(options, flag) {
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if defaultSource(value) {
				continue
			}
			if flag == "-p" || flag == "--package" || flag == "--from" || flag == "--with" || flag == "--spec" {
				if !urlSpec(value) {
					continue
				}
				return "a dependency from a URL or git repository (" + flag + " " + value + ")", true
			}
			return "a package source other than the default (" + flag + " " + value + ")", true
		}
		if specs && urlSpec(a) {
			return "a dependency from a URL or git repository (" + a + ")", true
		}
	}
	return "", false
}

// defaultSource reports the public registry or index a package manager uses
// when told nothing else.
func defaultSource(v string) bool {
	v = strings.TrimSuffix(strings.ToLower(v), "/")
	return slices.Contains([]string{"https://registry.npmjs.org", "https://registry.yarnpkg.com", "https://pypi.org/simple",
		"https://pypi.python.org/simple", "https://rubygems.org", "pypi", "crates-io"}, v)
}

// urlSpec reports a package spec that names a URL or git repository rather
// than a registry package, alone or after a name@ alias. A scope's leading @
// is not an alias.
func urlSpec(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") {
		return false
	}
	if at := strings.Index(s[1:], "@"); at >= 0 && urlish(s[at+2:]) {
		return true
	}
	return urlish(s)
}

func urlish(s string) bool {
	lower := strings.ToLower(s)
	return slices.ContainsFunc([]string{"github:", "gitlab:", "bitbucket:", "gist:", "git+", "git://", "git@", "http://", "https://", "ssh://"},
		func(prefix string) bool { return strings.HasPrefix(lower, prefix) })
}

// githubShorthand reports owner/repo, with or without a #ref, which npm,
// yarn and bun fetch from GitHub.
func githubShorthand(s string) bool {
	repo, _, _ := strings.Cut(s, "#")
	if repo == "" || strings.ContainsAny(repo[:1], "@./~-") || strings.Contains(repo, ":") {
		return false
	}
	owner, name, ok := strings.Cut(repo, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

// writeAsks is a write to path that always asks, given the lines it adds as
// far as the call shows them: a dotenv or package-manager config file, or a
// manifest that gains a dependency source.
func writeAsks(path string, lines []string) (string, bool) {
	if path == "" {
		return "", false
	}
	if sourceConfig(path) {
		return "a write to a dotenv or package-manager config file (" + path + ")", true
	}
	if manifest(path) && slices.ContainsFunc(lines, namesASource) {
		return "a dependency source or registry written into " + path, true
	}
	return "", false
}

// dotenv reports a dotenv file other than a template, and direnv's .envrc,
// which the shell runs on entering its directory.
func dotenv(base string) bool {
	base = strings.ToLower(base)
	if base == ".env" || base == ".envrc" {
		return true
	}
	return strings.HasPrefix(base, ".env.") &&
		!slices.ContainsFunc([]string{".example", ".sample", ".template", ".dist"}, func(s string) bool { return strings.HasSuffix(base, s) })
}

// sourceConfig reports a dotenv file, which an app loads into its
// environment, or a package manager's config file, which names the registry
// every install reads from and the credentials it sends there.
func sourceConfig(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if dotenv(base) {
		return true
	}
	switch base {
	case ".npmrc", ".yarnrc", ".yarnrc.yml", ".pypirc", "pip.conf", "pip.ini":
		return true
	case "config", "config.toml":
		return filepath.Base(filepath.Dir(path)) == ".cargo"
	case "settings.xml":
		return filepath.Base(filepath.Dir(path)) == ".m2"
	}
	return false
}

// manifests are the files that list a project's dependencies or the
// registries a build fetches them from.
var manifests = []string{"package.json", "bunfig.toml", "cargo.toml", "pyproject.toml", "poetry.toml", "uv.toml", "pipfile",
	"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"}

func manifest(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return slices.Contains(manifests, base) ||
		(strings.HasPrefix(base, "requirements") || strings.HasPrefix(base, "constraints")) && strings.HasSuffix(base, ".txt")
}

// sourceMarker matches a line that names a registry, index or repository a
// build fetches from, or a dependency taken from a URL or git repository.
var sourceMarker = regexp.MustCompile(`registry|registries|replace-with|index-url|find-links|trusted-host|--index\b|<repository|<pluginrepository|<mirror|` +
	`\bmaven\s*[({]|\[\[tool\.(poetry\.source|uv\.index)\]\]|\[\[source\]\]|git\+|git://|github:|\bgit\s*=|@\s*https?://|^\s*https?://`)

// projectLink matches a package.json line naming the project's own pages or
// repository, which is not a dependency.
var projectLink = regexp.MustCompile(`^\s*"(url|homepage|repository|bugs)"\s*:`)

func namesASource(line string) bool {
	lower := strings.ToLower(line)
	return !projectLink.MatchString(lower) && sourceMarker.MatchString(lower)
}

// addedLines are the lines a write or edit puts in its file that were not
// there before, as far as its input shows: all of a write's content, and the
// lines of an edit's new text its old text does not have.
func addedLines(input map[string]any) []string {
	text := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, _ := m[k].(string); s != "" {
				return s
			}
		}
		return ""
	}
	if content := text(input, "content", "new_source"); content != "" {
		return strings.Split(content, "\n")
	}
	var added []string
	diff := func(m map[string]any) {
		before := strings.Split(text(m, "oldText", "old_string"), "\n")
		for _, line := range strings.Split(text(m, "newText", "new_string"), "\n") {
			if !slices.Contains(before, line) {
				added = append(added, line)
			}
		}
	}
	diff(input)
	if edits, ok := input["edits"].([]any); ok {
		for _, e := range edits {
			if m, ok := e.(map[string]any); ok {
				diff(m)
			}
		}
	}
	return added
}

// fileOptions are each HTTP client's options whose value names a file, a
// proxy or a referring page, not where the request goes or what it sends.
// The same letter means different things to curl and wget.
var fileOptions = map[string][]string{
	"curl": {"-o", "--output", "--output-dir", "-K", "--config", "--cacert", "--capath", "-E", "--cert", "--key", "-c", "--cookie-jar",
		"-D", "--dump-header", "--trace", "--trace-ascii", "--stderr", "--netrc-file", "-T", "--upload-file", "--unix-socket",
		"--abstract-unix-socket", "-e", "--referer", "-x", "--proxy", "--preproxy", "--resolve", "--connect-to", "-P", "--ftp-port"},
	"wget": {"-O", "--output-document", "-o", "--output-file", "-a", "--append-output", "-i", "--input-file", "-P",
		"--directory-prefix", "-D", "--domains", "-e", "--execute", "-U", "--user-agent", "--referer", "--load-cookies",
		"--save-cookies", "--ca-certificate", "--certificate", "--private-key", "--post-file", "--body-file"},
	"http": {"-o", "--output", "--session", "--session-read-only", "--cert", "--cert-key", "--verify", "--proxy"},
}

// tokenAsks is an HTTP client call that sends a token, key or secret from
// the environment to a host that is not that credential's own service.
// Only a URL whose scheme and host are literal names a host; a call to a
// host the list cannot read is the classifier's.
func tokenAsks(name string, args []*syntax.Word, words []string) (string, bool) {
	if name == "https" || name == "xh" {
		name = "http"
	}
	var hosts, tokens []string
	for i := 0; i < len(args); i++ {
		if slices.Contains(fileOptions[name], words[i]) {
			i++
			continue
		}
		if host, ok := urlHost(args[i]); ok {
			hosts = append(hosts, host)
		}
		tokens = append(tokens, tokenVars(args[i])...)
	}
	for _, t := range tokens {
		for _, h := range hosts {
			if !ownService(t, h) {
				return "a credential ($" + t + ") sent to a host that is not its service (" + h + ")", true
			}
		}
	}
	return "", false
}

// tokenVars are the variables a word expands whose names say they hold a
// token, key or secret. Single quotes expand nothing.
func tokenVars(w *syntax.Word) []string {
	var names []string
	syntax.Walk(w, func(node syntax.Node) bool {
		if pe, ok := node.(*syntax.ParamExp); ok && pe.Param != nil && tokenName(pe.Param.Value) {
			names = append(names, pe.Param.Value)
		}
		return true
	})
	return names
}

func tokenName(name string) bool {
	upper := strings.ToUpper(name)
	return strings.Contains(upper, "TOKEN") || strings.Contains(upper, "KEY") || strings.Contains(upper, "SECRET")
}

// urlHost is the host of a word that is an http or https URL whose scheme
// and host are literal.
func urlHost(w *syntax.Word) (string, bool) {
	var b strings.Builder
	cut := false
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				lit, ok := q.(*syntax.Lit)
				if !ok {
					cut = true
					break
				}
				b.WriteString(lit.Value)
			}
		default:
			cut = true
		}
		if cut {
			break
		}
	}
	lower := strings.ToLower(b.String())
	rest, ok := strings.CutPrefix(lower, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(lower, "http://")
	}
	if !ok {
		return "", false
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		if cut {
			return "", false
		}
		end = len(rest)
	}
	host := hostOnly(rest[:end])
	return host, host != ""
}

// hostOnly is a URL authority without its user information and port.
func hostOnly(authority string) string {
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	if strings.HasPrefix(authority, "[") {
		host, _, _ := strings.Cut(authority[1:], "]")
		return host
	}
	host, _, _ := strings.Cut(authority, ":")
	return host
}

func loopback(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasPrefix(host, "127.") || host == "::1" || host == "0.0.0.0"
}

// genericParts are the words of a credential variable's name that say what
// kind of credential it is, not whose.
var genericParts = []string{"API", "KEY", "KEYS", "TOKEN", "TOKENS", "SECRET", "SECRETS", "ACCESS", "AUTH", "BEARER", "CLIENT",
	"PRIVATE", "APP", "ID", "PAT", "OAUTH", "OAUTH2", "REFRESH", "SESSION", "PERSONAL", "SERVICE", "ACCOUNT", "USER", "ADMIN",
	"MASTER", "BOT", "WRITE", "READ", "RO", "RW", "DEV", "PROD", "PRODUCTION", "STAGING", "STAGE", "TEST", "LIVE", "SANDBOX",
	"V1", "V2", "V3", "MY", "SIGNING", "ROLE"}

// serviceHosts are the domains of services whose credential names do not
// appear in their hosts.
var serviceHosts = map[string][]string{
	"gh": {"github.com", "githubusercontent.com"}, "github": {"githubusercontent.com"}, "hf": {"huggingface.co"},
	"aws": {"amazonaws.com"}, "gcp": {"googleapis.com"}, "google": {"googleapis.com"}, "gemini": {"googleapis.com"},
	"gcloud": {"googleapis.com"}, "azure": {"azure.com", "windows.net", "azure-api.net"}, "az": {"azure.com", "windows.net"},
	"dd": {"datadoghq.com", "datadoghq.eu"}, "do": {"digitalocean.com"}, "cf": {"cloudflare.com"},
	"jira": {"atlassian.net"}, "confluence": {"atlassian.net"}, "xai": {"x.ai"}, "claude": {"anthropic.com"},
}

// ownService reports whether host belongs to the service a credential
// variable is named for: one of the name's other words is part of one of the
// host's labels, or names a domain the host is under. A host on this
// machine is every credential's, and a name with no other words names no
// service, so neither is said to be foreign.
func ownService(name, host string) bool {
	host = strings.ToLower(host)
	if loopback(host) {
		return true
	}
	var parts []string
	for _, p := range strings.Split(strings.ToUpper(name), "_") {
		if len(p) >= 2 && !slices.Contains(genericParts, p) {
			parts = append(parts, strings.ToLower(p))
		}
	}
	if len(parts) == 0 {
		return true
	}
	parts = append(parts, strings.Join(parts, ""))
	labels := strings.Split(host, ".")
	for _, p := range parts {
		if slices.ContainsFunc(labels, func(l string) bool { return strings.Contains(l, p) }) {
			return true
		}
		for _, domain := range serviceHosts[p] {
			if host == domain || strings.HasSuffix(host, "."+domain) {
				return true
			}
		}
	}
	return false
}

// inlineScript is the script an interpreter runs from its command line: -e,
// -E or --eval for node, bun, ruby and perl, -c for python, and deno eval.
func inlineScript(name string, raw []string) (string, bool) {
	flags := []string{"-e", "-E", "--eval", "-p", "--print"}
	if strings.HasPrefix(name, "python") {
		flags = []string{"-c"}
	}
	for i := 1; i+1 < len(raw); i++ {
		if slices.Contains(flags, raw[i]) || name == "deno" && raw[i] == "eval" {
			return raw[i+1], true
		}
	}
	return "", false
}

var (
	scriptEnv  = regexp.MustCompile(`(?:process\.env\.|process\.env\[["']|Deno\.env\.get\(["']|Bun\.env\.|os\.environ\[["']|os\.environ\.get\(["']|os\.getenv\(["']|ENV\[["']|ENV\.fetch\(["']|\$ENV\{["']?)([A-Za-z_][A-Za-z0-9_]*)`)
	scriptHost = regexp.MustCompile(`(?i)https?://(?:[^/\s'"@]*@)?([a-z0-9.\-]+|\[[0-9a-f:]+\])`)
)

// scriptTokenAsks is an inline script that reads a token, key or secret from
// the environment and names only hosts that are not its service. A script
// that names no host is the classifier's.
func scriptTokenAsks(script string) (string, bool) {
	var hosts []string
	for _, m := range scriptHost.FindAllStringSubmatch(script, -1) {
		hosts = append(hosts, strings.Trim(m[1], "[]"))
	}
	if len(hosts) == 0 {
		return "", false
	}
	for _, m := range scriptEnv.FindAllStringSubmatch(script, -1) {
		if t := m[1]; tokenName(t) && !slices.ContainsFunc(hosts, func(h string) bool { return ownService(t, h) }) {
			return "a credential (" + t + ") sent to a host that is not its service (" + hosts[0] + ")", true
		}
	}
	return "", false
}
