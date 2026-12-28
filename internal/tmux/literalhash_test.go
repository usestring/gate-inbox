package tmux

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tmux reads a session's start directory and a run-shell command as formats,
// so a # in either has to reach it as a literal # and not as a format or a
// #() job.
func TestCreateAndRunOutsidePaneKeepHashLiteral(t *testing.T) {
	driver := requireTmux(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "x#{session_name}#(true)##y")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := uniqueID("hash")
	if err := driver.Create(id, dir, "cat", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	if got, _ := driver.LivePaneDir(id); got != dir {
		t.Errorf("pane opened in %q, want %q", got, dir)
	}

	out := filepath.Join(base, "out")
	if err := driver.RunOutsidePane(id, "printf %s '#{session_name}#(echo job)' > "+ShellQuote(out)); err != nil {
		t.Fatalf("RunOutsidePane: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(out)
		if err == nil && len(raw) > 0 {
			if got := string(raw); got != "#{session_name}#(echo job)" {
				t.Errorf("run-shell ran %q, want the # kept literal", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run-shell wrote nothing: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTmuxLiteral(t *testing.T) {
	for in, want := range map[string]string{"": "", "/a/b": "/a/b", "a#b##c#{x}": "a##b####c##{x}"} {
		if got := tmuxLiteral(in); got != want {
			t.Errorf("tmuxLiteral(%q) = %q, want %q", in, got, want)
		}
	}
}
