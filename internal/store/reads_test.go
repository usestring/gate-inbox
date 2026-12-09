package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// readDeadline is how long a read may take while the store's connection is
// held. Generous, because CI machines are loaded; a read that waits on the
// held connection waits for ever, so the margin costs nothing.
const readDeadline = 10 * time.Second

// The board's event loop reads the store on keypresses and frames, and a read
// that queued on the one connection waited for whatever held it: 40ms behind
// a 40ms hold, measured, and up to busy_timeout behind a write waiting on
// another process's lock. With its reads separated, a store answers them
// while that connection is held, and the answer includes what it wrote just
// before.
func TestSeparatedReadsDoNotWaitOnTheHeldConnection(t *testing.T) {
	st := newTestStore(t)
	if err := st.SetSetting("default_tool", "codex"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if err := st.CreateSession(sample("a", "g1")); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	release, err := st.Hold(context.Background())
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	defer release()

	type answer struct {
		setting  string
		sessions []Session
		row      Session
		err      error
	}
	done := make(chan answer, 1)
	go func() {
		var got answer
		if got.setting, got.err = st.Setting("default_tool"); got.err != nil {
			done <- got
			return
		}
		if got.sessions, got.err = st.ListSessions(false); got.err != nil {
			done <- got
			return
		}
		got.row, got.err = st.Get("a")
		done <- got
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("read while the connection was held: %v", got.err)
		}
		if got.setting != "codex" || len(got.sessions) != 1 || got.row.ID != "a" {
			t.Fatalf("the reads missed the store's own writes: setting %q, %d sessions, row %q", got.setting, len(got.sessions), got.row.ID)
		}
	case <-time.After(readDeadline):
		t.Fatalf("a read did not return in %v while the store's connection was held: reads still queue on it", readDeadline)
	}
}

// The read connections are read-only, so a write cannot slip onto one and
// land out of order with the writes on the store's own connection.
func TestSeparatedReadsRefuseWrites(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.read().Exec(`INSERT INTO settings (key, value) VALUES ('probe', '1')`); err == nil {
		t.Fatal("a write on the read connections succeeded")
	}
	if value, err := st.Setting("probe"); err != nil || value != "" {
		t.Fatalf("the refused write is in the store: %q, %v", value, err)
	}
}

// A store kept in memory exists for its one connection alone: a second one
// would open an empty database. It keeps reading where it writes.
func TestAMemoryStoreKeepsItsOneConnection(t *testing.T) {
	// Open takes its schema lock in a file named after the path, here
	// ":memory:.lock" in the working directory; keep it out of the source tree.
	t.Chdir(t.TempDir())
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.SeparateReads(); err != nil {
		t.Fatalf("SeparateReads: %v", err)
	}
	if err := st.SetSetting("probe", "1"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if value, err := st.Setting("probe"); err != nil || value != "1" {
		t.Fatalf("a memory store read missed its own write: %q, %v", value, err)
	}
}

// Closing the store closes its read connections with it, so a board that
// exits, or a test that ends, leaves no handle on the file behind.
func TestClosingAStoreClosesItsReads(t *testing.T) {
	path := filepath.Join(tmuxtest.ScratchDir(t), "test.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.SeparateReads(); err != nil {
		t.Fatalf("SeparateReads: %v", err)
	}
	reads := st.read()
	if reads == st.db {
		t.Fatal("SeparateReads opened no read connections for a store on disk")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := reads.Ping(); err == nil {
		t.Fatal("the read connections are still open after Close")
	}
}
