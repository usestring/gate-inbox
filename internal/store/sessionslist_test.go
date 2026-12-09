package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// liveListQuery is the statement listSessions runs for the live list.
func liveListQuery(columns string) string {
	return `SELECT ` + columns + ` FROM sessions WHERE archived = 0 ORDER BY group_name, sort_order, created_at, rowid`
}

// seedListBoard writes n rows across a few groups, every third one filed
// away, each with a launch prompt of promptBytes and two pending inputs.
func seedListBoard(t testing.TB, st *Store, n, promptBytes int) {
	t.Helper()
	prompt := strings.Repeat("p", promptBytes)
	for i := 0; i < n; i++ {
		sess := sample(fmt.Sprintf("s%04d", i), fmt.Sprintf("g%d", i%7))
		sess.LaunchPrompt = prompt
		sess.PendingInputs = []string{"first " + sess.ID, "second " + sess.ID}
		if err := st.CreateSession(sess); err != nil {
			t.Fatalf("create %s: %v", sess.ID, err)
		}
		if i%3 == 0 {
			if err := st.SetArchived(sess.ID, true); err != nil {
				t.Fatalf("archive %s: %v", sess.ID, err)
			}
		}
	}
}

// The list without inputs scans by position into the same Session fields, so
// its column list must line up with the full one name for name.
func TestListWithoutInputsSelectsTheSameColumns(t *testing.T) {
	st := newTestStore(t)
	for _, swapped := range []string{"'[]' AS pending_inputs", "'' AS launch_prompt"} {
		if strings.Count(sessionRowColumnsWithoutInputs, swapped) != 1 {
			t.Fatalf("the column list without inputs has %q %d times, want once:\n%s",
				swapped, strings.Count(sessionRowColumnsWithoutInputs, swapped), sessionRowColumnsWithoutInputs)
		}
	}
	names := func(columns string) []string {
		rows, err := st.db.Query(`SELECT ` + columns + ` FROM sessions LIMIT 0`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		return cols
	}
	full, lean := names(sessionRowColumns), names(sessionRowColumnsWithoutInputs)
	if !reflect.DeepEqual(full, lean) {
		t.Fatalf("columns differ:\nfull %v\nlean %v", full, lean)
	}
}

// Every field but the two left out reads exactly as ListSessions reads it,
// in the same order, for the live list and the archived view alike.
func TestListWithoutInputsIsListSessionsLessInputs(t *testing.T) {
	st := newTestStore(t)
	seedListBoard(t, st, 12, 64)
	if ok, err := st.ClaimPendingInput("s0001", "first s0001"); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	for _, includeArchived := range []bool{false, true} {
		full, err := st.ListSessions(includeArchived)
		if err != nil {
			t.Fatal(err)
		}
		lean, err := st.ListSessionsWithoutInputs(includeArchived)
		if err != nil {
			t.Fatal(err)
		}
		if len(full) == 0 || len(full) != len(lean) {
			t.Fatalf("archived=%v: %d rows in full, %d without inputs", includeArchived, len(full), len(lean))
		}
		claimed := false
		for i := range full {
			if full[i].LaunchPrompt == "" || len(full[i].PendingInputs) == 0 {
				t.Fatalf("seeded row %s lists without inputs in the full list", full[i].ID)
			}
			if lean[i].LaunchPrompt != "" || len(lean[i].PendingInputs) != 0 {
				t.Fatalf("row %s carries inputs in the list without them: %q %q", lean[i].ID, lean[i].LaunchPrompt, lean[i].PendingInputs)
			}
			claimed = claimed || lean[i].PendingInputClaimed
			want := full[i]
			want.LaunchPrompt, want.PendingInputs = "", lean[i].PendingInputs
			if !reflect.DeepEqual(want, lean[i]) {
				t.Fatalf("archived=%v row %d:\nfull %+v\nlean %+v", includeArchived, i, want, lean[i])
			}
		}
		if !claimed {
			t.Fatalf("archived=%v: no row read its pending input as claimed", includeArchived)
		}
	}
}

// The live list is read through sessions_list in the order it asks for: no
// filed row is read and nothing is sorted afterwards.
func TestLiveListReadsTheListIndex(t *testing.T) {
	st := newTestStore(t)
	seedListBoard(t, st, 30, 64)
	rows, err := st.db.Query(`EXPLAIN QUERY PLAN ` + liveListQuery(sessionRowColumnsWithoutInputs))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(plan, "\n")
	if !strings.Contains(text, "SEARCH sessions USING INDEX sessions_list (archived=?)") || strings.Contains(text, "TEMP B-TREE") {
		t.Fatalf("the live list does not walk sessions_list in order:\n%s", text)
	}
}

// Filing a new row looks up the order at its level by group and parent.
// sessions_list has no parent_id, and a plan through it measured slower than
// reading the table, so these lookups must stay off it.
func TestRowOrderLookupsStayOffTheListIndex(t *testing.T) {
	st := newTestStore(t)
	seedListBoard(t, st, 30, 64)
	for name, query := range map[string]string{"next": nextRowOrderQuery, "end": endRowOrderQuery} {
		args := []any{"g1", ""}
		if name == "next" {
			args = append(args, 0)
		}
		rows, err := st.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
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
		if joined := strings.Join(plan, "; "); strings.Contains(joined, "sessions_list") {
			t.Errorf("%s row order reads sessions_list: %s", name, joined)
		}
	}
}

func listIndexes(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'sessions_list'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A board from before the index opens with it built, every row where it
// was and listing in the same order; opening it again changes nothing.
func TestListIndexMigratesAnExistingBoard(t *testing.T) {
	path := filepath.Join(tmuxtest.ScratchDir(t), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedListBoard(t, st, 600, 4096)
	if _, err := st.db.Exec(`DROP INDEX sessions_list`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(dropVersionTable); err != nil {
		t.Fatal(err)
	}
	before, err := st.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	live, err := st.ListSessions(false)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	for range 2 {
		// As a fresh process opens it: the first replays the legacy step
		// and stamps the database, the second finds nothing to do.
		migrated.Clear()
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open an existing board: %v", err)
		}
		if n := listIndexes(t, st); n != 1 {
			t.Fatalf("%d sessions_list indexes after open, want 1", n)
		}
		var check string
		if err := st.db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
			t.Fatalf("integrity_check: %q %v", check, err)
		}
		after, err := st.ListSessions(true)
		if err != nil {
			t.Fatal(err)
		}
		liveAfter, err := st.ListSessions(false)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(live, liveAfter) {
			t.Fatal("the rows or their order changed across the index migration")
		}
		st.Close()
	}
}
