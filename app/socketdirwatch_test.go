package app

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

// A board whose TMUX_TMPDIR is removed under it is told to end, once.
func TestWatchSocketDirEndsTheBoardWhenItsDirGoes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_TMPDIR", dir)
	gone := make(chan error, 2)
	stop := watchSocketDir(10*time.Millisecond, func(err error) { gone <- err })
	defer stop()
	select {
	case err := <-gone:
		t.Fatalf("ended while its directory was still there: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-gone:
		if !errors.Is(err, tmuxguard.ErrSocketDirGone) {
			t.Fatalf("ended with %v, want ErrSocketDirGone", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the board was never told its TMUX_TMPDIR is gone")
	}
	select {
	case err := <-gone:
		t.Fatalf("told twice: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}
