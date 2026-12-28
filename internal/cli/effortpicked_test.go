package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// The plugin's effort mod reports through `gate-inbox hook effort-picked`,
// which keeps the level on the calling session's row and prints nothing.
func TestHookEffortPickedKeepsTheLevelOnTheRow(t *testing.T) {
	const id = "ef12ab34"
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.CreateSession(store.Session{ID: id, Name: id, Tool: "claude", Cwd: dir, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RunHookContext(t.Context(), strings.NewReader(`{"effort":"xhigh"}`), &out, []string{"effort-picked"}, id, dir); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("hook printed %q, want nothing", out.String())
	}
	row, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Effort != "xhigh" {
		t.Fatalf("row effort = %q, want xhigh", row.Effort)
	}
}
