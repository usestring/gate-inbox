package debugserver

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// Off is the default, and costs nothing: no directory, no goroutine.
func TestProfilesAreOffUnlessADirectoryIsNamed(t *testing.T) {
	p, err := StartProfiles("  ", "")
	if err != nil || p != nil {
		t.Fatalf("StartProfiles with no directory = %v, %v; want nothing", p, err)
	}
	if p.Dir() != "" {
		t.Fatalf("Dir = %q, want none", p.Dir())
	}
	p.Close()
}

// A CPU profile every few seconds would be profiling all the time, which is
// a different thing from a record kept in the background.
func TestProfilesRefuseAnIntervalTooShortOrUnreadable(t *testing.T) {
	for _, every := range []string{"10s", "soon"} {
		if p, err := StartProfiles(t.TempDir(), every); err == nil {
			p.Close()
			t.Fatalf("StartProfiles every %q was accepted", every)
		}
	}
	p, err := StartProfiles(filepath.Join(t.TempDir(), "made"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Every() != defaultEvery {
		t.Fatalf("Every = %v, want the default %v", p.Every(), defaultEvery)
	}
	if info, err := os.Stat(p.Dir()); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("profile directory = %v, %v; want it made private", info, err)
	}
}

// One round leaves a whole CPU profile and a whole heap profile under names
// that sort by time, and nothing half-written beside them.
func TestARoundWritesACPUAndAHeapProfile(t *testing.T) {
	dir := t.TempDir()
	p := &Profiles{dir: dir, stop: make(chan struct{})}
	now := time.Date(2026, 12, 6, 7, 30, 0, 0, time.UTC)
	if !p.round(now, 50*time.Millisecond) {
		t.Fatal("the round reported itself interrupted")
	}
	for _, name := range []string{"cpu-20261206T073000Z.pprof", "heap-20261206T073000Z.pprof"} {
		assertProfile(t, filepath.Join(dir, name))
	}
	assertNoTemporaries(t, dir)
}

// Only one CPU profile can run in a process. A round that finds an operator
// already pulling one leaves theirs alone, and still writes the heap.
func TestARoundLeavesSomebodyElsesCPUProfileAlone(t *testing.T) {
	var theirs bytes.Buffer
	if err := pprof.StartCPUProfile(&theirs); err != nil {
		t.Skipf("a CPU profile is already running: %v", err)
	}
	defer pprof.StopCPUProfile()
	dir := t.TempDir()
	p := &Profiles{dir: dir, stop: make(chan struct{})}
	now := time.Date(2026, 12, 6, 7, 30, 0, 0, time.UTC)
	if !p.round(now, 10*time.Millisecond) {
		t.Fatal("the round reported itself interrupted")
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu-20261206T073000Z.pprof")); !os.IsNotExist(err) {
		t.Fatalf("a CPU profile was written while another was running: %v", err)
	}
	assertProfile(t, filepath.Join(dir, "heap-20261206T073000Z.pprof"))
	assertNoTemporaries(t, dir)
}

// A week is kept, and pruning touches only the files profiling wrote.
func TestPruneRemovesOnlyOldProfilesItWrote(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-8 * 24 * time.Hour)
	files := map[string]time.Time{
		"cpu-old.pprof":       old,
		"heap-old.pprof":      old,
		".profile-123.pprof":  old,
		"cpu-new.pprof":       time.Now(),
		"somebody-else.pprof": old,
		"notes.txt":           old,
	}
	for name, at := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, time.Now().Add(-keepFor))
	for name := range files {
		_, err := os.Stat(filepath.Join(dir, name))
		gone := os.IsNotExist(err)
		want := name == "cpu-old.pprof" || name == "heap-old.pprof" || name == ".profile-123.pprof"
		if gone != want {
			t.Errorf("%s: removed = %v, want %v", name, gone, want)
		}
	}
}

// Quitting the board must not wait out a CPU profile, and must not leave
// the one it cut short behind as if it were whole.
func TestCloseCutsACPUProfileShort(t *testing.T) {
	dir := t.TempDir()
	p := startProfiles(dir, 10*time.Millisecond, time.Hour)
	time.Sleep(200 * time.Millisecond)
	closed := make(chan struct{})
	go func() {
		p.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited out the CPU profile")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "cpu-") {
			t.Errorf("a cut-short CPU profile was kept: %s", entry.Name())
		}
	}
	assertNoTemporaries(t, dir)
}

func assertProfile(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("profile not written: %v", err)
	}
	// pprof writes gzip-compressed protobuf.
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatalf("%s is not a pprof profile (%d bytes)", filepath.Base(path), len(raw))
	}
}

func assertNoTemporaries(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".profile-") {
			t.Errorf("a temporary file was left behind: %s", entry.Name())
		}
	}
}
