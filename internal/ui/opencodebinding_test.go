package ui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/opencode"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func newOpencodeBindingPoller(t *testing.T) (string, *poller) {
	t.Helper()
	home := t.TempDir()
	st, err := store.Open(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.CreateGroup("binding", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return home, &poller{
		store:         st,
		hooks:         hooks.NewManager(home),
		sessionStores: map[string]string{"opencode": "opencode", "codex": "codex"},
	}
}

func createBindingRow(t *testing.T, p *poller, id, tool, conversation string, archived bool) store.Session {
	t.Helper()
	row := store.Session{
		ID: id, Name: id, Tool: tool, Cwd: t.TempDir(), Group: "binding",
		Status: status.Working, Archived: archived, CreatedAt: time.Now(),
		AgentSessionID: conversation,
	}
	if err := p.store.CreateSession(row); err != nil {
		t.Fatal(err)
	}
	return row
}

// A conversation the poller captured for an opencode row owes the board's
// key directory its caller binding: without it the shared host's stop path
// cannot resolve the row a shell speaks for, and the session cannot end
// itself. The board is the key holder, so it writes the missing ones; a
// binding already present is never rewritten.
func TestBindOpencodeCallersWritesMissingBindings(t *testing.T) {
	t.Run("missing binding written", func(t *testing.T) {
		home, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "bindoc01", "opencode", "ses_bindfixture00", false)
		p.bindOpencodeCallers([]store.Session{row})
		if owner, ok := opencode.BoundRow(home, "ses_bindfixture00"); !ok || owner != row.ID {
			t.Fatalf("BoundRow = %q, %v", owner, ok)
		}
	})
	t.Run("present binding untouched", func(t *testing.T) {
		home, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "bindoc01", "opencode", "ses_bindfixture00", false)
		if err := parentseal.BindAgentSession(home, "ses_bindfixture00", "other01"); err != nil {
			t.Fatal(err)
		}
		p.bindOpencodeCallers([]store.Session{row})
		if owner, ok := opencode.BoundRow(home, "ses_bindfixture00"); !ok || owner != "other01" {
			t.Fatalf("BoundRow = %q, %v", owner, ok)
		}
	})
	t.Run("rows that bind nothing", func(t *testing.T) {
		home, p := newOpencodeBindingPoller(t)
		dead := createBindingRow(t, p, "deadoc01", "opencode", "ses_deadfixture0", false)
		if err := p.store.UpdateStatus(dead.ID, status.Dead); err != nil {
			t.Fatal(err)
		}
		dead.Status = status.Dead
		p.bindOpencodeCallers([]store.Session{
			dead,
			createBindingRow(t, p, "archoc01", "opencode", "ses_archfixture0", true),
			createBindingRow(t, p, "codex001", "codex", "ses_codexfixture", false),
			createBindingRow(t, p, "noconv01", "opencode", "", false),
		})
		for _, conversation := range []string{"ses_deadfixture0", "ses_archfixture0", "ses_codexfixture"} {
			if owner, ok := opencode.BoundRow(home, conversation); ok || owner != "" {
				t.Fatalf("%s bound: %q", conversation, owner)
			}
		}
	})
	t.Run("stale and work gates", func(t *testing.T) {
		home, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "bindoc01", "opencode", "ses_bindfixture00", false)
		if !p.opencodeCallerStale(row) {
			t.Fatal("a missing binding reads as current")
		}
		if err := parentseal.BindAgentSession(home, "ses_bindfixture00", row.ID); err != nil {
			t.Fatal(err)
		}
		if p.opencodeCallerStale(row) {
			t.Fatal("a written binding reads as stale")
		}
		none := row
		none.AgentSessionID = ""
		if p.opencodeCallerStale(none) {
			t.Fatal("a row without a conversation reads as stale")
		}
	})
}
