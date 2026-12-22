package hooks

import (
	"bytes"
	"os"
	"testing"
	"time"
)

// countingReads is a CompactWindows over m that counts its file reads.
func countingReads(m *Manager) (*CompactWindows, map[string]int) {
	reads := map[string]int{}
	c := m.CompactWindows()
	c.read = func(path string) ([]byte, error) {
		reads[path]++
		return os.ReadFile(path)
	}
	return c, reads
}

// age backdates path past the racy window, as a file written before this
// pass's stat would be.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func wantWindow(t *testing.T, c *CompactWindows, id string, want int) {
	t.Helper()
	got, err := c.Session(id)
	if err != nil || got != want {
		t.Fatalf("Session(%s) = %d, %v; want %d", id, got, err, want)
	}
}

// The board asks about every session every pass. A file nothing has touched
// is read once and served from memory after that; a write from another
// process, which replaces the file, is read on the next ask.
func TestCompactWindowsReadsASettingsFileOnlyWhenItChanges(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir)
	const id = "abc12345"
	path := m.SessionSettingsPath(id)
	c, reads := countingReads(m)

	wantWindow(t, c, id, 0)
	if reads[path] != 0 {
		t.Fatalf("a session with no file of its own was read %d times", reads[path])
	}

	if err := m.SetSessionCompactWindow(id, 300000); err != nil {
		t.Fatal(err)
	}
	age(t, path)
	for range 3 {
		wantWindow(t, c, id, 300000)
	}
	if reads[path] != 1 {
		t.Fatalf("an unchanged file was read %d times, want once", reads[path])
	}

	// Another process writes it: the priority command, or a launch.
	if err := NewManager(dir).SetSessionCompactWindow(id, 600000); err != nil {
		t.Fatal(err)
	}
	age(t, path)
	wantWindow(t, c, id, 600000)
	wantWindow(t, c, id, 600000)
	if reads[path] != 2 {
		t.Fatalf("a rewritten file was read %d times in all, want twice", reads[path])
	}

	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	age(t, path)
	_, want := m.SessionCompactWindow(id)
	if _, err := c.Session(id); err == nil || want == nil || err.Error() != want.Error() {
		t.Fatalf("a file that is not JSON read as %v, want %v", err, want)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	wantWindow(t, c, id, 0)
}

// A stat cannot tell a file from one rewritten in place within the same
// timestamp tick at the same size. A read of a file modified that close to
// its stat is never served again, so the rewrite is still seen.
func TestCompactWindowsRereadsASameSizeRewriteWithinOneTick(t *testing.T) {
	m := NewManager(t.TempDir())
	const id = "abc12345"
	path := m.SessionSettingsPath(id)
	if err := m.SetSessionCompactWindow(id, 300000); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	c, reads := countingReads(m)
	// The read lands a second after the write, however slow the runner.
	c.now = func() time.Time { return before.ModTime().Add(time.Second) }
	wantWindow(t, c, id, 300000)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := bytes.Replace(raw, []byte("300000"), []byte("600000"), 1)
	if err := os.WriteFile(path, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !unchanged(before, after) {
		t.Fatal("the rewrite changed the stat; the test is not exercising one tick")
	}
	wantWindow(t, c, id, 600000)

	// Once it has sat past the window, it is read once more and then held.
	age(t, path)
	wantWindow(t, c, id, 600000)
	n := reads[path]
	wantWindow(t, c, id, 600000)
	if reads[path] != n {
		t.Fatalf("a settled file was read again: %d reads, want %d", reads[path], n)
	}
}

func TestCompactWindowsReadsALaunchStampOnlyWhenItChanges(t *testing.T) {
	m := NewManager(t.TempDir())
	const id = "abc12345"
	stamp := m.launchedCompactPath(id)
	c, reads := countingReads(m)
	if got, ok := c.Launched(id); ok || got != 0 {
		t.Fatalf("a session that never launched has a launched window: %d, %v", got, ok)
	}
	if err := m.SetSessionCompactWindow(id, 300000); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordLaunchedCompactWindow(id); err != nil {
		t.Fatal(err)
	}
	age(t, stamp)
	for range 3 {
		if got, ok := c.Launched(id); !ok || got != 300000 {
			t.Fatalf("launched window = %d, %v; want 300000", got, ok)
		}
	}
	if reads[stamp] != 1 {
		t.Fatalf("an unchanged stamp was read %d times, want once", reads[stamp])
	}
	if err := m.SetSessionCompactWindow(id, 600000); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordLaunchedCompactWindow(id); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.Launched(id); !ok || got != 600000 {
		t.Fatalf("relaunched window = %d, %v; want 600000", got, ok)
	}
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.Launched(id); ok || got != 0 {
		t.Fatalf("a removed stamp still reads %d, %v", got, ok)
	}
	if _, ok := c.Launched("../x"); ok {
		t.Fatal("an id that is not one read a stamp")
	}
}

// A session the board stops asking about -- archived, deleted -- leaves no
// entry behind once a sweep has passed without it.
func TestCompactWindowsSweepForgetsWhatWasNotAskedAbout(t *testing.T) {
	m := NewManager(t.TempDir())
	c, reads := countingReads(m)
	for _, id := range []string{"aaaa1111", "bbbb2222"} {
		if err := m.SetSessionCompactWindow(id, 300000); err != nil {
			t.Fatal(err)
		}
		age(t, m.SessionSettingsPath(id))
		wantWindow(t, c, id, 300000)
	}
	c.Sweep()
	wantWindow(t, c, "aaaa1111", 300000)
	c.Sweep()
	if len(c.files) != 1 {
		t.Fatalf("%d entries after a sweep that asked about one session, want 1", len(c.files))
	}
	wantWindow(t, c, "bbbb2222", 300000)
	if got := reads[m.SessionSettingsPath("bbbb2222")]; got != 2 {
		t.Fatalf("a forgotten session's file was read %d times in all, want twice", got)
	}
}
