package procsnap

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitForSnapshot reads a snapshot once its pipeline has finished writing.
func waitForSnapshot(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), EndMark) {
			return string(data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot %s never finished:\n%s", path, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// lineOf is the index of the snapshot line for pid, or -1.
func lineOf(lines []string, pid int) int {
	for i, line := range lines {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == strconv.Itoa(pid) {
			return i
		}
	}
	return -1
}

// A process started just before the signal is the likeliest sender, so it
// is listed above everything that was already running.
func TestTakeListsTheNewestProcessesFirst(t *testing.T) {
	older := os.Getpid()
	// ps's elapsed time is in whole seconds, so the two must differ by more.
	time.Sleep(1100 * time.Millisecond)
	newer := exec.Command("sleep", "30")
	if err := newer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = newer.Process.Kill()
		_ = newer.Wait()
	})

	path, err := Take(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitForSnapshot(t, path)
	if !strings.Contains(snapshot, "taken by pid "+strconv.Itoa(older)+" (test)") {
		t.Fatalf("the header does not name the taker and its reason:\n%s", snapshot)
	}
	lines := strings.Split(snapshot, "\n")
	at, was := lineOf(lines, newer.Process.Pid), lineOf(lines, older)
	if at < 0 || was < 0 {
		t.Fatalf("snapshot is missing pid %d or %d:\n%s", newer.Process.Pid, older, snapshot)
	}
	if at > was {
		t.Fatalf("pid %d (started later) is listed below pid %d:\n%s", newer.Process.Pid, older, snapshot)
	}
	if fields := strings.Fields(lines[at]); len(fields) < 11 || fields[1] != strconv.Itoa(older) || fields[len(fields)-2] != "sleep" {
		t.Fatalf("line = %q, want pid, ppid %d, pgid, user, elapsed, start and the command", lines[at], older)
	}
	if strings.Contains(snapshot, "ps -A -ww") {
		t.Fatalf("the snapshot lists its own pipeline:\n%s", snapshot)
	}
}

// Every gate-inbox process of a board dies together when something kills
// them all; they share one snapshot rather than each taking its own.
func TestTakeReusesASnapshotInTheSameWindow(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 12, 6, 18, 57, 0, 0, time.UTC)
	first, err := take(dir, "first", start)
	if err != nil {
		t.Fatal(err)
	}
	again, err := take(dir, "second", start.Add(Window-time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("a second signal in the window took %s, want the first's %s", again, first)
	}
	later, err := take(dir, "later", start.Add(Window))
	if err != nil {
		t.Fatal(err)
	}
	if later == first {
		t.Fatalf("a signal a window later reused %s", first)
	}
	waitForSnapshot(t, first)
	waitForSnapshot(t, later)
	if data, _ := os.ReadFile(first); strings.Contains(string(data), "(second)") {
		t.Fatalf("the reused snapshot was written twice:\n%s", data)
	}
}

func TestTakeKeepsOnlyTheNewestSnapshots(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	for i := range Kept + 5 {
		name := prefix + start.Add(time.Duration(i)*Window).Format("20060102T150405Z") + suffix
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, "gate-inbox.log")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	newest, err := take(dir, "test", start.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	waitForSnapshot(t, newest)
	matches, _ := filepath.Glob(filepath.Join(dir, prefix+"*"+suffix))
	if len(matches) != Kept {
		t.Fatalf("%d snapshots kept, want %d", len(matches), Kept)
	}
	// Twenty-five old ones and the new one: the six oldest go.
	named := func(i int) string {
		return filepath.Join(dir, prefix+start.Add(time.Duration(i)*Window).Format("20060102T150405Z")+suffix)
	}
	if _, err := os.Stat(named(5)); err == nil {
		t.Fatal("the sixth-oldest snapshot was kept")
	}
	if _, err := os.Stat(named(6)); err != nil {
		t.Fatalf("the oldest snapshot that should survive is gone: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("pruning removed a file that is not a snapshot: %v", err)
	}
}
