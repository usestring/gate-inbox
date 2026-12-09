package store

import (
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

// dropVersionTable leaves a database as a build from before versioned
// migrations would have: no record of any migration.
const dropVersionTable = `DROP TABLE ` + versionTable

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
	if _, err := st.db.Exec(dropVersionTable); err != nil {
		t.Fatal(err)
	}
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
