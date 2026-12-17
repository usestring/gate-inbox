package store

import (
	"testing"
	"time"
)

// A session's dialog opens once per wait, is looked at once, and closes when
// the wait ends; a second wait opens a fresh row.
func TestDialogViewFollowsOneWait(t *testing.T) {
	st := newTestStore(t)
	if err := st.CreateSession(sample("a1", "g")); err != nil {
		t.Fatalf("create: %v", err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	steps := []func() error{
		func() error { return st.DialogUp("a1", t0) },
		func() error { return st.DialogUp("a1", t0.Add(time.Minute)) },
		func() error { return st.DialogViewed("a1", t0.Add(2*time.Minute)) },
		func() error { return st.DialogViewed("a1", t0.Add(3*time.Minute)) },
		func() error { return st.DialogCleared("a1", t0.Add(4*time.Minute)) },
		func() error { return st.DialogViewed("a1", t0.Add(5*time.Minute)) },
		func() error { return st.DialogUp("a1", t0.Add(6*time.Minute)) },
		func() error { return st.DialogUp("gone", t0) },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	rows, err := st.db.Query(`SELECT tool, up_at, first_viewed_at, answered_at FROM dialog_views ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type view struct {
		tool             string
		up               int64
		viewed, answered *int64
	}
	var got []view
	for rows.Next() {
		var v view
		if err := rows.Scan(&v.tool, &v.up, &v.viewed, &v.answered); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(got), got)
	}
	first := got[0]
	if first.tool != sample("a1", "g").Tool || first.up != encodeTime(t0) ||
		first.viewed == nil || *first.viewed != encodeTime(t0.Add(2*time.Minute)) ||
		first.answered == nil || *first.answered != encodeTime(t0.Add(4*time.Minute)) {
		t.Fatalf("first wait = %+v", first)
	}
	if got[1].up != encodeTime(t0.Add(6*time.Minute)) || got[1].viewed != nil || got[1].answered != nil {
		t.Fatalf("second wait = %+v", got[1])
	}
	if err := st.CreateSession(sample("a2", "g")); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := st.DialogUp("a2", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.DialogViewed("a2", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if open, err := st.OpenDialogs(); err != nil || len(open) != 2 || open["a1"] || !open["a2"] {
		t.Fatalf("OpenDialogs = %v, %v; want a1 unseen and a2 seen", open, err)
	}
}

// Saving an open stretch again moves its end rather than adding a row.
func TestSavePresenceExtendsTheStretch(t *testing.T) {
	st := newTestStore(t)
	start := time.Unix(1_800_000_000, 0)
	for _, end := range []time.Duration{30 * time.Second, 90 * time.Second} {
		if err := st.SavePresence(start, start.Add(end), "hid"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var ended int64
	if err := st.db.QueryRow(`SELECT count(*), max(ended_at) FROM operator_presence`).Scan(&n, &ended); err != nil {
		t.Fatal(err)
	}
	if n != 1 || ended != encodeTime(start.Add(90*time.Second)) {
		t.Fatalf("rows = %d, ended = %d", n, ended)
	}
}
