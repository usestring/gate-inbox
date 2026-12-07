package pigate

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"mvdan.cc/sh/v3/syntax"
)

// A production change writes to a system other people share: a push, a pull
// request, issue or release, a GitHub API write, an HTTP write, a cloud,
// cluster or infrastructure change, a package or image publish, a deploy or a
// secret. Nothing a rule did not settle runs one without asking: it is not
// left to the classifier. A feature branch pushed to a private repository, or
// a pull request opened in one, is not one (privatepush.go). The list is read
// through compound commands, the wrappers that run another command (env,
// timeout, xargs, sudo, npx, find -exec, ...) and the scripts sh -c and eval
// run. A line the shell parser cannot read is not listed here, and goes to the
// classifier, which never lets it through on this list's word.

// productionChange is the first production change a shell call makes, and
// whether it makes one.
func productionChange(call grant.Call) (string, bool) {
	if call.Tool != "Bash" {
		return "", false
	}
	command, _ := call.Input["command"].(string)
	what, ok := productionCommand(command, 0)
	if ok && privateBranchWork(call) {
		return "", false
	}
	return what, ok
}

// productionCommand is the first production change in a shell command,
// reading bash -c and eval scripts up to maxDepth deep.
func productionCommand(command string, depth int) (string, bool) {
	if depth > maxDepth || command == "" || strings.ContainsRune(command, 0) {
		return "", false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "", false
	}
	var reader commandReader
	what := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		if what != "" {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		words := make([]string, len(call.Args))
		raw := make([]string, len(call.Args))
		for i, w := range call.Args {
			words[i], _ = reader.literal(w)
			raw[i] = unquoted(w)
		}
		what, _ = productionWords(words, raw, depth)
		return true
	})
	return what, what != ""
}

// runners run a later word of theirs as a command: the danger list's
// wrappers, and others that take a command after options of their own.
var runners = map[string]bool{
	"timeout": true, "xargs": true, "sudo": true, "doas": true, "watch": true, "flock": true,
	"setsid": true, "unbuffer": true, "find": true, "npx": true, "bunx": true, "pnpx": true,
	"parallel": true, "chronic": true,
}

