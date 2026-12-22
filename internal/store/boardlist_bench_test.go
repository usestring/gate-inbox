package store

import (
	"fmt"
	"testing"
	"time"
)

// seedBoardListBench writes a board shaped like the perf gate's: 50 live
// rows, 150 whose agent has exited and 300 filed away, each with the columns
// a launched Claude session fills in.
func seedBoardListBench(b *testing.B) (*Store, string) {
	b.Helper()
	seed, path := openSharedStore(b)
	start := time.Unix(1_765_000_000, 0)
	row := func(i int, id, status string) Session {
		return Session{
			ID: id, Name: fmt.Sprintf("fleet %s %04d", status, i), Tool: "claude", Status: status,
			Cwd: fmt.Sprintf("/home/someone/board/%04d", i), Group: fmt.Sprintf("g%d", i%4),
			CreatedAt:      start.Add(time.Duration(i) * time.Minute),
			AgentSessionID: fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i),
			TmuxSocket:     "gate-inbox", TmuxPaneID: fmt.Sprintf("%%%d", i),
			Model: "opus", Account: "work", Provider: "anthropic", Effort: "high",
		}
	}
	for i := range 50 {
		if err := seed.CreateSession(row(i, fmt.Sprintf("9ea7%04d", i), "working")); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 450 {
		id := fmt.Sprintf("dead%04d", i)
		if err := seed.CreateSession(row(50+i, id, "dead")); err != nil {
			b.Fatal(err)
		}
		if i >= 150 {
			if err := seed.SetArchived(id, true); err != nil {
				b.Fatal(err)
			}
		}
	}
	return seed, path
}

// BenchmarkBoardListRead is the store read under every whole-board listing,
// ListSessionsWithoutInputs on a board handle, on the perf gate's board:
//
//   - repeat: listed again with nothing written in between, which is most of
//     the listings a pass's extensions make back to back;
//   - written: another connection commits a status change before every
//     listing, so no listing can be answered from the one before.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkBoardListRead(b *testing.B) {
	_, path := seedBoardListBench(b)
	writer, err := connect(path)
	if err != nil {
		b.Fatal(err)
	}
	defer writer.Close()
	for _, written := range []bool{false, true} {
		name := "repeat"
		if written {
			name = "written"
		}
		b.Run(name, func(b *testing.B) {
			reader, err := Open(path)
			if err != nil {
				b.Fatal(err)
			}
			defer reader.Close()
			if rows, err := reader.ListSessionsWithoutInputs(false); err != nil || len(rows) != 200 {
				b.Fatalf("listed %d live rows, want 200: %v", len(rows), err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if written {
					b.StopTimer()
					if _, err := writer.db.Exec(`UPDATE sessions SET last_status_at = ? WHERE id = '9ea70006'`, i+1); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if _, err := reader.ListSessionsWithoutInputs(false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
