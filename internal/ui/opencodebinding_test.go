package ui

import (
	"os"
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

// writeConversationMailbox leaves a conversation report in a row's hooks
// mailbox, the way Attach records the conversation it created for a
// launched opencode row before the TUI opens it. It writes the file
// directly, as Attach does: RecordConversation takes only Claude's
// uuid-shaped ids.
func writeConversationMailbox(t *testing.T, p *poller, id, conversation string) {
	t.Helper()
	if err := os.MkdirAll(p.hooks.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.hooks.ConversationFile(id), []byte(conversation+"\n"), 0o644); err != nil {
		t.Fatalf("write conversation mailbox: %v", err)
	}
}

func getBindingRow(t *testing.T, p *poller, id string) store.Session {
	t.Helper()
	row, err := p.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// A launched opencode row fills its empty binding from the mailbox its own
// launch wrote — the exact conversation Attach created — instead of
// waiting on time-based capture, which binds another session's
// conversation whenever panes share a directory. The fill never moves a
// binding, never takes a conversation another live row claims, and never
// lands on a launch a restart has since replaced.
func TestPendingConversationBindsALaunchedOpencodeRowFromItsLaunchMailbox(t *testing.T) {
	t.Run("fills an empty binding", func(t *testing.T) {
		_, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "mailbox001", "opencode", "", false)
		launchedAt := time.Now()
		if err := p.store.RestartAgent(row.ID, "", launchedAt); err != nil {
			t.Fatal(err)
		}
		sess := getBindingRow(t, p, row.ID)
		writeConversationMailbox(t, p, row.ID, "ses_launchmailbox0")
		if err := p.applyPendingConversation(&sess); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if stored := getBindingRow(t, p, row.ID); stored.AgentSessionID != "ses_launchmailbox0" || sess.AgentSessionID != "ses_launchmailbox0" {
			t.Fatalf("AgentSessionID = %q stored, %q in the pass; want ses_launchmailbox0", stored.AgentSessionID, sess.AgentSessionID)
		}
		if _, found := p.hooks.ReadConversation(row.ID); found {
			t.Fatal("the mailbox should be consumed instead of re-read every poll")
		}
	})
	t.Run("never moves a binding", func(t *testing.T) {
		_, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "mailbox002", "opencode", "ses_boundalready", false)
		sess := getBindingRow(t, p, row.ID)
		writeConversationMailbox(t, p, row.ID, "ses_someoneelses000")
		if err := p.applyPendingConversation(&sess); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if stored := getBindingRow(t, p, row.ID); stored.AgentSessionID != "ses_boundalready" || sess.AgentSessionID != "ses_boundalready" {
			t.Fatalf("a bound row moved to %q / %q", stored.AgentSessionID, sess.AgentSessionID)
		}
		if _, found := p.hooks.ReadConversation(row.ID); found {
			t.Fatal("the mailbox should be consumed instead of re-read every poll")
		}
	})
	t.Run("refuses a conversation another live row claims", func(t *testing.T) {
		_, p := newOpencodeBindingPoller(t)
		createBindingRow(t, p, "mailbox003", "opencode", "ses_claimedelse0", false)
		row := createBindingRow(t, p, "mailbox004", "opencode", "", false)
		if err := p.store.RestartAgent(row.ID, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		sess := getBindingRow(t, p, row.ID)
		writeConversationMailbox(t, p, row.ID, "ses_claimedelse0")
		if err := p.applyPendingConversation(&sess); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if stored := getBindingRow(t, p, row.ID); stored.AgentSessionID != "" || sess.AgentSessionID != "" {
			t.Fatalf("a claimed conversation was taken: %q / %q", stored.AgentSessionID, sess.AgentSessionID)
		}
	})
	t.Run("refuses a stale launch's mailbox", func(t *testing.T) {
		_, p := newOpencodeBindingPoller(t)
		row := createBindingRow(t, p, "mailbox005", "opencode", "", false)
		if err := p.store.RestartAgent(row.ID, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		stale := getBindingRow(t, p, row.ID)
		if err := p.store.RestartAgent(row.ID, "", time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		writeConversationMailbox(t, p, row.ID, "ses_stalelaunch00")
		if err := p.applyPendingConversation(&stale); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if stored := getBindingRow(t, p, row.ID); stored.AgentSessionID != "" {
			t.Fatalf("a stale launch's mailbox bound %q", stored.AgentSessionID)
		}
	})
}