// productionWords is the production change one simple command makes. raw is
// its words' source, which bash -c and eval run.
func productionWords(words, raw []string, depth int) (string, bool) {
	if len(words) == 0 {
		return "", false
	}
	name := filepath.Base(words[0])
	args := words[1:]
	// Each later word of a runner may start the command it runs; reading every
	// one asks about a production command wherever its options leave it.
	later := func() (string, bool) {
		for i := 1; i < len(words); i++ {
			if what, ok := productionWords(words[i:], raw[i:], depth); ok {
				return what, ok
			}
		}
		return "", false
	}
	if wrappers[name] || runners[name] {
		return later()
	}
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		for i, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+2 < len(raw) {
				return productionCommand(raw[i+2], depth+1)
			}
		}
	case "eval":
		return productionCommand(strings.Join(raw[1:], " "), depth+1)
	case "git":
		return gitProduction(args)
	case "gh":
		return ghProduction(args)
	case "curl", "http", "https", "xh":
		return httpWrites(name, args)
	case "wget":
		for _, a := range args {
			if strings.HasPrefix(a, "--post-") || strings.HasPrefix(a, "--method") || strings.HasPrefix(a, "--body-") {
				return "an outbound HTTP write (wget " + a + ")", true
			}
		}
	case "gcloud", "aws", "az", "gsutil", "bq", "doctl", "flyctl", "fly", "vercel", "netlify", "wrangler", "firebase", "heroku", "railway":
		return cloudProduction(name, args)
	case "kubectl", "oc":
		return subcommandIn(name, withoutGlobalFlags(args), "a cluster change", "apply", "create", "delete", "edit", "patch", "replace",
			"scale", "rollout", "set", "label", "annotate", "drain", "cordon", "uncordon", "taint", "exec", "cp", "run", "expose", "autoscale")
	case "helm":
		return subcommandIn(name, withoutGlobalFlags(args), "a cluster change", "install", "upgrade", "uninstall", "delete", "rollback")
	case "terraform", "tofu", "terragrunt":
		positional := positionals(args)
		for i, p := range positional {
			if slices.Contains([]string{"apply", "destroy", "import", "taint", "untaint", "force-unlock"}, p) {
				return "an infrastructure change (" + name + " " + p + ")", true
			}
			if p == "state" && i+1 < len(positional) && slices.Contains([]string{"rm", "mv", "push", "replace-provider"}, positional[i+1]) {
				return "an infrastructure state change (" + name + " state " + positional[i+1] + ")", true
			}
		}
	case "pulumi":
		positional := positionals(args)
		if len(positional) > 0 && slices.Contains([]string{"up", "update", "destroy", "import", "refresh", "cancel"}, positional[0]) {
			return "an infrastructure change (pulumi " + positional[0] + ")", true
		}
		if len(positional) > 1 && (positional[0] == "stack" && positional[1] == "rm" ||
			positional[0] == "state" && slices.Contains([]string{"delete", "edit", "move", "rename", "unprotect"}, positional[1])) {
			return "an infrastructure state change (pulumi " + positional[0] + " " + positional[1] + ")", true
		}
	case "docker", "podman":
		return imageProduction(name, args)
	case "npm", "pnpm", "yarn", "bun", "cargo", "gem", "twine", "poetry", "dotnet", "mvn", "gradle", "gradlew", "uv", "flit", "hatch":
		positional := positionals(args)
		if len(positional) > 0 && slices.Contains([]string{"exec", "dlx", "x"}, positional[0]) {
			return later()
		}
		return packageProduction(name, args)
	case "doppler":
		positional := positionals(args)
		if len(positional) > 0 && positional[0] == "run" {
			return later()
		}
		if len(positional) > 1 && slices.Contains([]string{"secrets", "configs", "projects", "environments"}, positional[0]) &&
			slices.Contains([]string{"set", "delete", "upload", "create", "update", "rename", "clone", "lock", "unlock"}, positional[1]) {
			return "a secret or config change (doppler " + positional[0] + " " + positional[1] + ")", true
		}
	}
	return "", false
}

// positionals is args without its options. An option's value is kept, which
// only ever makes a command read as more of a change than it is.
func positionals(args []string) []string {
	var out []string
	for _, a := range args {
		if a != "" && !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

// dryRun reports a --dry-run, which changes nothing.
func dryRun(args []string) bool {
	return slices.Contains(args, "--dry-run")
}

// gitProduction is a git command that sends work to a remote or to other
// people: a push, a patch mailed out, or a commit sent to Subversion or
// Perforce. git's own options before the subcommand are skipped, with the
// value of each that takes one.
func gitProduction(args []string) (string, bool) {
	valued := []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path", "--attr-source"}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if slices.Contains(valued, args[i]) {
			i++
		}
		i++
	}
	if i >= len(args) {
		return "", false
	}
	sub, rest := args[i], args[i+1:]
	switch sub {
	case "push":
		if dryRun(rest) || slices.Contains(rest, "-n") {
			return "", false
		}
		return "git push", true
	case "send-email":
		return "git send-email", true
	case "svn", "p4":
		if len(rest) > 0 && (rest[0] == "dcommit" || rest[0] == "submit") {
			return "git " + sub + " " + rest[0], true
		}
	}
	return "", false
}

