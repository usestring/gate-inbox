package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// A manager whose TMUX_TMPDIR is removed under it must not fall through to
// the server tmux would find in /tmp instead: with its directory gone, -L
// default is the operator's own server, which a board left running would
// keep polling through control clients of its own. Every call is refused
// before tmux runs.
//
// The tmux on PATH here is a fake that records being run, so a regression
// fails this test rather than reaching any real server.
func TestDriverRefusesTmuxOnceItsSocketDirIsGone(t *testing.T) {
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + ShellQuote(ran) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir := t.TempDir()
	t.Setenv("TMUX_TMPDIR", dir)

	d, err := NewWithSocket("gitest-gone")
	if err != nil {
		t.Fatalf("a driver under a live TMUX_TMPDIR: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	if got := socketPathFromEnv(DefaultSocket); !strings.HasPrefix(got, dir+string(filepath.Separator)) {
		t.Errorf("socketPathFromEnv(default) = %s, want it under the missing %s, not tmux's /tmp fallback", got, dir)
	}
	if _, err := d.run("list-sessions"); !errors.Is(err, tmuxguard.ErrSocketDirGone) {
		t.Errorf("run: %v, want ErrSocketDirGone", err)
	}
	if _, err := d.OpenPollControl(DefaultSocket); !errors.Is(err, tmuxguard.ErrSocketDirGone) {
		t.Errorf("OpenPollControl(default): %v, want ErrSocketDirGone", err)
	}
	if _, err := NewWithSocket("gitest-gone"); !errors.Is(err, tmuxguard.ErrSocketDirGone) {
		t.Errorf("NewWithSocket: %v, want ErrSocketDirGone", err)
	}
	if out, err := os.ReadFile(ran); err == nil {
		t.Fatalf("tmux ran with its socket directory gone:\n%s", out)
	}
}
