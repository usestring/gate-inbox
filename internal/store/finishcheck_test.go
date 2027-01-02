package store

import (
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/classifier"
)

// The finish check ships on for the board, and sessions are served its tool
// while it is left at that default only once a classifier key is configured.
// A board with no state.db has it off, a stored value always wins, and
// reading it never creates the database.
func TestFinishCheckOn(t *testing.T) {
	t.Setenv(classifier.JEV.KeyEnv(), "")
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
		keyed bool
	}{{"", false, true}, {"off", false, false}, {"on", true, true}, {"off", false, false}} {
		if c.value != "" {
			if err := st.SetSetting(FinishCheckSetting, c.value); err != nil {
				t.Fatal(err)
			}
		}
		if got := FinishCheckOn(dir); got != c.want {
			t.Errorf("setting %q with no key: FinishCheckOn = %v, want %v", c.value, got, c.want)
		}
		if got := st.FinishCheckEnabled(); got != c.keyed {
			t.Errorf("setting %q: FinishCheckEnabled = %v, want %v", c.value, got, c.keyed)
		}
		t.Setenv(classifier.JEV.KeyEnv(), "test-key")
		if got := FinishCheckOn(dir); got != c.keyed {
			t.Errorf("setting %q with a key: FinishCheckOn = %v, want %v", c.value, got, c.keyed)
		}
		t.Setenv(classifier.JEV.KeyEnv(), "")
	}
}