// ghWritesTo are the gh commands that change something on GitHub, by
// command group.
var ghWritesTo = map[string][]string{
	"pr": {"create", "merge", "close", "comment", "edit", "review", "reopen", "ready", "lock", "unlock",
		"update-branch", "revert"},
	"issue": {"create", "comment", "edit", "close", "reopen", "delete", "transfer", "lock", "unlock", "pin",
		"unpin", "develop"},
	"release":  {"create", "delete", "edit", "upload", "delete-asset"},
	"workflow": {"run", "enable", "disable"},
	"run":      {"cancel", "rerun", "delete"},
	"secret":   {"set", "delete", "remove"},
	"variable": {"set", "delete", "remove"},
	"repo":     {"create", "delete", "archive", "unarchive", "rename", "edit", "fork", "sync"},
	"label":    {"create", "edit", "delete", "clone"},
	"gist":     {"create", "edit", "delete", "rename"},
	"project": {"create", "edit", "delete", "close", "copy", "link", "unlink", "mark-template", "field-create",
		"field-delete", "item-add", "item-create", "item-edit", "item-delete", "item-archive"},
	"cache":   {"delete"},
	"ssh-key": {"add", "delete"},
	"gpg-key": {"add", "delete"},
}

// ghProduction is a gh command that changes something on GitHub.
func ghProduction(args []string) (string, bool) {
	i := ghWord(args, 0)
	if i < 0 {
		return "", false
	}
	group := args[i]
	if group == "api" {
		return ghAPIWrites(args[i+1:])
	}
	j := ghWord(args, i+1)
	if j < 0 {
		return "", false
	}
	action := args[j]
	if group == "repo" && (action == "deploy-key" || action == "autolink") {
		if k := ghWord(args, j+1); k >= 0 && slices.Contains([]string{"add", "create", "delete"}, args[k]) {
			return "gh repo " + action + " " + args[k], true
		}
		return "", false
	}
	if slices.Contains(ghWritesTo[group], action) {
		return "gh " + group + " " + action, true
	}
	return "", false
}

// ghWord is the index of the first word from start that is not one of gh's
// options or the value of -R, --repo or --hostname, or -1.
func ghWord(args []string, start int) int {
	for i := start; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-R" || a == "--repo" || a == "--hostname":
			i++
		case a == "" || strings.HasPrefix(a, "-"):
		default:
			return i
		}
	}
	return -1
}

// ghAPIWrites is a gh api request that is not a read: a method other than GET
// or HEAD, or, with none given, a field or request body, which make gh send a
// POST. A GraphQL POST is a write only when it could carry a mutation: a
// field that names one, reads a file, or is not literal, or a request body.
func ghAPIWrites(args []string) (string, bool) {
	method, endpoint := "", ""
	body := false
	var fields []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		flag, value, attached := strings.Cut(a, "=")
		valueAt := func() string {
			if attached {
				return value
			}
			if i++; i < len(args) {
				return args[i]
			}
			return ""
		}
		switch {
		case a == "-X" || flag == "--method":
			method = valueAt()
		case strings.HasPrefix(a, "-X"):
			method = a[2:]
		case a == "-f" || a == "-F" || flag == "--field" || flag == "--raw-field":
			fields = append(fields, valueAt())
		case strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F"):
			fields = append(fields, a[2:])
		case flag == "--input":
			body = true
			valueAt()
		case slices.Contains([]string{"-H", "-q", "-t", "-p"}, a) ||
			slices.Contains([]string{"--header", "--jq", "--template", "--preview", "--hostname", "--cache"}, flag):
			valueAt()
		case a == "" || strings.HasPrefix(a, "-"):
		case endpoint == "":
			endpoint = a
		}
	}
	method = strings.ToUpper(method)
	if method == "GET" || method == "HEAD" {
		return "", false
	}
	if method == "" {
		if !body && len(fields) == 0 {
			return "", false
		}
		if endpoint == "graphql" && !body && !slices.ContainsFunc(fields, func(f string) bool {
			return f == "" || strings.Contains(f, "=@") || strings.Contains(strings.ToLower(f), "mutation")
		}) {
			return "", false
		}
		method = "POST"
	}
	return strings.TrimSpace("gh api " + method + " " + endpoint), true
}

