package store

import (
	"path/filepath"
	"testing"
)

// Automatic placement ships off: a board with no state.db, or one that
// never set it, has it off, and only "on" turns it on. Reading it never
// creates the database.
func TestAutoPlacementOn(t *testing.T) {
	dir := t.TempDir()
	if AutoPlacementOn(dir) {
		t.Fatal("a board with no state.db has automatic placement on")
	}
	if AutoPlacementOn(filepath.Join(dir, "missing")) {
		t.Fatal("a missing config dir has automatic placement on")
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
			if err := st.SetSetting(AutoPlacementSetting, c.value); err != nil {
				t.Fatal(err)
			}
		}
		if got := AutoPlacementOn(dir); got != c.want || st.AutoPlacementEnabled() != c.want {
			t.Errorf("setting %q: AutoPlacementOn = %v, AutoPlacementEnabled = %v, want %v", c.value, got, st.AutoPlacementEnabled(), c.want)
		}
	}
}
