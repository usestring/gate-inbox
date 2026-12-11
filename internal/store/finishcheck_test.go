package store

import (
	"path/filepath"
	"testing"
)

// The finish check ships off: a board with no state.db, or one that never
// set it, has it off, and only "on" turns it on. Reading it never creates
// the database.
func TestFinishCheckOn(t *testing.T) {
	dir := t.TempDir()
	if FinishCheckOn(dir) {
		t.Fatal("a board with no state.db has the finish check on")
	}
	if FinishCheckOn(filepath.Join(dir, "missing")) {
		t.Fatal("a missing config dir has the finish check on")
	}
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, c := range []struct {
		value string
		want  bool
	}{{"", false}, {"off", false}, {"on", true}, {"off", false}} {
		if c.value != "" {
			if err := st.SetSetting(FinishCheckSetting, c.value); err != nil {
				t.Fatal(err)
			}
		}
		if got := FinishCheckOn(dir); got != c.want || st.FinishCheckEnabled() != c.want {
			t.Errorf("setting %q: FinishCheckOn = %v, FinishCheckEnabled = %v, want %v", c.value, got, st.FinishCheckEnabled(), c.want)
		}
	}
}
