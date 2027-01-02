package store

import (
	"path/filepath"
	"testing"
)

// The standby ships on: a board that never set it has it on, "off" turns
// it off, and a board with no state.db has it off. Reading it never
// creates the database.
func TestOpenCodeStandbyOn(t *testing.T) {
	dir := t.TempDir()
	if OpenCodeStandbyOn(dir) {
		t.Fatal("a board with no state.db has the standby on")
	}
	if OpenCodeStandbyOn(filepath.Join(dir, "missing")) {
		t.Fatal("a missing config dir has the standby on")
	}
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, c := range []struct {
		value string
		want  bool
	}{{"", true}, {"off", false}, {"on", true}, {"off", false}} {
		if c.value != "" {
			if err := st.SetSetting(OpenCodeStandbySetting, c.value); err != nil {
				t.Fatal(err)
			}
		}
		if got := OpenCodeStandbyOn(dir); got != c.want || st.OpenCodeStandbyEnabled() != c.want {
			t.Errorf("setting %q: OpenCodeStandbyOn = %v, want %v", c.value, got, c.want)
		}
	}
}
