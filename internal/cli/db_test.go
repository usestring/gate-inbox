package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/singleton"
	"github.com/usestring/gate-inbox/internal/store"
)

// boardDir is a config dir with a state.db this build created, holding one
// session.
func boardDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(store.Session{ID: "a", Name: "a", Tool: "claude", Cwd: dir, Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	return dir
}

func TestDBStatusAndBackups(t *testing.T) {
	dir := boardDir(t)
	var out bytes.Buffer
	if err := runDBStatus(&out, nil, "", dir); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("schema version: %d (this build knows up to %d)", store.KnownVersion(), store.KnownVersion())
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "pending: none") {
		t.Fatalf("status:\n%s\nwant %q and nothing pending", out.String(), want)
	}

	out.Reset()
	if err := runDBStatus(&out, []string{"--json"}, "", dir); err != nil {
		t.Fatal(err)
	}
	var status store.SchemaStatus
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Version != store.KnownVersion() {
		t.Fatalf("status --json: %+v %v\n%s", status, err, out.String())
	}

	out.Reset()
	if err := runDBBackups(&out, nil, "", dir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no snapshots") {
		t.Fatalf("backups of a board that never migrated an older database:\n%s", out.String())
	}
}

// Rollback and down change state.db under whatever has it open, so neither
// runs while a board holds the manager lock.
func TestDBRollbackAndDownRefuseARunningBoard(t *testing.T) {
	dir := boardDir(t)
	lock, _, err := singleton.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for name, run := range map[string]func() error{
		"rollback": func() error { return runDBRollback(&out, []string{"any.db"}, "", dir) },
		"down":     func() error { return runDBDown(&out, nil, "", dir) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "a board is running") {
			t.Errorf("%s under a running board: %v, want it refused", name, err)
		}
	}
	// A copy named with --db is not the board's database, so the running
	// board does not stand in its way; the refusal there is about the
	// snapshot, which does not exist.
	err = runDBRollback(&out, []string{"--db", filepath.Join(t.TempDir(), "copy.db"), "missing.db"}, "", dir)
	if err == nil || strings.Contains(err.Error(), "board") {
		t.Fatalf("rollback of a copy: %v, want only the missing snapshot refused", err)
	}
	lock.Release()

	if store.KnownVersion() == store.BaselineVersion {
		if err := runDBDown(&out, nil, "", dir); err == nil || !strings.Contains(err.Error(), "baseline") {
			t.Fatalf("down from the baseline with the board stopped: %v, want the baseline refusal", err)
		}
	}
}
