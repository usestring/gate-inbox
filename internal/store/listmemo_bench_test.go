package store

import (
	"fmt"
	"testing"
	"time"
)

// seedListMemoBench writes 200 live rows shaped like the perf gate's
// listing: 50 working, 150 dead.
func seedListMemoBench(b *testing.B) (*Store, string) {
	b.Helper()
	seed, path := openSharedStore(b)
	start := time.Unix(1_765_000_000, 0)
	for i := range 200 {
		status := "dead"
		if i < 50 {
			status = "working"
		}
		if err := seed.CreateSession(Session{
			ID: fmt.Sprintf("memo%04d", i), Name: fmt.Sprintf("fleet %04d", i), Tool: "claude", Status: status,
			Cwd: fmt.Sprintf("/home/someone/board/%04d", i), Group: fmt.Sprintf("g%d", i%4),
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			b.Fatal(err)
		}
	}
	return seed, path
}

// BenchmarkListMemoRead is ListSessionsWithoutInputs with the listing memo:
//
//   - repeat: listed again with nothing written in between, the back-to-back
//     listings a pass's extensions make — every listing after the first is
//     answered from the memo;
//   - written: another connection commits before every listing, so every
//     listing reads afresh and pays the validation query besides.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkListMemoRead(b *testing.B) {
	seed, path := seedListMemoBench(b)
	if err := seed.SeparateReads(); err != nil {
		b.Fatal(err)
	}
	writer, err := Open(path)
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
			if rows, err := seed.ListSessionsWithoutInputs(false); err != nil || len(rows) != 200 {
				b.Fatalf("listed %d rows, want 200: %v", len(rows), err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if written {
					b.StopTimer()
					if _, err := writer.db.Exec(`UPDATE sessions SET last_status_at = ? WHERE id = 'memo0006'`, i+1); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if _, err := seed.ListSessionsWithoutInputs(false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkListFullMemoRead is ListSessions behind its memo, the read
// the UI poller makes at the top of every pass and again mid-pass:
//
//   - repeat: listed again with nothing written in between — answered
//     from the memo;
//   - written: another connection commits before every listing, so
//     every listing reads afresh.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkListFullMemoRead(b *testing.B) {
	seed, path := seedListMemoBench(b)
	if err := seed.SeparateReads(); err != nil {
		b.Fatal(err)
	}
	writer, err := Open(path)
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
			if rows, err := seed.ListSessions(false); err != nil || len(rows) != 200 {
				b.Fatalf("listed %d rows, want 200: %v", len(rows), err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if written {
					b.StopTimer()
					if _, err := writer.db.Exec(`UPDATE sessions SET last_status_at = ? WHERE id = 'memo0006'`, i+1); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if _, err := seed.ListSessions(false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
