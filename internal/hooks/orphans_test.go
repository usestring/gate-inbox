package hooks

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneOrphansTakesOnlyOldFilesOfDeletedSessions(t *testing.T) {
	dir := t.TempDir()
	manager := NewManager(dir)
	hooksDir := filepath.Dir(manager.StatusFile("x"))
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * OrphanGrace)
	write := func(name string, at time.Time) {
		t.Helper()
		path := filepath.Join(hooksDir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	gone := []string{"deadbeef.status.child-seg", "deadbeef.ask.json", "deadbeef.exit", "0123456789ab.conversation"}
	kept := []string{
		"cafef00d.status", "cafef00d.status.child-seg", "cafef00d.ask.json", // a live row
		"claude-settings-0a1b2c3d4e5f.json", "gate-inbox-mcp-claude.json", // shared files
		"abc.status",      // too short to be an id
		"DEADBEEF.status", // not lowercase hex
		"feedface",        // no suffix
	}
	for _, name := range gone {
		write(name, old)
	}
	for _, name := range kept {
		write(name, old)
	}
	write("0badf00d.status.child-seg", time.Now()) // deleted, but written within the grace
	kept = append(kept, "0badf00d.status.child-seg")
	if err := os.Mkdir(filepath.Join(hooksDir, "abcdef01.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, "abcdef01.d")

	removed, err := manager.PruneOrphans(map[string]bool{"cafef00d": true}, time.Now())
	if err != nil {
		t.Fatalf("PruneOrphans: %v", err)
	}
	if removed != len(gone) {
		t.Errorf("removed %d files, want %d", removed, len(gone))
	}
	for _, name := range gone {
		if _, err := os.Stat(filepath.Join(hooksDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep (err=%v)", name, err)
		}
	}
	for _, name := range kept {
		if _, err := os.Stat(filepath.Join(hooksDir, name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

// Two families put the session id second, not first: the launch stamp
// compact-launched.<id> and the session's own settings file
// claude-settings.<id>.json. The sweep took neither, so a board that had run
// for a month held 1,609 of them for sessions the store no longer had, over a
// quarter of a 5,912-file directory.
func TestPruneOrphansAlsoTakesTheLaunchStampAndSettingsOfADeletedSession(t *testing.T) {
	dir := t.TempDir()
	manager := NewManager(dir)
	hooksDir := filepath.Dir(manager.StatusFile("x"))
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * OrphanGrace)
	write := func(name string, at time.Time) {
		t.Helper()
		path := filepath.Join(hooksDir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	gone := []string{
		"compact-launched.deadbeef", "claude-settings.deadbeef.json",
		"compact-launched.0123456789ab", "claude-settings.0123456789ab.json", // the longer fallback id
	}
	kept := []string{
		// a live row reads both again when it is restored
		"compact-launched.cafef00d", "claude-settings.cafef00d.json",
		// the shared files and anything that only looks like the family
		"claude-settings.json", "claude-settings-0a1b2c3d4e5f.json",
		"compact-launched", "compact-launched.", "claude-settings..json",
		"compact-launched.abc", "claude-settings.abc.json", // too short to be an id
		// not lowercase hex, and no id in gone in another case, which a
		// case-insensitive filesystem would make the same file
		"compact-launched.FEEDFACE", "claude-settings.FEEDFACE.json",
		"compact-launched.deadbeef.bak", "claude-settings.deadbeef.json.tmp",
		"claude-settings.deadbeef.yaml", "claude-settings.deadbeef.json.d",
		// the session was deleted but is still writing: any fresh file of its
		// own says its agent is running, and its settings are not the board's
		// to take from under it
		"compact-launched.0badf00d", "claude-settings.0badf00d.json",
	}
	for _, name := range gone {
		write(name, old)
	}
	for _, name := range kept {
		write(name, old)
	}
	write("0badf00d.status", time.Now())
	kept = append(kept, "0badf00d.status")
	// A launch that has only just written its stamp has no row listed yet.
	write("compact-launched.f00dfeed", time.Now())
	write("claude-settings.f00dfeed.json", old)
	kept = append(kept, "compact-launched.f00dfeed", "claude-settings.f00dfeed.json")

	removed, err := manager.PruneOrphans(map[string]bool{"cafef00d": true}, time.Now())
	if err != nil {
		t.Fatalf("PruneOrphans: %v", err)
	}
	if removed != len(gone) {
		t.Errorf("removed %d files, want %d", removed, len(gone))
	}
	for _, name := range gone {
		if _, err := os.Stat(filepath.Join(hooksDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep (err=%v)", name, err)
		}
	}
	for _, name := range kept {
		if _, err := os.Stat(filepath.Join(hooksDir, name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

func TestPruneOrphansWithoutADirectoryIsANoOp(t *testing.T) {
	manager := NewManager(filepath.Join(t.TempDir(), "missing"))
	removed, err := manager.PruneOrphans(nil, time.Now())
	if err != nil || removed != 0 {
		t.Fatalf("PruneOrphans = %d, %v; want 0, nil", removed, err)
	}
}

// The sweep matches names, so a renamed prefix would quietly stop it taking
// anything. Both families are named by the manager's own path helpers, and
// the sweep has to recognise exactly what they produce.
func TestTheSweepRecognisesWhatTheManagerNamesPerSession(t *testing.T) {
	manager := NewManager(t.TempDir())
	for _, path := range []string{manager.SessionSettingsPath("deadbeef"), manager.launchedCompactPath("deadbeef")} {
		id, leading, ok := sessionOf(filepath.Base(path))
		if !ok || id != "deadbeef" || leading {
			t.Errorf("sessionOf(%q) = %q, %v, %v; want deadbeef, false, true", filepath.Base(path), id, leading, ok)
		}
	}
}

// The sweep runs on the board's event loop, and the first one after a long
// time found 1,609 files to take: a batch bounds how many one sweep unlinks,
// so a backlog drains over a few sweeps instead of stalling a frame.
func TestPruneOrphansTakesABoundedBatchPerSweepAndDrainsTheBacklog(t *testing.T) {
	manager := NewManager(t.TempDir())
	hooksDir := filepath.Dir(manager.StatusFile("x"))
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * OrphanGrace)
	total := 2*orphanBatch + 50
	for i := range total {
		// Half are the id-first kind and half the id-second, so the bound
		// holds across both phases of the sweep.
		name := "compact-launched." + fmt.Sprintf("%08x", 0x20000000+i)
		if i%2 == 0 {
			name = fmt.Sprintf("%08x", 0x20000000+i) + ".status"
		}
		path := filepath.Join(hooksDir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	left := func() int {
		entries, err := os.ReadDir(hooksDir)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}

	for sweep, want := range []int{total - orphanBatch, total - 2*orphanBatch, 0} {
		removed, err := manager.PruneOrphans(nil, time.Now())
		if err != nil {
			t.Fatalf("sweep %d: %v", sweep+1, err)
		}
		wantRemoved := min(orphanBatch, total-sweep*orphanBatch)
		if removed != wantRemoved || left() != want {
			t.Fatalf("sweep %d removed %d and left %d, want %d removed and %d left", sweep+1, removed, left(), wantRemoved, want)
		}
	}
}
