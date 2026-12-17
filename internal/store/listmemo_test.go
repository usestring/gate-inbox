package store

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"
)

// The listing memo answers a repeat from its kept rows, and what it hands
// out is a copy a caller may mutate without reaching the kept rows: the
// row, its lists, and the slice itself (a caller appends a filed row to
// the listing it was handed).
func TestListMemoRepeatsAndCopies(t *testing.T) {
	st, _ := openSharedStore(t)
	opening := sample("s01", "g")
	opening.MigrationID = "s02"
	opening.MigrationOpening = []string{"the opening"}
	for _, sess := range []Session{sample("s02", "g"), sample("s03", "g"), opening} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatalf("create %s: %v", sess.ID, err)
		}
	}
	first, err := st.ListSessionsWithoutInputs(false)
	if err != nil || len(first) != 3 {
		t.Fatalf("first listing = %d rows, %v; want 3", len(first), err)
	}
	var at int
	for i, sess := range first {
		if sess.ID == "s01" {
			at = i
		}
		if sess.PendingInputs == nil {
			t.Fatalf("row %s: PendingInputs is nil, want the empty non-nil list a scan leaves", sess.ID)
		}
	}
	first[at].Name = "changed"
	first[at].MigrationOpening[0] = "changed"
	first = append(first, first[at])

	second, err := st.ListSessionsWithoutInputs(false)
	if err != nil || len(second) != 3 {
		t.Fatalf("second listing = %d rows, %v; want 3", len(second), err)
	}
	if second[at].Name != opening.Name || !reflect.DeepEqual(second[at].MigrationOpening, opening.MigrationOpening) {
		t.Fatalf("memo row = %q %v, want %q %v", second[at].Name, second[at].MigrationOpening, opening.Name, opening.MigrationOpening)
	}
	// A hit hands out a copy too.
	second[at].MigrationOpening[0] = "changed again"
	third, err := st.ListSessionsWithoutInputs(false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(third[at].MigrationOpening, opening.MigrationOpening) {
		t.Fatalf("third listing opening = %v, want %v", third[at].MigrationOpening, opening.MigrationOpening)
	}
}

