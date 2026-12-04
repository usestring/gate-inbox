package sessioncmd

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

func listings(calls []string) int {
	n := 0
	for _, call := range calls {
		if strings.Contains(call, "list-panes") {
			n++
		}
	}
	return n
}

// An extension lists the board and then reads the rows it watches, every
// pass. One pane listing answers all of it: on a board of sixty that was a
// listing per read, most of what the board forked.
func TestBoardReadsShareOnePaneListing(t *testing.T) {
	h := newSessionHarness(t)
	var ids []string
	for i := range 4 {
		child := childRunning(t, h, h.caller.ID, fmt.Sprintf("scan%03d", i), fmt.Sprintf("scan%03d", i), "ready\n", "cat %s; sleep 60")
		ids = append(ids, child.ID)
	}
	sessions, calls := countingSessions(t, h)
	if _, err := sessions.BoardList(ListOptions{}); err != nil {
		t.Fatalf("BoardList: %v", err)
	}
	for _, id := range ids {
		got, err := sessions.BoardGet(id)
		if err != nil {
			t.Fatalf("BoardGet: %v", err)
		}
		if !got.Running {
			t.Fatalf("%s read as not running", id)
		}
	}
	if _, err := sessions.BoardList(ListOptions{}); err != nil {
		t.Fatalf("BoardList: %v", err)
	}
	if n := listings(calls()); n != 1 {
		t.Fatalf("a list, four reads and a list forked %d pane listings, want 1:\n%s", n, strings.Join(calls(), "\n"))
	}
}

// A pane this process kills is gone from the next read at once, not a
// second later: the kill moves tmux.PaneGeneration, which the kept listing
// is checked against.
func TestBoardReadAfterAKillListsAfresh(t *testing.T) {
	h := newSessionHarness(t)
	keep := childRunning(t, h, h.caller.ID, "scan101", "keep", "ready\n", "cat %s; sleep 60")
	gone := childRunning(t, h, h.caller.ID, "scan102", "gone", "ready\n", "cat %s; sleep 60")
	sessions, _ := countingSessions(t, h)
	if _, err := sessions.BoardList(ListOptions{}); err != nil {
		t.Fatalf("BoardList: %v", err)
	}
	before := tmux.PaneGeneration()
	if err := h.driver.Kill(gone.ID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if tmux.PaneGeneration() == before {
		t.Fatalf("a kill-session left the pane generation at %d", before)
	}
	got, err := sessions.BoardGet(gone.ID)
	if err != nil {
		t.Fatalf("BoardGet: %v", err)
	}
	if got.Running {
		t.Fatalf("a killed pane read as running from the listing taken before the kill")
	}
	if still, err := sessions.BoardGet(keep.ID); err != nil || !still.Running {
		t.Fatalf("BoardGet of the kept pane = %+v, %v; want running", still, err)
	}
}

// A row the kept listing has never heard of was started after it -- by
// another process, which moves no generation here -- so a whole-board list
// lists afresh rather than calling the new row dead.
func TestBoardListListsAfreshForARowNewerThanTheListing(t *testing.T) {
	h := newSessionHarness(t)
	childRunning(t, h, h.caller.ID, "scan201", "first", "ready\n", "cat %s; sleep 60")
	sessions, calls := countingSessions(t, h)
	if _, err := sessions.BoardList(ListOptions{}); err != nil {
		t.Fatalf("BoardList: %v", err)
	}
	// Stands in for the other process: a kept listing that predates the row.
	sessions.boardScan.mu.Lock()
	kept := sessions.boardScan.scan
	sessions.boardScan.mu.Unlock()
	late := childRunning(t, h, h.caller.ID, "scan202", "late", "ready\n", "cat %s; sleep 60")
	sessions.boardScan.mu.Lock()
	sessions.boardScan.scan, sessions.boardScan.gen, sessions.boardScan.at = kept, tmux.PaneGeneration(), time.Now()
	sessions.boardScan.mu.Unlock()
	calls()
	list, err := sessions.BoardList(ListOptions{})
	if err != nil {
		t.Fatalf("BoardList: %v", err)
	}
	for _, sess := range list.Sessions {
		if sess.ID == late.ID && !sess.Running {
			t.Fatalf("a row started after the kept listing listed as not running")
		}
	}
}

func TestCoversSkipsRowsWithNoPane(t *testing.T) {
	scan := tmux.PaneScan{PIDs: map[string]int{"a": 1}, Gone: map[string]bool{"b": true}}
	rows := []store.Session{{ID: "a", Status: "working"}, {ID: "b", Status: "idle"}, {ID: "c", Status: "dead"}, {ID: "d", Status: "hibernating"}}
	if !covers(scan, rows) {
		t.Fatalf("covers = false for a listing that answers every row with a pane")
	}
	if covers(scan, append(rows, store.Session{ID: "e", Status: "idle"})) {
		t.Fatalf("covers = true for a live row the listing has never seen")
	}
}
