package sessioncmd

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/git"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// openSharedBoardList is a Sessions over a seeded board file, with the
// kept pane listing preset to answer for every row (all dead, none
// running), so a BoardList never forks tmux. The store it hands back is
// a second handle on the same file, for writes between listings.
func openSharedBoardList(t testing.TB) (*Sessions, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(sessionConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	start := time.Unix(1_765_000_000, 0)
	for i := range 200 {
		if err := st.CreateSession(store.Session{
			ID: fmt.Sprintf("bench%04d", i), Name: fmt.Sprintf("fleet %04d", i), Tool: "echoer", Status: "dead",
			Cwd: fmt.Sprintf("/home/someone/board/%04d", i), Group: fmt.Sprintf("g%d", i%4),
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := newSessions(dir, MCPVocabulary(), tmux.NewWithSocket, git.New)
	s.boardScan = boardScan{
		socket: cfg.TmuxSocket, at: time.Now(), gen: tmux.PaneGeneration(), ok: true,
		scan: tmux.PaneScan{
			PIDs: map[string]int{}, Paths: map[string]string{},
			AdoptedPaths: map[string]string{}, Gone: map[string]bool{},
		},
	}
	return s, st
}

func refreshSharedScan(s *Sessions) {
	s.boardScan.mu.Lock()
	s.boardScan.at = time.Now()
	s.boardScan.mu.Unlock()
}

func listSharedBoard(t *testing.T, s *Sessions, opts ListOptions) SessionList {
	t.Helper()
	refreshSharedScan(s)
	list, err := s.BoardList(opts)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A repeat listing in the same generation is the shared build, handed
// out as a copy: mutating what a caller was given — a row, its
// Permissions, the slice by appending — leaves the next listing as
// built, on hits as on the fill.
func TestBoardListSharesABuildAndCopies(t *testing.T) {
	s, _ := openSharedBoardList(t)
	opts := ListOptions{Limit: 500}
	first := listSharedBoard(t, s, opts)
	if first.Returned != 200 {
		t.Fatalf("first listing returned %d, want 200", first.Returned)
	}
	want := cloneSessionList(first)
	second := listSharedBoard(t, s, opts)
	if !reflect.DeepEqual(second, want) {
		t.Fatal("second listing differs from the first")
	}
	first.Sessions[0].Name = "changed"
	first.Sessions[0].Permissions = append(first.Sessions[0].Permissions, "changed")
	first.Sessions = append(first.Sessions, first.Sessions[0])
	second.Sessions[0].Name = "changed again"

	third := listSharedBoard(t, s, opts)
	if !reflect.DeepEqual(third, want) {
		t.Fatalf("listing after caller mutation differs: %+v", third.Sessions[0])
	}
}

// A write through another handle moves the generation and the next
// listing reads afresh, sharing included.
func TestBoardListSharedSeesWrites(t *testing.T) {
	s, writer := openSharedBoardList(t)
	opts := ListOptions{Limit: 500}
	if got := listSharedBoard(t, s, opts).Returned; got != 200 {
		t.Fatalf("listing returned %d, want 200", got)
	}
	if err := writer.CreateSession(store.Session{
		ID: "bench0200", Name: "fleet 0200", Tool: "echoer", Status: "dead",
		Cwd: "/home/someone/board/0200", Group: "g0",
	}); err != nil {
		t.Fatal(err)
	}
	if got := listSharedBoard(t, s, opts).Returned; got != 201 {
		t.Fatalf("after a create listing returned %d, want 201", got)
	}
	if err := writer.UpdateStatus("bench0000", "idle"); err != nil {
		t.Fatal(err)
	}
	listed := listSharedBoard(t, s, opts)
	for _, sess := range listed.Sessions {
		if sess.ID == "bench0000" && sess.Status != "idle" {
			t.Fatalf("bench0000 reads %q after a status write, want idle", sess.Status)
		}
	}
}

// Distinct filters keep distinct shared listings, pages included: the
// second page is keyed by its cursor and repeats as itself.
func TestBoardListSharedKeysFilters(t *testing.T) {
	s, _ := openSharedBoardList(t)
	page := ListOptions{Limit: 50}
	first := listSharedBoard(t, s, page)
	if first.Returned != 50 || first.Cursor == "" {
		t.Fatalf("first page = %d rows, cursor %q; want 50 and a cursor", first.Returned, first.Cursor)
	}
	if got := listSharedBoard(t, s, ListOptions{Limit: 500}).Returned; got != 200 {
		t.Fatalf("full listing returned %d, want 200", got)
	}
	rest := page
	rest.After = first.Cursor
	second := listSharedBoard(t, s, rest)
	if second.Returned != 50 || second.Sessions[0].ID == first.Sessions[0].ID {
		t.Fatalf("second page = %d rows starting %s, want 50 rows past the first page", second.Returned, second.Sessions[0].ID)
	}
	if again := listSharedBoard(t, s, rest); !reflect.DeepEqual(again, second) {
		t.Fatal("repeated second page differs from the first read of it")
	}
	if again := listSharedBoard(t, s, page); !reflect.DeepEqual(again, first) {
		t.Fatal("repeated first page differs after the full listing ran")
	}
}
