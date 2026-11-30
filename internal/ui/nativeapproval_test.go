package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/relayask"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const nativeMCPFixture = `  Field 1/1
  Allow the demo MCP server to run tool "sample"?
  › 1. Allow                   Run the tool and continue
    2. Allow for this session  Remember for the session
    3. Always allow            Remember for future calls
    4. Cancel                  Cancel this tool call
  enter to submit | esc to cancel
`

const nativeCommandFixture = `  Would you like to run the following command?

  Reason: Compare sample output
  $ API_KEY=FAKE_FIXTURE_VALUE printf '%s' demo

  › 1. Yes, proceed
    2. Yes for this session
    3. Yes for this command prefix
    4. No, and tell Codex what to do differently

  Press enter to confirm or esc to cancel
`

func TestQuickActionsOpensExactNativeApproval(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 150, 36
	a, _ := nativeApprovalPane(t, m, "sibling-a")
	b, change := nativeApprovalPane(t, m, "sibling-b")
	m.sessions = []store.Session{a, b}
	m.rebuildRows()
	m.selectSessionRow(t, a.Name)

	firstA := readNativeApprovalFixture(t, m, a)
	firstB := readNativeApprovalFixture(t, m, b)
	if firstA.Screen != firstB.Screen || firstA.Ref == firstB.Ref {
		t.Fatalf("identical siblings need different references: %q and %q", firstA.Ref, firstB.Ref)
	}
	pasteApprovalAction(t, m, firstB.Action)
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Open the exact Codex approval") {
		t.Fatalf("the operator action was missing from the rendered palette:\n%s", view)
	}
	m.handleKey(enterKey())
	selected, _ := m.selected()
	if selected.ID != b.ID || m.mode != modeFocus {
		t.Fatalf("the sibling-specific approval focused %q in mode %v", selected.ID, m.mode)
	}
	if got := ansi.Strip(m.View().Content); !strings.Contains(got, "Always allow") || !strings.Contains(got, "Cancel") {
		t.Fatalf("the native options are missing from the rendered focus:\n%s", got)
	}

	// The preview still shows the first dialog when the operator opens the
	// palette. The action must read the real pane after it has changed.
	m.mode = modeList
	if err := os.WriteFile(change, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitNativeFixture(t, m, b.ID, "Compare sample output")
	pasteApprovalAction(t, m, firstB.Action)
	m.handleKey(enterKey())
	if m.mode != modeList || !strings.Contains(m.errBar.text, "expired") {
		t.Fatalf("stale approval opened in mode %v with result %q", m.mode, m.errBar.text)
	}

	newB := readNativeApprovalFixture(t, m, b)
	if len(newB.Choices) != 4 || newB.Ref == firstB.Ref {
		t.Fatalf("replacement command handoff = %+v", newB)
	}
	pasteApprovalAction(t, m, newB.Action)
	m.handleKey(enterKey())
	view := ansi.Strip(m.View().Content)
	for _, text := range []string{"Compare sample output", "printf", "Yes, proceed", "Yes for this session", "Yes for this command prefix", "No, and tell Codex"} {
		if !strings.Contains(view, text) {
			t.Errorf("command approval is missing %q:\n%s", text, view)
		}
	}
	if strings.Contains(view, "FAKE_FIXTURE_VALUE") {
		t.Fatalf("the command credential reached the rendered board:\n%s", view)
	}
	t.Logf("Synthetic focused command approval:\n%s", view)
}

func nativeApprovalPane(t *testing.T, m *Model, id string) (store.Session, string) {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range map[string]string{"first": nativeMCPFixture, "next": nativeCommandFixture} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sess := store.Session{ID: id, Name: id, Tool: "codex", Cwd: dir, Status: status.Waiting, CreatedAt: time.Now()}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	cmd := fmt.Sprintf("cd %q && cat first && while [ ! -e advance ]; do sleep 0.02; done && printf '\\033[2J\\033[H' && cat next && exec cat", dir)
	if err := m.tmux.Create(id, dir, cmd, nil, 100, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(id) })
	awaitNativeFixture(t, m, id, "enter to submit")
	return sess, filepath.Join(dir, "advance")
}

func awaitNativeFixture(t *testing.T, m *Model, id, marker string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pane, err := m.tmux.CapturePane(id)
		if err == nil && strings.Contains(pane, marker) {
			if _, ready := relayask.NativeScreen("codex", pane); ready {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pane %q never painted %q", id, marker)
}

func readNativeApprovalFixture(t *testing.T, m *Model, sess store.Session) *relayask.NativeApproval {
	t.Helper()
	at := time.Now()
	pane, err := m.tmux.CapturePane(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := relayask.ObserveNative(m.store, sess, m.engine, pane, at)
	if err != nil || approval == nil {
		t.Fatalf("could not observe native approval: %+v, %v", approval, err)
	}
	return approval
}

func pasteApprovalAction(t *testing.T, m *Model, action string) {
	t.Helper()
	m.handleKey(key("ctrl+k"))
	if m.mode != modeQuickActions {
		t.Fatal("Quick actions did not open")
	}
	m.Update(tea.PasteMsg{Content: action})
	if m.actions.input.Value() != action {
		t.Fatalf("paste set action %q, want %q", m.actions.input.Value(), action)
	}
}