// vercelCommands are the vercel commands that do not deploy: vercel with any
// other first word, or none, deploys the directory.
var vercelCommands = []string{"dev", "env", "link", "list", "ls", "login", "logout", "logs", "inspect", "domains", "dns",
	"certs", "project", "projects", "pull", "build", "alias", "bisect", "git", "help", "init", "whoami", "switch",
	"teams", "open", "secrets", "integration", "telemetry", "cache", "target"}

// cloudProduction is a cloud CLI's change, as the danger list reads it, and
// the deploys and settings it would not name: vercel deploys unless told to
// do something else, railway up deploys, an add on a hosting CLI adds a
// domain, variable or add-on, and heroku and netlify write as topic:verb.
func cloudProduction(name string, args []string) (string, bool) {
	if what, ok := cloudWrites(name, args); ok {
		return what, ok
	}
	positional := positionals(args)
	if name == "vercel" && (len(positional) == 0 || !slices.Contains(vercelCommands, positional[0])) {
		return "a deploy (vercel)", true
	}
	if name == "railway" && len(positional) > 0 && positional[0] == "up" {
		return "a deploy (railway up)", true
	}
	hosting := slices.Contains([]string{"vercel", "netlify", "heroku", "railway"}, name)
	for _, p := range positional {
		verb := p
		if _, after, colon := strings.Cut(p, ":"); colon {
			verb = after
			if cloudWriteVerbs[verb] {
				return "a cloud change (" + name + " " + p + ")", true
			}
		}
		if hosting && verb == "add" {
			return "a cloud change (" + name + " " + p + ")", true
		}
	}
	return "", false
}

// imageProduction is an image push: docker push, an image or manifest push,
// a compose push, or a build told to push what it builds.
func imageProduction(name string, args []string) (string, bool) {
	positional := positionals(args)
	if len(positional) == 0 {
		return "", false
	}
	sub := positional[0]
	switch {
	case sub == "push":
		return "an image publish (" + name + " push)", true
	case slices.Contains([]string{"image", "manifest", "compose"}, sub) && len(positional) > 1 && positional[1] == "push":
		return "an image publish (" + name + " " + sub + " push)", true
	case sub == "build" || sub == "buildx":
		if slices.ContainsFunc(args, func(a string) bool { return a == "--push" || strings.Contains(a, "push=true") || a == "type=registry" }) {
			return "an image publish (" + name + " " + sub + " --push)", true
		}
	}
	return "", false
}

// packageProduction is a package publish, or a change to a published
// package's tags, owners or access. A --dry-run publishes nothing.
func packageProduction(name string, args []string) (string, bool) {
	if dryRun(args) {
		return "", false
	}
	positional := positionals(args)
	if len(positional) == 0 {
		return "", false
	}
	sub := positional[0]
	if slices.Contains([]string{"publish", "unpublish", "deprecate", "yank", "upload", "push", "deploy", "owner", "dist-tag", "access"}, sub) {
		return "a package publish (" + name + " " + sub + ")", true
	}
	// yarn and dotnet put the verb second: yarn npm publish, dotnet nuget push.
	if len(positional) > 1 && (sub == "npm" || sub == "nuget") && slices.Contains([]string{"publish", "push", "tag"}, positional[1]) {
		return "a package publish (" + name + " " + sub + " " + positional[1] + ")", true
	}
	return "", false
}

// productionPrefix is how many of command's words a remembered rule keeps:
// at least n, and for a production change, through the word that makes it
// one and an IAM call's operation. A dialog approval is read before the
// danger list, so remembering `aws s3 rm` as `aws s3` would also let an
// `aws s3 cp` upload through.
func productionPrefix(command string, words []string, n int) int {
	if _, ok := productionCommand(command, 0); !ok {
		return n
	}
	for ; n < len(words); n++ {
		if _, ok := productionCommand(strings.Join(words[:n], " "), 0); ok {
			break
		}
	}
	if words[n-1] == "iam" && n < len(words) && !strings.HasPrefix(words[n], "-") {
		n++
	}
	return n
}
