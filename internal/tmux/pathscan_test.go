package tmux

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pathLine is one line of a path listing as tmux writes it.
func pathLine(mark, pane, pid, session, path string) string {
	return mark + pane + " " + pid + " " + session + " " + mark + path + "\n"
}

// A session name may hold spaces, and an adopted target may name its
// session, so the name is read whole up to the second mark. The manager's
// own names hold none, so one with a space is never read as managed.
func TestPathListingReadsASessionNameWithSpaces(t *testing.T) {
	const mark = "feedf00d "
	out := pathLine(mark, "%1", "100", "my session", "/work") +
		pathLine(mark, "%2", "200", "gi_aaaa extra", "/managed lookalike") +
		pathLine(mark, "%3", "300", "gi_bbbb", "/work/b")
	panes := parsePathListing(out, mark)
	index := indexPanes(panes)
	if got, ok := index["my session"]; !ok || got.pid != 100 || got.path != "/work" {
		t.Errorf("session named with a space = %+v, %v", got, ok)
	}
	scan := managedScan(panes)
	if len(scan.PIDs) != 1 || scan.PIDs["bbbb"] != 300 || scan.Paths["bbbb"] != "/work/b" {
		t.Errorf("managed = pids %v, paths %v; want only bbbb", scan.PIDs, scan.Paths)
	}
}

// A directory's line break must not shorten another pane's answer or add a
// pane of its own, for an adopted lookup as for a managed one.
func TestPathListingDropsADirectoryBrokenAcrossLines(t *testing.T) {
	const mark = "feedf00d "
	out := pathLine(mark, "%1", "100", "user", "/evil\n%9 900 victim x /x") +
		pathLine(mark, "%2", "200", "user", "/work/ends in a space ")
	index := indexPanes(parsePathListing(out, mark))
	if _, ok := index["%9"]; ok {
		t.Errorf("a pane named only inside a directory was indexed: %+v", index["%9"])
	}
	if _, ok := index["victim"]; ok {
		t.Errorf("a session named only inside a directory was indexed")
	}
	if got := index["%1"]; got.pid != 100 || got.path != "" {
		t.Errorf("%%1 = %+v, want its pid and no directory", got)
	}
	if got := index["%2"]; got.path != "/work/ends in a space " {
		t.Errorf("%%2 path = %q, want the trailing space kept", got.path)
	}
	// A session answers with its first pane, even when that pane's
	// directory could not be read.
	if got := index["user"]; got.id != "%1" {
		t.Errorf("session user = %+v, want its first pane", got)
	}
}

// A session name broken across lines leaves its pane findable by id, as the
// old adopted listing did, and never makes it a managed session.
func TestPathListingKeepsThePaneOfABrokenSessionName(t *testing.T) {
	const mark = "feedf00d "
	out := mark + "%1 100 gi_aaaa\nrest " + mark + "/work\n" + pathLine(mark, "%2", "200", "gi_bbbb", "/b")
	panes := parsePathListing(out, mark)
	if got := indexPanes(panes)["%1"]; got.pid != 100 || got.path != "" {
		t.Errorf("%%1 = %+v, want its pid and no directory", got)
	}
	if scan := managedScan(panes); len(scan.PIDs) != 1 || scan.PIDs["bbbb"] != 200 {
		t.Errorf("managed = %v, want only bbbb", scan.PIDs)
	}
}

// A target that names a pane id finds that pane, whatever a session on the
// same server happens to be called.
func TestPaneIDIsNeverShadowedByASessionName(t *testing.T) {
	const mark = "feedf00d "
	out := pathLine(mark, "%1", "100", "%2", "/a") + pathLine(mark, "%2", "200", "other", "/b")
	if got := indexPanes(parsePathListing(out, mark))["%2"]; got.pid != 200 {
		t.Errorf("%%2 = %+v, want pane %%2 itself", got)
	}
}

