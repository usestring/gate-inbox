package sessioncmd

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// BenchmarkRuntimeList is runtime.list, the build step of every whole-board
// listing, over 200 dead rows: no pane is running, so no row forks tmux and
// the numbers are the store read, the filters and the building of the
// result:
//
//   - all: a board page that keeps every row (limit 500);
//   - page: the first 50, the default limit;
//   - none: a status filter that keeps nothing.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkRuntimeList(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	start := time.Unix(1_765_000_000, 0)
	for i := range 200 {
		if err := st.CreateSession(store.Session{
			ID: fmt.Sprintf("bench%04d", i), Name: fmt.Sprintf("fleet %04d", i), Tool: "claude", Status: "dead",
			Cwd: fmt.Sprintf("/home/someone/board/%04d", i), Group: fmt.Sprintf("g%d", i%4),
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			b.Fatal(err)
		}
	}
	// A kept pane listing that answers for every row, refreshed each
	// iteration so the bench never forks tmux for a listing.
	scan := &boardScan{
		socket: "bench", at: time.Now(), gen: tmux.PaneGeneration(), ok: true,
		scan: tmux.PaneScan{
			PIDs: map[string]int{}, Paths: map[string]string{},
			AdoptedPaths: map[string]string{}, Gone: map[string]bool{},
		},
	}
	r := &runtime{store: st, cfg: config.Config{TmuxSocket: "bench"}, boardScan: scan}
	for _, tc := range []struct {
		name string
		opts ListOptions
		want int
	}{
		{"all", ListOptions{Limit: 500, IncludeArchived: true}, 200},
		{"page", ListOptions{Limit: DefaultSessionLimit}, 50},
		{"none", ListOptions{Limit: 500, Status: []string{"working"}}, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			refresh := func() {
				scan.mu.Lock()
				scan.at = time.Now()
				scan.mu.Unlock()
			}
			refresh()
			listed, err := r.list("", tc.opts)
			if err != nil || listed.Returned != tc.want {
				b.Fatalf("listed %d rows, want %d: %v", listed.Returned, tc.want, err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				refresh()
				if _, err := r.list("", tc.opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkBoardListShared is BoardList, the listing every board
// extension makes from its pass callback, over the same 200 dead rows:
//
//   - repeat: listed again with nothing written in between, the
//     back-to-back listings of one pass — after the first, answered
//     from the shared build;
//   - written: another handle commits between listings, so every
//     listing builds afresh.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkBoardListShared(b *testing.B) {
	s, writer := openSharedBoardList(b)
	opts := ListOptions{Limit: 500}
	refreshSharedScan(s)
	if listed, err := s.BoardList(opts); err != nil || listed.Returned != 200 {
		b.Fatalf("listed %d rows, want 200: %v", listed.Returned, err)
	}
	for _, written := range []bool{false, true} {
		name := "repeat"
		if written {
			name = "written"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if written {
					b.StopTimer()
					if err := writer.UpdateStatus("bench0000", "dead"); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				refreshSharedScan(s)
				if _, err := s.BoardList(opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
