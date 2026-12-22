package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The window command runs the launch shell through nice with the increment,
// still exec'd so the pane pid stays the shell, and a zero increment leaves
// the command exactly as it was.
func TestNicedRunsTheWindowCommandThroughNice(t *testing.T) {
	bin := niceBinary()
	if bin == "" {
		t.Skip("nice not installed")
	}
	run := launchShell{path: "/bin/sh"}.runScript("/tmp/gi-launch-x.sh")
	if got := niced(0, run); got != run {
		t.Fatalf("niced(0) = %q, want the command unchanged", got)
	}
	if got := niced(-3, run); got != run {
		t.Fatalf("niced(-3) = %q, want the command unchanged", got)
	}
	want := "exec " + ShellQuote(bin) + " -n 10 sh '/tmp/gi-launch-x.sh'"
	if got := niced(10, run); got != want {
		t.Fatalf("niced(10) = %q, want %q", got, want)
	}
	// Withheld variables are dropped before nice runs, so neither it nor
	// the shell it starts ever holds them.
	withheld := withholding(map[string]string{"GI_TEST_KEY": Withheld}, niced(10, run))
	if want := "exec env -u 'GI_TEST_KEY' " + ShellQuote(bin) + " -n 10 sh '/tmp/gi-launch-x.sh'"; withheld != want {
		t.Fatalf("withheld launch = %q, want %q", withheld, want)
	}
}

// A session Create launches runs its agent, and whatever the agent spawns,
// at the configured nice increment over the server; a terminal, made with no
// command, keeps the server's priority.
func TestCreateLaunchesTheAgentAtTheConfiguredNice(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("nice levels are read with ps on Linux and macOS")
	}
	if niceBinary() == "" {
		t.Skip("nice not installed")
	}
	driver := requireTmux(t)
	driver.SetLaunchNice(7)
	// Create starts the server when none runs yet, so the out-of-band read
	// of its priority comes after the agent's pane exists.

	out := filepath.Join(t.TempDir(), "nice")
	id := "nice" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	// The agent's own nice, then a child's, which must inherit it.
	command := "{ ps -o ni= -p $$; sh -c 'ps -o ni= -p $$'; } > " + ShellQuote(out+".tmp") + " && mv " + ShellQuote(out+".tmp") + " " + ShellQuote(out)
	if err := driver.Create(id, "/tmp", command, nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Kill(id) })
	var raw []byte
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(25 * time.Millisecond) {
		if raw, err = os.ReadFile(out); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the launch never ran its command: %v", err)
		}
	}
	server, err := strconv.Atoi(serverNice(t, driver))
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(min(server+7, 19))
	got := strings.Fields(string(raw))
	if len(got) != 2 || got[0] != want || got[1] != want {
		t.Fatalf("agent and child nice = %q, want both %s", got, want)
	}

	// A terminal is the operator's shell, not an agent.
	term := id + "t"
	if err := driver.Create(term, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Kill(term) })
	pid, err := driver.run("display-message", "-p", "-t", sessionName(term)+":", "#{pane_pid}")
	if err != nil {
		t.Fatal(err)
	}
	if ni := processNice(t, pid); ni != strconv.Itoa(server) {
		t.Fatalf("terminal nice = %s, want the server's %d", ni, server)
	}
}

// serverNice is the nice level of the tmux server the driver talks to.
func serverNice(t *testing.T, driver *Driver) string {
	t.Helper()
	pid, err := driver.run("display-message", "-p", "#{pid}")
	if err != nil {
		t.Fatal(err)
	}
	return processNice(t, pid)
}

func processNice(t *testing.T, pid string) string {
	t.Helper()
	out, err := exec.Command("ps", "-o", "ni=", "-p", strings.TrimSpace(pid)).Output()
	if err != nil {
		t.Fatalf("ps %s: %v", pid, err)
	}
	return strings.TrimSpace(string(out))
}