// One session list costs one list-panes per server it reads, and no
// display-message: the adopted pane beside the managed ones comes from
// the managed listing, and a pane-id target's directory from its own.
// A session-named target is the exception, since only tmux knows which
// of the session's panes is active.
func TestPathScanListsEachServerOnce(t *testing.T) {
	driver := requireTmux(t)
	managed := uniqueID("pathscan")
	if err := driver.Create(managed, "/tmp", "cat", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(managed) })
	ownSession := uniqueID("ownadopt")
	if out, err := tmuxOn(testSocket, "new-session", "-d", "-s", ownSession, "-c", "/", "-x", "80", "-y", "24", "cat").CombinedOutput(); err != nil {
		t.Fatalf("own new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxOn(testSocket, "kill-session", "-t", ownSession).Run() })
	ownPane := paneField(t, testSocket, ownSession, "#{pane_id}")
	socket, panes := foreignServer(t)

	ownID, farID, namedID := uniqueID("own"), uniqueID("far"), uniqueID("named")
	adopt(t, driver, ownID, testSocket, ownPane)
	adopt(t, driver, farID, socket, panes[1])
	adopt(t, driver, namedID, socket, "user")

	// The direct client forks a display-message for a server's version the
	// first time this process meets that server. That is once per server,
	// not once per scan, so a first scan pays it before the count starts.
	if _, err := driver.ScanPanesWithPaths(); err != nil {
		t.Fatalf("first ScanPanesWithPaths: %v", err)
	}
	ResetExecCounts()
	scan, err := driver.ScanPanesWithPaths()
	if err != nil {
		t.Fatalf("ScanPanesWithPaths: %v", err)
	}
	// A read the direct client carries is still a tmux call, so the count
	// is forks and direct reads together.
	counts := ExecCounts()
	for verb, n := range DirectCounts() {
		counts[verb] += n
	}
	if counts["list-panes"] != 2 || counts["display-message"] != 0 {
		t.Errorf("one scan of two servers ran list-panes %d times and display-message %d; want 2 and 0",
			counts["list-panes"], counts["display-message"])
	}

	tmp, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{ownID: "/", farID: tmp} {
		if got, ok := scan.AdoptedPaths[id]; !ok || got != want {
			t.Errorf("AdoptedPaths[%s] = %q, %v; want %q", id, got, ok, want)
		}
	}
	if path, ok := scan.AdoptedPaths[namedID]; ok {
		t.Errorf("AdoptedPaths[%s] = %q; a session-named target's active pane is not in the listing", namedID, path)
	}
	for _, id := range []string{ownID, farID, namedID} {
		if _, ok := scan.PIDs[id]; !ok {
			t.Errorf("adopted %s missing from PIDs %v", id, scan.PIDs)
		}
		if path, ok := scan.Paths[id]; ok {
			t.Errorf("Paths[%s] = %q; Paths holds managed sessions only", id, path)
		}
	}
	if scan.Paths[managed] != tmp {
		t.Errorf("Paths[%s] = %q, want %q", managed, scan.Paths[managed], tmp)
	}
	if want := paneField(t, testSocket, ownPane, "#{pane_pid}"); want != strconv.Itoa(scan.PIDs[ownID]) {
		t.Errorf("PIDs[%s] = %d, want the own-server pane's pid %s", ownID, scan.PIDs[ownID], want)
	}
}

// The path scan keeps the liveness scan's safety: a server that answered and
// did not name a pane makes it gone, and a listing that failed names nothing
// gone and fails the scan with an error naming the server.
func TestPathScanFailsLikeTheLivenessScan(t *testing.T) {
	const adoptedSocket = "borrowed-server"
	const id = "borrowed"

	answers := fakeTmux(t, hangingOn("nothing-hangs-here"))
	adopt(t, answers, id, adoptedSocket, "%7")
	scan, err := answers.ScanPanesWithPaths()
	if err != nil {
		t.Fatalf("ScanPanesWithPaths() over a server that answered: %v", err)
	}
	if !scan.Gone[id] {
		t.Fatalf("a server that answered and did not name %s left it out of Gone: %+v", id, scan)
	}

	fails := fakeTmux(t, "case \" $* \" in\n  *\" -L "+adoptedSocket+" \"*) echo 'tmux: server exited unexpectedly' >&2; exit 1;;\nesac\nexit 0\n")
	adopt(t, fails, id, adoptedSocket, "%7")
	scan, err = fails.ScanPanesWithPaths()
	if err == nil || !strings.Contains(err.Error(), "tmux list-panes on "+adoptedSocket+": ") || len(scan.Gone) != 0 {
		t.Fatalf("a failed listing = %+v, %v; want an error naming %s and nothing gone", scan, err, adoptedSocket)
	}

	own := fakeTmux(t, "echo 'tmux: server exited unexpectedly' >&2\nexit 1\n")
	if _, err := own.ScanPanesWithPaths(); err == nil || !strings.HasPrefix(err.Error(), "tmux list-panes: ") {
		t.Fatalf("a failed own listing = %v; want an error under tmux list-panes", err)
	}
}

// A hung server fails the path scan with ErrTimeout and marks nothing gone,
// the safety that keeps a stuck server from archiving live sessions. It waits
// out the whole ScanTimeout (4 s), so -short skips it as it does the other
// wall-clock tests; CI runs it.
func TestPathScanAbandonsAHungServer(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out ScanTimeout")
	}
	const adoptedSocket = "borrowed-server"
	const id = "borrowed"
	hangs := fakeTmux(t, hangingOn(adoptedSocket))
	adopt(t, hangs, id, adoptedSocket, "%7")
	start := time.Now()
	scan, err := hangs.ScanPanesWithPaths()
	if !errors.Is(err, ErrTimeout) || scan.Gone[id] {
		t.Fatalf("a hung adopted server = %+v, %v; want %v and nothing gone", scan, err, ErrTimeout)
	}
	if elapsed := time.Since(start); elapsed > abandonedBy {
		t.Errorf("ScanPanesWithPaths() took %s, want it abandoned near %s", elapsed.Round(time.Millisecond), ScanTimeout)
	}
}
