package piext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type sandboxFixture struct {
	in      SandboxInput
	project string
}

// newSandboxFixture is a home with a Claude config dir, a git project under
// it, the board's hooks dir with the sandbox files written, and a tmp dir.
func newSandboxFixture(t *testing.T) sandboxFixture {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	project := filepath.Join(home, "src", "app")
	hooksDir := filepath.Join(root, "board", "hooks")
	for _, dir := range []string{filepath.Join(home, ".claude"), filepath.Join(project, ".git"), filepath.Join(project, "pkg"), filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureSandbox(hooksDir); err != nil {
		t.Fatal(err)
	}
	return sandboxFixture{
		project: project,
		in: SandboxInput{
			Cwd:        filepath.Join(project, "pkg"),
			Home:       home,
			ClaudeHome: filepath.Join(home, ".claude"),
			KeyDir:     filepath.Join(root, "board", "channel-keys"),
			HooksDir:   hooksDir,
			TmpDir:     filepath.Join(root, "tmp"),
			TmuxDirs:   []string{"/tmp/tmux-1000"},
			UID:        1000,
		},
	}
}

func writeSettings(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxPlanInheritsClaudeSettingsAndDeniesTheKeyDir(t *testing.T) {
	f := newSandboxFixture(t)
	writeSettings(t, filepath.Join(f.in.ClaudeHome, "settings.json"), `{"sandbox":{
		"network":{"allowedDomains":["github.com"],"allowAllUnixSockets":true},
		"filesystem":{"denyRead":["~/.ssh"],"allowWrite":["~/.cache/go-build","debug"]}}}`)
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.json"), `{"sandbox":{
		"network":{"allowedDomains":["proxy.golang.org","github.com"],"allowUnixSockets":["/var/run/docker.sock","/tmp/tmux-1000/default","/x/tmux-1000"]},
		"filesystem":{"allowWrite":["../worktrees","//opt/out"],"denyWrite":["./secrets"]}}}`)
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.local.json"), `{"sandbox":{"filesystem":{"allowRead":["`+f.in.KeyDir+`/caller.key","/srv"]}}}`)
	trustFolder(t, f.in.Home, f.in.Cwd)

	plan := BuildSandboxPlan(f.in)
	if plan.Mode != SandboxOn || plan.Config == nil {
		t.Fatalf("plan = %+v", plan)
	}
	cfg := plan.Config
	home, project := f.in.Home, f.project
	want := RuntimeConfig{
		Network: RuntimeNetwork{
			AllowedDomains: []string{"github.com", "proxy.golang.org"},
			DeniedDomains:  []string{},
			// allowAllUnixSockets is dropped, and so is every tmux socket.
			AllowUnixSockets: []string{"/var/run/docker.sock"},
		},
		Filesystem: RuntimeFilesystem{
			DenyRead: []string{filepath.Join(home, ".ssh"), f.in.KeyDir, "/tmp/tmux-1000"},
			// An allowRead inside the key directory is dropped.
			AllowRead: []string{"/srv"},
			AllowWrite: []string{f.in.Cwd, f.in.TmpDir, filepath.Join(home, ".cache", "go-build"),
				filepath.Join(f.in.ClaudeHome, "debug"), filepath.Join(filepath.Dir(project), "worktrees"), "/opt/out"},
			DenyWrite: []string{filepath.Join(project, "secrets")},
		},
	}
	got, _ := json.Marshal(cfg)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Fatalf("config\n got %s\nwant %s", got, wantJSON)
	}
	if !plan.AllowUnsandboxed {
		t.Fatal("no file turned allowUnsandboxedCommands off, yet the plan refuses unsandboxed commands")
	}
	if !strings.HasPrefix(filepath.Base(plan.Runtime), "gate-inbox-pi-sandbox-runtime-") {
		t.Fatalf("runtime = %q", plan.Runtime)
	}
}

func TestSandboxPlanKeepsTheEscapeHatchShutOnceAnyFileShutsIt(t *testing.T) {
	f := newSandboxFixture(t)
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	f.in.ManagedFiles = []string{managed}
	writeSettings(t, managed, `{"sandbox":{"allowUnsandboxedCommands":false}}`)
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.local.json"), `{"sandbox":{"allowUnsandboxedCommands":true}}`)
	if plan := BuildSandboxPlan(f.in); plan.Mode != SandboxOn || plan.AllowUnsandboxed {
		t.Fatalf("plan = %+v", plan)
	}
}

// Go programs such as gh verify TLS through com.apple.trustd.agent, which the
// runtime opens only with enableWeakerNetworkIsolation; without it every gh
// call fails inside the sandbox and the model asks to run it outside.
func TestSandboxPlanInheritsWeakerNetworkIsolation(t *testing.T) {
	f := newSandboxFixture(t)
	user := filepath.Join(f.in.ClaudeHome, "settings.json")
	writeSettings(t, user, `{"sandbox":{"enableWeakerNetworkIsolation":true}}`)
	// A later file that does not mention it leaves the user's setting alone.
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.json"), `{"sandbox":{"network":{"allowedDomains":["github.com"]}}}`)
	plan := BuildSandboxPlan(f.in)
	if plan.Mode != SandboxOn || plan.Config == nil || !plan.Config.EnableWeakerNetworkIsolation {
		t.Fatalf("plan = %+v", plan)
	}
	// The runtime reads it as a top-level key of its config.
	raw, _ := json.Marshal(plan.Config)
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if top["enableWeakerNetworkIsolation"] != true {
		t.Fatalf("config %s does not set enableWeakerNetworkIsolation at the top level", raw)
	}

	// A later file that turns it off wins, as it does in Claude.
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	f.in.ManagedFiles = []string{managed}
	writeSettings(t, managed, `{"sandbox":{"enableWeakerNetworkIsolation":false}}`)
	if plan := BuildSandboxPlan(f.in); plan.Mode != SandboxOn || plan.Config.EnableWeakerNetworkIsolation {
		t.Fatalf("managed false: plan = %+v", plan)
	}

	// No file sets it: the key is left out, and the runtime keeps trustd shut.
	writeSettings(t, user, `{"sandbox":{}}`)
	writeSettings(t, managed, `{}`)
	plan = BuildSandboxPlan(f.in)
	if raw, _ := json.Marshal(plan.Config); strings.Contains(string(raw), "enableWeakerNetworkIsolation") {
		t.Fatalf("unset: config %s", raw)
	}
}

// Claude's sandbox lets a command reach the hosts its WebFetch rules allow as
// well as sandbox.network's. git over SSH through ssh.github.com is allowed
// that way, and without it every pi push failed and asked to leave the sandbox.
func TestSandboxPlanInheritsWebFetchHosts(t *testing.T) {
	f := newSandboxFixture(t)
	// A file with no sandbox object still contributes its WebFetch hosts.
	writeSettings(t, filepath.Join(f.in.ClaudeHome, "settings.json"), `{"permissions":{
		"allow":["WebFetch(domain:ssh.github.com)","WebFetch","WebFetch(https://docs.example/a)","WebFetch(domain:)","Bash(git status)"],
		"deny":["WebFetch(domain:blocked.example)"]}}`)
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.json"), `{"sandbox":{"network":{"allowedDomains":["github.com"]}},
		"permissions":{"allow":["WebFetch(domain:*.npmjs.org)"]}}`)
	trustFolder(t, f.in.Home, f.in.Cwd)
	plan := BuildSandboxPlan(f.in)
	if plan.Mode != SandboxOn || plan.Config == nil {
		t.Fatalf("plan = %+v", plan)
	}
	if got, want := plan.Config.Network.AllowedDomains, []string{"ssh.github.com", "github.com", "*.npmjs.org"}; !slices.Equal(got, want) {
		t.Fatalf("allowedDomains = %q, want %q", got, want)
	}
	if got, want := plan.Config.Network.DeniedDomains, []string{"blocked.example"}; !slices.Equal(got, want) {
		t.Fatalf("deniedDomains = %q, want %q", got, want)
	}
}

func TestSandboxPlanKeepsOperationRuleWrappersUnwritable(t *testing.T) {
	f := newSandboxFixture(t)
	root := filepath.Dir(f.in.Home)
	// Denials of resolved paths use the spelling the sandbox matches, which
	// differs from the temp dir's on macOS, where the temp dir is behind a link.
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	// A tools checkout that is a submodule, so it has a .git file, reached
	// through a linked skill directory, as installed skills usually are.
	tools := filepath.Join(root, "tools")
	writeSettings(t, filepath.Join(tools, ".git"), "gitdir: ../.git/modules/tools\n")
	writeSettings(t, filepath.Join(tools, "skills", "pr", "scripts", "create.sh"), "#!/bin/sh\n")
	skills := filepath.Join(f.in.Home, ".agents", "skills")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(tools, "skills", "pr"), filepath.Join(skills, "pr")); err != nil {
		t.Fatal(err)
	}
	// A wrapper in the session's own repository.
	writeSettings(t, filepath.Join(f.project, "bin", "linear.sh"), "#!/bin/sh\n")
	f.in.Wrappers = []string{
		filepath.Join(skills, "pr", "scripts", "create.sh"),
		filepath.Join(f.project, "bin", "linear.sh"),
		filepath.Join(f.in.Home, "gone", "deeper", "create.sh"),
		"bin/relative.sh",
		"",
	}
	plan := BuildSandboxPlan(f.in)
	if plan.Mode != SandboxOn || plan.Config == nil {
		t.Fatalf("plan = %+v", plan)
	}
	want := []string{
		// The whole tools checkout, whose other scripts the wrapper runs.
		filepath.Join(skills, "pr", "scripts", "create.sh"), filepath.Join(real, "tools"),
		// Denying the project would leave the session nowhere to write.
		filepath.Join(f.project, "bin", "linear.sh"), filepath.Join(real, "home", "src", "app", "bin"),
		// Nothing can be created where a missing wrapper would go.
		filepath.Join(f.in.Home, "gone", "deeper", "create.sh"), filepath.Join(real, "home", "gone"),
	}
	if got := plan.Config.Filesystem.DenyWrite; !slices.Equal(got, want) {
		t.Fatalf("denyWrite = %q\nwant %q", got, want)
	}
}

func TestSandboxPlanFailsClosed(t *testing.T) {
	cases := map[string]func(f *sandboxFixture){
		"a typo in the setting": func(f *sandboxFixture) { f.in.Setting = "of" },
		"a relative cwd":        func(f *sandboxFixture) { f.in.Cwd = "pkg" },
		"no key directory":      func(f *sandboxFixture) { f.in.KeyDir = "" },
		"an unparsable settings file": func(f *sandboxFixture) {
			writeSettings(t, filepath.Join(f.in.ClaudeHome, "settings.json"), `{"sandbox":`)
		},
		"a missing runtime": func(f *sandboxFixture) { f.in.HooksDir = t.TempDir() },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newSandboxFixture(t)
			mutate(&f)
			plan := BuildSandboxPlan(f.in)
			if plan.Mode != SandboxUnavailable || plan.Reason == "" || plan.Config != nil {
				t.Fatalf("plan = %+v", plan)
			}
		})
	}
}

func TestSandboxPlanOffOnlyWhenTheConfigSaysOff(t *testing.T) {
	f := newSandboxFixture(t)
	f.in.Setting = "off"
	if plan := BuildSandboxPlan(f.in); plan.Mode != SandboxOff {
		t.Fatalf("plan = %+v", plan)
	}
	f.in.Setting = "on"
	if plan := BuildSandboxPlan(f.in); plan.Mode != SandboxOn {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestTmuxSocketDirsNamesEveryServerThisSessionCouldReach(t *testing.T) {
	root := t.TempDir()
	custom := filepath.Join(root, "custom")
	inPane := filepath.Join(root, "pane")
	for _, dir := range []string{filepath.Join(custom, "tmux-1000"), inPane} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{
		"TMUX_TMPDIR": custom,
		"TMUX":        filepath.Join(inPane, "board") + ",4242,0",
	}
	got := TmuxSocketDirs(func(k string) string { return env[k] }, 1000)
	resolve := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }
	for _, want := range []string{resolve(filepath.Join(custom, "tmux-1000")), resolve(inPane)} {
		if !slices.Contains(got, want) {
			t.Fatalf("TmuxSocketDirs = %v, missing %s", got, want)
		}
	}
	for _, dir := range got {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("TmuxSocketDirs returned %s, which does not exist", dir)
		}
	}
}

func TestProjectRootStopsAtTheRepository(t *testing.T) {
	f := newSandboxFixture(t)
	// Settings above the repository are not the project's.
	writeSettings(t, filepath.Join(filepath.Dir(f.project), ".claude", "settings.json"), `{}`)
	if got := projectRoot(f.in.Cwd, f.in.Home); got != "" {
		t.Fatalf("projectRoot = %q, want none", got)
	}
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.json"), `{}`)
	if got := projectRoot(f.in.Cwd, f.in.Home); got != f.project {
		t.Fatalf("projectRoot = %q, want %q", got, f.project)
	}
}

func TestRuntimeBundleExportsTheSandboxManager(t *testing.T) {
	tail := string(runtimeSource[max(0, len(runtimeSource)-200):])
	if !strings.Contains(tail, " as SandboxManager}") {
		t.Fatalf("sandbox-runtime.mjs (%d bytes) does not end by exporting SandboxManager; rerun sandboxruntime/build.sh", len(runtimeSource))
	}
}

// A long TMPDIR would push the runtime's proxy socket past the unix path
// limit, so the private directory falls back to /tmp.
func TestPrivateTmpDirLeavesRoomForASocketPath(t *testing.T) {
	if got := privateTmpDir("/tmp", 1000); got != "/tmp/gate-inbox-pi-1000" {
		t.Errorf("short TMPDIR: %s", got)
	}
	long := filepath.Join(strings.Repeat("d", 40), strings.Repeat("e", 40))
	got := privateTmpDir(long, 1000)
	if got != "/tmp/gate-inbox-pi-1000" {
		t.Errorf("long TMPDIR: %s", got)
	}
	if sock := filepath.Join(got, "srt-mux-4194304-zz.sock"); len(sock) >= 104 {
		t.Errorf("socket path %s is %d bytes", sock, len(sock))
	}
}

// A decision the extension builds itself, as the bash tool does when the
// sandbox cannot start, names the command: without a title and block the
// dialog's command box is empty, and so is the preview the board relays, so
// the person would approve a run outside the sandbox without seeing it.
func TestTheExtensionsOwnAsksNameTheCommand(t *testing.T) {
	src := string(Source())
	calls := strings.Split(src, "await askUser(")[1:]
	if len(calls) == 0 {
		t.Fatal("the extension makes no ask of its own")
	}
	for _, call := range calls {
		decision, _, ok := strings.Cut(call, "\n          id,\n          ctx,\n        );")
		if !ok {
			t.Fatalf("an ask that does not pass the call id and context:\n%.300s", call)
		}
		if !strings.Contains(decision, `title: "Bash command",`) || !strings.Contains(decision, "block: input.command,") {
			t.Errorf("an ask without the command's title and block:\n%s", decision)
		}
	}
}
