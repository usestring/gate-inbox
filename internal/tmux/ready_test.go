package tmux

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestReadyName(t *testing.T) {
	if !ReadyName(readyName("abcd1234")) {
		t.Fatal("a ready pane's name is not recognised")
	}
	if ReadyName(sessionName("abcd1234")) || managedName(readyName("abcd1234")) {
		t.Fatal("ready and managed names overlap")
	}
}

func TestReadyPaneLifecycle(t *testing.T) {
	driver, err := NewWithSocket(tmuxtest.Socket(t, "ready"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.CloseCaptureClients)
	stamp := strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	id, other := "ready"+stamp, "other"+stamp
	for _, each := range []string{id, other} {
		if err := driver.CreateReady(each, t.TempDir(), "exec cat", nil, 80, 24); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = driver.KillReady(each); driver.Kill(each) })
	}
	if !driver.ReadyExists(id) || driver.Exists(id) {
		t.Fatal("a ready pane must exist under its ready name only")
	}
	if managed, err := driver.managedSessions(); err != nil || len(managed) != 0 {
		t.Fatalf("ready panes listed as managed sessions: %v, %v", managed, err)
	}
	ids, err := driver.ReadyIDs()
	slices.Sort(ids)
	want := []string{id, other}
	slices.Sort(want)
	if err != nil || !slices.Equal(ids, want) {
		t.Fatalf("ReadyIDs = %v, %v; want %v", ids, err, want)
	}

	if err := driver.ClaimReady(id); err != nil {
		t.Fatal(err)
	}
	if driver.ReadyExists(id) || !driver.Exists(id) {
		t.Fatal("a claimed pane must exist under its managed name only")
	}
	if err := driver.ClaimReady(id); err == nil {
		t.Fatal("a second claim of one pane succeeded")
	}
	// KillReady leaves a claimed session alone.
	if ended, err := driver.KillReady(id); err != nil || ended || !driver.Exists(id) {
		t.Fatalf("KillReady ended a claimed session: ended %v, %v", ended, err)
	}
	if err := driver.CreateReady(id, t.TempDir(), "exec cat", nil, 80, 24); err == nil {
		t.Fatal("CreateReady opened a ready pane for a live managed session")
	}

	if ended, err := driver.KillReady(other); err != nil || !ended || driver.ReadyExists(other) {
		t.Fatalf("KillReady left the pane: ended %v, %v", ended, err)
	}
	if ids, _ := driver.ReadyIDs(); len(ids) != 0 {
		t.Fatalf("ReadyIDs after kill = %v", ids)
	}
}
