package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// The working line and a turn gate's held line come from one command, so
// the held line is always the newest, whatever else runs beside it. A fake
// executable stands in for the hook and writes what a held prompt writes.
func TestPromptSubmitCommandWritesWorkingBeforeTheHookSettlesIt(t *testing.T) {
	dir := t.TempDir()
	statusFile := filepath.Join(dir, "s.status")
	bin := filepath.Join(dir, "gi")
	script := "#!/bin/sh\n[ \"$1 $2\" = 'hook prompt-submit' ] || exit 1\nprintf 'idle " + HeldPromptEvent + "\\n' >> \"$" + EnvStatusFile + "\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", promptSubmitCommand())
	cmd.Env = append(tmuxtest.ScrubEnv(os.Environ()), EnvStatusFile+"="+statusFile, EnvExecutable+"="+bin, EnvSessionID+"=a1b2c3d4")
	cmd.Stdin = strings.NewReader(`{"prompt":"x"}`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, _ := os.ReadFile(statusFile)
	if got, want := string(raw), "working UserPromptSubmit\nidle "+HeldPromptEvent+"\n"; got != want {
		t.Fatalf("status log %q, want %q", got, want)
	}
}

func TestAppendHeldPromptRestsTheRow(t *testing.T) {
	m := NewManager(t.TempDir())
	if err := m.Write("x1", status.Working); err != nil {
		t.Fatal(err)
	}
	if err := AppendHeldPrompt(m.StatusFile("x1")); err != nil {
		t.Fatal(err)
	}
	if state, ok := m.Read("x1"); !ok || state != status.Idle {
		t.Fatalf("status %q, want idle", state)
	}
	if err := AppendHeldPrompt(""); err != nil {
		t.Fatalf("no status file: %v", err)
	}
}

// A held prompt's working line is not a turn; any other working line is.
func TestRanTurnSkipsAHeldPrompt(t *testing.T) {
	held := []Event{{status.Working, "UserPromptSubmit"}, {status.Idle, HeldPromptEvent}}
	for _, tc := range []struct {
		name   string
		events []Event
		want   bool
	}{
		{"held prompt", held, false},
		{"turn that ran", []Event{{status.Working, "UserPromptSubmit"}, {status.Working, "PostToolUse"}, {status.Finished, "Stop"}}, true},
		{"held then a turn", append(append([]Event{}, held...), Event{status.Working, "UserPromptSubmit"}, Event{status.Finished, "Stop"}), true},
		{"working line alone", []Event{{status.Working, "UserPromptSubmit"}}, true},
		{"nothing", nil, false},
	} {
		if got := RanTurn(tc.events); got != tc.want {
			t.Errorf("%s: RanTurn = %v, want %v", tc.name, got, tc.want)
		}
	}
}
