package store

import (
	"context"
	"fmt"
	"maps"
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
// builds still running, and a rollback keeps every link a session holds,
// including ones made since.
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

	// A link made after the up step reaches the rows at once.
	if _, err := s.db.Exec(`UPDATE sessions SET migration_link = 'aaaa0001', migration_opening = '["go on"]' WHERE id = 'bbbb0001'`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"migration_link/aaaa0001":    "aaaa0001",
		"migration_link/aaaa0002":    "aaaa0001",
		"migration_opening/aaaa0002": `["carry on"]`,
		"migration_link/bbbb0001":    "aaaa0001",
		"migration_opening/bbbb0001": `["go on"]`,
	}
	mirrored := maps.Clone(want)
	mirrored["migration_link/dead0001"] = "aaaa0001"
	if rows := settingsWithPrefix(t, s, "migration_"); !reflect.DeepEqual(rows, mirrored) {
		t.Fatalf("settings rows after linking a session = %v, want %v", rows, mirrored)
	}

	if _, err := migrator.DownTo(ctx, BaselineVersion); err != nil {
		t.Fatal(err)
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

// What a build from before the columns reads for a session's link and
// opening: the settings rows, through the subqueries its listings ran.
const (
	olderBuildLink    = `COALESCE((SELECT value FROM settings WHERE key = 'migration_link/' || sessions.id), '')`
	olderBuildOpening = `COALESCE((SELECT value FROM settings WHERE key = 'migration_opening/' || sessions.id), '[]')`
)

type migrationView struct{ link, opening string }

// A board and its sessions' MCP servers from before the columns keep the
// database open for hours after an update, writing the settings rows while
// this build writes the columns. Whichever build writes a link or an
// opening, both read the same one. The triggers that copy each write across
// must stop at the copy, recursive triggers or not.
func TestOlderAndNewerBuildsSeeEachOthersMigrationWrites(t *testing.T) {
	for _, recursive := range []bool{false, true} {
		t.Run(fmt.Sprintf("recursive_triggers=%v", recursive), func(t *testing.T) {
			st := newTestStore(t)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := st.db.Exec(query, args...); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			if recursive {
				exec(`PRAGMA recursive_triggers = ON`)
			}
			read := func(link, opening string) map[string]migrationView {
				t.Helper()
				rows, err := st.db.Query(`SELECT id, ` + link + `, ` + opening + ` FROM sessions`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				got := map[string]migrationView{}
				for rows.Next() {
					var id string
					var v migrationView
					if err := rows.Scan(&id, &v.link, &v.opening); err != nil {
						t.Fatal(err)
					}
					got[id] = v
				}
				return got
			}
			agree := func(step string, want map[string]migrationView) {
				t.Helper()
				if got := read(migrationColumn, migrationOpeningColumn); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: this build reads %v, want %v", step, got, want)
				}
				if got := read(olderBuildLink, olderBuildOpening); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: an older build reads %v, want %v", step, got, want)
				}
			}
			olderBuildCreates := func(id string) {
				t.Helper()
				exec(`INSERT INTO sessions (id, name, tool, cwd, group_name, status, created_at, last_status_at)
					VALUES (?, ?, 'claude', '/w', 'g', 'idle', 1, 1)`, id, id)
			}
			olderBuildSets := func(key, value string) {
				t.Helper()
				exec(`INSERT INTO settings (key, value) VALUES (?, ?)
					ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
			}

			// An older build links a migration as it always has: the new
			// session's opening, then the link on both ends.
			olderBuildCreates("old1")
			olderBuildCreates("old2")
			exec(`INSERT INTO settings (key, value) VALUES ('migration_opening/old2', '["carry on"]')`)
			olderBuildSets("migration_link/old1", "old1")
			olderBuildSets("migration_link/old2", "old1")
			agree("older build links", map[string]migrationView{
				"old1": {"old1", "[]"},
				"old2": {"old1", `["carry on"]`},
			})
			olderBuildSets("migration_opening/old2", `["go on"]`)
			agree("older build changes an opening", map[string]migrationView{
				"old1": {"old1", "[]"},
				"old2": {"old1", `["go on"]`},
			})
			// And deletes a session as it always has, which leaves old1
			// alone in its block and so unlinked.
			exec(`DELETE FROM settings WHERE key = 'migration_opening/old2'`)
			exec(`DELETE FROM settings WHERE key = 'migration_link/old2'`)
			exec(`DELETE FROM settings WHERE key LIKE 'migration_link/%' AND value = 'old1'
				AND (SELECT COUNT(*) FROM settings WHERE key LIKE 'migration_link/%' AND value = 'old1') <= 1`)
			exec(`DELETE FROM sessions WHERE id = 'old2'`)
			agree("older build deletes", map[string]migrationView{"old1": {"", "[]"}})

			// This build links a migration through its own write path.
			if err := st.CreateSession(sample("new1", "g")); err != nil {
				t.Fatal(err)
			}
			moved := sample("new2", "g")
			moved.MigrationID = "new1"
			moved.MigrationOpening = []string{"pick up"}
			if err := st.CreateSession(moved); err != nil {
				t.Fatal(err)
			}
			agree("this build links", map[string]migrationView{
				"old1": {"", "[]"},
				"new1": {"new1", "[]"},
				"new2": {"new1", `["pick up"]`},
			})
			if err := st.Delete("new2"); err != nil {
				t.Fatal(err)
			}
			agree("this build deletes", map[string]migrationView{
				"old1": {"", "[]"},
				"new1": {"", "[]"},
			})
			// Nothing is left under new2, so an older build reusing the id
			// can add the opening row with the plain insert it uses.
			olderBuildCreates("new2")
			exec(`INSERT INTO settings (key, value) VALUES ('migration_opening/new2', '["again"]')`)
			agree("older build reuses an id", map[string]migrationView{
				"old1": {"", "[]"},
				"new1": {"", "[]"},
				"new2": {"", `["again"]`},
			})

			// A row left under an id from before the triggers goes when a
			// session takes the id, whichever build adds it.
			exec(`INSERT INTO settings (key, value) VALUES ('migration_link/ghost', 'old1'), ('migration_opening/ghost', '["stale"]')`)
			if err := st.CreateSession(sample("ghost", "g")); err != nil {
				t.Fatal(err)
			}
			if rows := settingsWithPrefix(t, st, "migration_"); !reflect.DeepEqual(rows, map[string]string{"migration_opening/new2": `["again"]`}) {
				t.Fatalf("settings rows after a session takes a used id = %v", rows)
			}
			// And a session deleted without being unlinked first takes its
			// rows with it.
			exec(`DELETE FROM sessions WHERE id = 'new2'`)
			if rows := settingsWithPrefix(t, st, "migration_"); len(rows) != 0 {
				t.Fatalf("settings rows after deleting new2 = %v", rows)
			}
		})
	}
}
