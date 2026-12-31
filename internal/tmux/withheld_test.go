package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// A withheld variable the tmux server holds reaches neither the agent nor
// the shell that runs it: a child can read its parent's environ, so an empty
// export over an inherited value would still leave it there to read.
func TestAWithheldVariableReachesNoProcessInThePane(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads the shell's environ from /proc")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	// The script's shell, and the shell tmux started it from.
	command := "{ env; echo ---; tr '\\0' '\\n' < /proc/$$/environ; tr '\\0' '\\n' < /proc/$PPID/environ; } > " + ShellQuote(out)
	env := map[string]string{"GI_TEST_KEY": Withheld, "GI_TEST_KEPT": "kept"}
	path := filepath.Join(dir, "launch.sh")
	run := launchShell{path: "/bin/true"}.runScript(path)
	// The launch shell's own command execs; one that did not must start too.
	for _, window := range []string{withholding(env, run), withholding(env, strings.TrimPrefix(run, "exec "))} {
		// Written for each run, since a launch script removes itself.
		if _, err := writeLaunchScript(path, env, command, "", launchShell{path: "/bin/true"}); err != nil {
			t.Fatal(err)
		}
		// tmux hands the window command to its default shell, from an
		// environment fixed when the server started.
		cmd := exec.Command("/bin/sh", "-c", window)
		cmd.Env = append(tmuxtest.Environ(), "GI_TEST_KEY=server-value")
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", window, err, raw)
		}
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	agent, shell, _ := strings.Cut(string(raw), "---")
	if strings.Contains(agent, "GI_TEST_KEY") || strings.Contains(shell, "GI_TEST_KEY") {
		t.Fatalf("the withheld variable reached the pane:\n%s", raw)
	}
	if !strings.Contains(agent, "GI_TEST_KEPT=kept") {
		t.Fatalf("an ordinary variable was lost:\n%s", raw)
	}
}

// A launch script holds the session's keys, so it removes itself as soon as
// its shell has it open, whether that shell runs it or sources it.
func TestALaunchScriptRemovesItself(t *testing.T) {
	// macOS keeps it in /usr/bin and has no /bin/true.
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	env := map[string]string{"GI_TEST_KEY": "secret"}
	for label, shell := range map[string]launchShell{
		"run":     {path: truePath},
		"sourced": {path: "/bin/sh", flags: []string{"-l"}},
	} {
		path := filepath.Join(dir, label+".sh")
		if _, err := writeLaunchScript(path, env, `echo "$GI_TEST_KEY" > `+ShellQuote(out), "", shell); err != nil {
			t.Fatal(err)
		}
		run := shell.runScript(path)
		if !shell.readsStartupFiles() {
			run = strings.TrimPrefix(run, "exec ")
		}
		cmd := exec.Command("/bin/sh", "-c", run)
		cmd.Env = tmuxtest.Environ()
		cmd.Stdin = strings.NewReader("")
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", label, err, raw)
		}
		if got, _ := os.ReadFile(out); strings.TrimSpace(string(got)) != "secret" {
			t.Fatalf("%s: the script did not run to its command: %q", label, got)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: the launch script is still on disk: %v", label, err)
		}
	}
}
