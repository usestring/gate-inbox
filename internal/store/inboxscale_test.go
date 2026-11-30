package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// The poll pass runs HeadMessages and LastDelivered every pass. Both once ran
// a correlated subquery per row, which SQLite planned as a scan of the whole
// inbox: invisible with a test's handful of rows, about half a second a pass
// with the sixteen thousand rows a busy board keeps. These tests seed a board
// with thousands of rows, so the answer is checked at a realistic size and
// the plan is checked for the shape that made it slow.

const scaleSessions, scaleRowsEach = 80, 50

// inboxAtScale writes sessions*rowsEach inbox rows straight into the table in
// one transaction: Enqueue's limits and per-call transaction would make the
// seeding the slow part. Each session's rows alternate delivered and waiting
// in a pattern that varies by session, so neither query can get the right
// answer by picking the first or last row it meets.
func inboxAtScale(t testing.TB, dir string, sessions, rowsEach int) *Store {
	t.Helper()
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO session_inbox
		(session_id, sender_id, sender_name, body, fingerprint, sent_at, delivered_at, subject)
		VALUES (?, 'other', 'other', ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < rowsEach; n++ {
		// Interleave sessions, as real traffic does, so a session's rows are
		// not contiguous ids.
		for i := 0; i < sessions; i++ {
			id := fmt.Sprintf("sess%03d", i)
			var delivered int64
			// Session i has every row delivered up to its own cut-off, then
			// a mix: some sessions end fully delivered, some with a queue.
			if n < rowsEach-i%7 || (n+i)%3 == 0 {
				delivered = int64(1_000_000 + n)
			}
			subject := fmt.Sprintf("subject %d", n)
			if delivered == 0 && (n+i)%2 == 0 {
				subject = QuietChildRestSubject(id)
			}
			if _, err := stmt.Exec(id, fmt.Sprintf("%s body %d", id, n), fmt.Sprintf("%s-%d", id, n),
				int64(n), delivered, subject); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return st
}

// wantHeadsAndLast reads every row and works out each session's oldest waiting and newest
// delivered message in Go, the slow way that cannot be wrong.
func wantHeadsAndLast(t *testing.T, st *Store) (heads, last map[string]int64) {
	t.Helper()
	rows, err := st.db.Query(`SELECT session_id, id, delivered_at, subject FROM session_inbox`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	heads, last = map[string]int64{}, map[string]int64{}
	for rows.Next() {
		var sid, subject string
		var id, delivered int64
		if err := rows.Scan(&sid, &id, &delivered, &subject); err != nil {
			t.Fatal(err)
		}
		if delivered == 0 {
			if Quiet(subject) {
				continue
			}
			if cur, ok := heads[sid]; !ok || id < cur {
				heads[sid] = id
			}
		} else if id > last[sid] {
			last[sid] = id
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return heads, last
}

func TestInboxBoardQueriesAtScale(t *testing.T) {
	st := inboxAtScale(t, tmuxtest.ScratchDir(t), scaleSessions, scaleRowsEach)
	wantHeads, wantLast := wantHeadsAndLast(t, st)
	if len(wantHeads) == 0 || len(wantHeads) == scaleSessions || len(wantLast) != scaleSessions {
		t.Fatalf("seed gave %d queued and %d delivered sessions; want some but not all queued, all delivered",
			len(wantHeads), len(wantLast))
	}

	heads, err := st.HeadMessages()
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != len(wantHeads) {
		t.Errorf("HeadMessages has %d sessions, want %d", len(heads), len(wantHeads))
	}
	for sid, id := range wantHeads {
		got := heads[sid]
		if got.ID != id || got.SessionID != sid || !strings.HasPrefix(got.Body, sid+" body ") {
			t.Errorf("HeadMessages[%s] = %d %q, want message %d", sid, got.ID, got.Body, id)
		}
	}

	last, err := st.LastDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if len(last) != len(wantLast) {
		t.Errorf("LastDelivered has %d sessions, want %d", len(last), len(wantLast))
	}
	for sid, id := range wantLast {
		got := last[sid]
		if got.ID != id || got.SessionID != sid || got.DeliveredAt.IsZero() || got.Subject == "" {
			t.Errorf("LastDelivered[%s] = %+v, want message %d", sid, got, id)
		}
	}
}

// The plan is what regresses silently: the answer stays right while the
// query goes from a millisecond to half a second. A correlated subquery, or a
// SCAN of the table proper rather than of the queue index, is the shape
// that did it.
func TestInboxBoardQueriesAvoidCorrelatedScans(t *testing.T) {
	st := inboxAtScale(t, tmuxtest.ScratchDir(t), 4, 4)
	if _, err := st.db.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []struct {
		name string
		sql  string
		args []any
	}{
		{"HeadMessages", headMessagesQuery, []any{len(quietRestPrefix), quietRestPrefix}},
		{"LastDelivered", lastDeliveredQuery, nil},
	} {
		rows, err := st.db.Query(`EXPLAIN QUERY PLAN `+query.sql, query.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan, "; ")
		if strings.Contains(joined, "CORRELATED") {
			t.Errorf("%s runs a correlated subquery per row: %s", query.name, joined)
		}
		if !strings.Contains(joined, "INDEX session_inbox_") {
			t.Errorf("%s does not use an inbox index: %s", query.name, joined)
		}
		for _, step := range plan {
			if strings.HasPrefix(step, "SCAN") && !strings.Contains(step, "INDEX") &&
				strings.Contains(step, "session_inbox") {
				t.Errorf("%s scans the inbox table itself: %s", query.name, joined)
			}
		}
	}
}

func BenchmarkHeadMessagesAtScale(b *testing.B) {
	st := inboxAtScale(b, b.TempDir(), 300, 60)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.HeadMessages(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLastDeliveredAtScale(b *testing.B) {
	st := inboxAtScale(b, b.TempDir(), 300, 60)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.LastDelivered(); err != nil {
			b.Fatal(err)
		}
	}
}