// A write through this handle, and through another handle on the same
// file, both move the counters and the next listing reads afresh — with
// the handle's own writer connection and with separated read connections.
func TestListMemoSeesWrites(t *testing.T) {
	for _, separated := range []bool{false, true} {
		name := "own writer"
		if separated {
			name = "separated reads"
		}
		t.Run(name, func(t *testing.T) {
			st, path := openSharedStore(t)
			if separated {
				if err := st.SeparateReads(); err != nil {
					t.Fatal(err)
				}
			}
			count := func() int {
				rows, err := st.ListSessionsWithoutInputs(false)
				if err != nil {
					t.Fatal(err)
				}
				return len(rows)
			}
			for _, id := range []string{"s01", "s02"} {
				if err := st.CreateSession(sample(id, "g")); err != nil {
					t.Fatal(err)
				}
			}
			if got := count(); got != 2 {
				t.Fatalf("listing = %d, want 2", got)
			}
			if err := st.CreateSession(sample("s03", "g")); err != nil {
				t.Fatal(err)
			}
			if got := count(); got != 3 {
				t.Fatalf("after own write listing = %d, want 3", got)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := other.CreateSession(sample("s04", "g")); err != nil {
				t.Fatal(err)
			}
			if got := count(); got != 4 {
				t.Fatalf("after other handle's write listing = %d, want 4", got)
			}
		})
	}
}

// The two listings are kept separately: asking for archived rows must not
// serve the unarchived answer, nor overwrite it.
func TestListMemoKeysIncludeArchived(t *testing.T) {
	st := newTestStore(t)
	for _, id := range []string{"s01", "s02"} {
		if err := st.CreateSession(sample(id, "g")); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetArchived("s02", true); err != nil {
		t.Fatal(err)
	}
	count := func(includeArchived bool) int {
		rows, err := st.ListSessionsWithoutInputs(includeArchived)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if got := count(false); got != 1 {
		t.Fatalf("unarchived listing = %d, want 1", got)
	}
	if got := count(true); got != 2 {
		t.Fatalf("all listing = %d, want 2", got)
	}
	if got := count(false); got != 1 {
		t.Fatalf("unarchived listing after all = %d, want 1", got)
	}
}

// The full listing memoises the same way: a repeat is answered from the
// kept rows, copies handed out — PendingInputs included, which the
// without-inputs read never carries — and the two reads keep separate
// slots, so neither serves the other's rows.
func TestListMemoFullRepeatsCopiesAndKeys(t *testing.T) {
	st := newTestStore(t)
	sess := sample("s01", "g")
	sess.PendingInputs = []string{"hello"}
	sess.LaunchPrompt = "the prompt"
	if err := st.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	first, err := st.ListSessions(false)
	if err != nil || len(first) != 1 {
		t.Fatalf("first full listing = %d rows, %v; want 1", len(first), err)
	}
	if first[0].LaunchPrompt != "the prompt" || !reflect.DeepEqual(first[0].PendingInputs, []string{"hello"}) {
		t.Fatalf("full listing = prompt %q pending %v, want the stored row", first[0].LaunchPrompt, first[0].PendingInputs)
	}
	first[0].PendingInputs[0] = "changed"
	first[0].LaunchPrompt = "changed"
	second, err := st.ListSessions(false)
	if err != nil {
		t.Fatal(err)
	}
	if second[0].LaunchPrompt != "the prompt" || !reflect.DeepEqual(second[0].PendingInputs, []string{"hello"}) {
		t.Fatalf("repeat = prompt %q pending %v, want the stored row", second[0].LaunchPrompt, second[0].PendingInputs)
	}
	lean, err := st.ListSessionsWithoutInputs(false)
	if err != nil {
		t.Fatal(err)
	}
	if lean[0].LaunchPrompt != "" || len(lean[0].PendingInputs) != 0 {
		t.Fatalf("without-inputs listing = prompt %q pending %v, want the lean row, not the full slot's", lean[0].LaunchPrompt, lean[0].PendingInputs)
	}
}

// A write through this handle, and through another, both move the
// counters and the next full listing reads afresh.
func TestListMemoFullSeesWrites(t *testing.T) {
	for _, separated := range []bool{false, true} {
		name := "own writer"
		if separated {
			name = "separated reads"
		}
		t.Run(name, func(t *testing.T) {
			st, path := openSharedStore(t)
			if separated {
				if err := st.SeparateReads(); err != nil {
					t.Fatal(err)
				}
			}
			count := func() int {
				rows, err := st.ListSessions(false)
				if err != nil {
					t.Fatal(err)
				}
				return len(rows)
			}
			if err := st.CreateSession(sample("s01", "g")); err != nil {
				t.Fatal(err)
			}
			if got := count(); got != 1 {
				t.Fatalf("listing = %d, want 1", got)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := other.CreateSession(sample("s02", "g")); err != nil {
				t.Fatal(err)
			}
			if got := count(); got != 2 {
				t.Fatalf("after other handle's write listing = %d, want 2", got)
			}
		})
	}
}

// A poll pass lists the board, stores a status move, and the next pass
// lists it again; that second listing must carry the move, whichever of
// the read pool's connections is free for each read. data_version is each
// connection's own counter, so a memo tagged on one pooled connection and
// validated on another could take a commit for no change and serve the
// row from before it, and the board derived the same move again and
// reported it twice. Holding a different set of the pool's connections
// around each read sends the reads to different connections, as a busy
// board does.
func TestListMemoSeesItsOwnWritesAcrossPooledConnections(t *testing.T) {
	st, _ := openSharedStore(t)
	if err := st.SeparateReads(); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(sample("s01", "g")); err != nil {
		t.Fatal(err)
	}
	// hold takes n of the pool's connections until the returned release,
	// so a read in between runs on one of the others.
	hold := func(n int) (release func()) {
		var held []*sql.Conn
		for range n {
			conn, err := st.read().Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, conn)
		}
		return func() {
			for _, conn := range held {
				conn.Close()
			}
		}
	}
	statuses := []string{"working", "dead", "idle", "waiting"}
	for i := range 200 {
		release := hold(i % readConns)
		if _, err := st.ListSessions(false); err != nil {
			t.Fatal(err)
		}
		release()
		want := statuses[i%len(statuses)]
		if err := st.ApplyDerivedStates(time.Now(), []DerivedState{{ID: "s01", Status: want}}); err != nil {
			t.Fatal(err)
		}
		release = hold((i + 2) % readConns)
		rows, err := st.ListSessions(false)
		release()
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Status != want {
			t.Fatalf("iteration %d: listing after storing %q reads %+v", i, want, rows)
		}
	}
}
