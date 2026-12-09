package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func tier(t *testing.T, st *Store, id string) string {
	t.Helper()
	var tier string
	if err := st.db.QueryRow(`SELECT priority_tier FROM sessions WHERE id = ?`, id).Scan(&tier); err != nil {
		t.Fatal(err)
	}
	return tier
}

// untiered is a row as a binary from before priority tiers wrote it, which
// the migrations rewrite to High.
func untiered(t *testing.T, st *Store, id string) {
	t.Helper()
	if err := st.CreateSession(sample(id, "g1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE sessions SET priority = 1, priority_tier = '' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
}

// makeLegacy leaves a database Open made as a build from before versioned
// migrations would have: at the baseline schema, with no record of any
// migration. The migrations after the baseline are stepped back down first.
// No older build made their changes, and left in place they would meet
// themselves when the legacy step stamps the baseline and runs them again.
func makeLegacy(t *testing.T, st *Store) {
	t.Helper()
	migrator, err := newMigrator(st.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(context.Background(), BaselineVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DROP TABLE ` + versionTable); err != nil {
		t.Fatal(err)
	}
}

// The legacy step runs on the Open that stamps a database an older build
// wrote, and never again: not from a new process, not after the schema
// changes. Its re-runnable UPDATEs were only ever re-run because nothing
// recorded that they had run.
func TestLegacyStepRunsOnceThenNeverAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	untiered(t, st, "a")
	makeLegacy(t, st)
	st.Close()

	migrated.Clear()
	stamped, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if tier(t, stamped, "a") != "high" {
		t.Fatal("the legacy step did not run on a database an older build wrote")
	}
	untiered(t, stamped, "b")
	if _, err := stamped.db.Exec(`ALTER TABLE groups ADD COLUMN scratch TEXT`); err != nil {
		t.Fatal(err)
	}
	stamped.Close()

	migrated.Clear()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if tier(t, reopened, "b") != "" {
		t.Fatal("the legacy step ran again on a stamped database")
	}
}

// A new file at a path this process already migrated, which can reuse the
// old file's inode, is built again rather than taken for the old one.
func TestOpenBuildsANewFileAtAMigratedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	fresh, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if err := fresh.CreateSession(sample("b", "g1")); err != nil {
		t.Fatalf("a recreated file was not migrated: %v", err)
	}
}
