package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

// settingsWithPrefix is every settings row whose key starts with prefix.
func settingsWithPrefix(t *testing.T, s *Store, prefix string) map[string]string {
	t.Helper()
	rows, err := s.db.Query(`SELECT key, value FROM settings WHERE substr(key, 1, length(?)) = ?`, prefix, prefix)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		got[key] = value
	}
	return got
}

func hasColumn(t *testing.T, s *Store, table, column string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// The migration columns step copies each session's migration link and
// opening out of settings rows into its own row, leaving the rows for older
// builds still running, and its down step writes the columns back over them,
// so a rollback keeps every link a session holds, including ones made since.
func TestMigrationColumnsCarryTheSettingsRowsBothWays(t *testing.T) {
	ctx := context.Background()
	s, err := connect(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	migrator, err := newMigrator(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, BaselineVersion); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaa0001", "aaaa0002", "bbbb0001"} {
		if _, err := s.db.Exec(`INSERT INTO sessions (id, name, tool, cwd, group_name, status, created_at, last_status_at)
			VALUES (?, ?, 'claude', '/w', 'g', 'idle', 1, 1)`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	before := map[string]string{
		"migration_link/aaaa0001":    "aaaa0001",
		"migration_link/aaaa0002":    "aaaa0001",
		"migration_opening/aaaa0002": `["carry on"]`,
		// A session deleted long ago: nothing reads it.
		"migration_link/dead0001": "aaaa0001",
	}
	for key, value := range before {
		if _, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, key, value); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if kept := settingsWithPrefix(t, s, "migration_"); !reflect.DeepEqual(kept, before) {
		t.Fatalf("settings rows after the up step = %v, want them untouched: %v", kept, before)
	}
	rows, err := s.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Session{}
	for _, sess := range rows {
		got[sess.ID] = sess
	}
	if got["aaaa0001"].MigrationID != "aaaa0001" || got["aaaa0002"].MigrationID != "aaaa0001" || got["bbbb0001"].MigrationID != "" {
		t.Fatalf("links after the up step: %q %q %q", got["aaaa0001"].MigrationID, got["aaaa0002"].MigrationID, got["bbbb0001"].MigrationID)
	}
	if !reflect.DeepEqual(got["aaaa0002"].MigrationOpening, []string{"carry on"}) || len(got["aaaa0001"].MigrationOpening) != 0 {
		t.Fatalf("openings after the up step: %q %q", got["aaaa0001"].MigrationOpening, got["aaaa0002"].MigrationOpening)
	}

	// A link made after the up step is only in the columns.
	if _, err := s.db.Exec(`UPDATE sessions SET migration_link = 'aaaa0001', migration_opening = '["go on"]' WHERE id = 'bbbb0001'`); err != nil {
		t.Fatal(err)
	}

	if _, err := migrator.DownTo(ctx, BaselineVersion); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"migration_link/aaaa0001":    "aaaa0001",
		"migration_link/aaaa0002":    "aaaa0001",
		"migration_opening/aaaa0002": `["carry on"]`,
		"migration_link/bbbb0001":    "aaaa0001",
		"migration_opening/bbbb0001": `["go on"]`,
	}
	if back := settingsWithPrefix(t, s, "migration_"); !reflect.DeepEqual(back, want) {
		t.Fatalf("settings rows after the down step = %v, want %v", back, want)
	}
	for _, column := range []string{"migration_link", "migration_opening"} {
		if hasColumn(t, s, "sessions", column) {
			t.Fatalf("the down step left sessions.%s", column)
		}
	}
}

// Deleting a session takes its link with it, and unlinks the last session
// of its block, which has nothing left to be linked to.
func TestDeletingALinkedSessionUnlinksALoneSurvivor(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"aaaa0001", "aaaa0002", "aaaa0003"} {
		if _, err := s.db.Exec(`INSERT INTO sessions (id, name, tool, cwd, group_name, status, created_at, last_status_at, migration_link)
			VALUES (?, ?, 'claude', '/w', 'g', 'dead', 1, 1, 'aaaa0001')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	links := func() map[string]string {
		got := map[string]string{}
		rows, err := s.db.Query(`SELECT id, migration_link FROM sessions`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, link string
			if err := rows.Scan(&id, &link); err != nil {
				t.Fatal(err)
			}
			got[id] = link
		}
		return got
	}
	if err := s.deleteSession("aaaa0003"); err != nil {
		t.Fatal(err)
	}
	if got, want := links(), map[string]string{"aaaa0001": "aaaa0001", "aaaa0002": "aaaa0001"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("links after one of three left = %v, want %v", got, want)
	}
	if err := s.deleteSession("aaaa0002"); err != nil {
		t.Fatal(err)
	}
	if got, want := links(), map[string]string{"aaaa0001": ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("links after two of three left = %v, want %v", got, want)
	}
}
