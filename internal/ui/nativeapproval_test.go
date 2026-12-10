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

const nativeExecFixture = `  Would you like to run the following command?

  Reason: Check the sample endpoint
  $ TOKEN=FAKE_FIXTURE_VALUE printf '%s' demo

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`printf`" + ` (p)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`

const nativeHookReviewFixture = `  UserPromptSubmit hooks
  1 hook needs review before it can run.

› [!]  1  Sample hook · new

  Command   sample-hook
  Trust     New hook - review required

  t trust · esc back
`

// A prompted-mode Codex session that nobody spawned stops on the same native
// approvals as a child. The poller has to observe it, and the board has to
// offer it by name, for both the three-choice command prompt and the
// four-choice MCP prompt, without typing a single key into either pane.
func TestBoardListsTopLevelCodexApprovals(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 150, 40
	a, advanceA := approvalPane(t, m, "solo-a", nativeExecFixture, "Press enter to confirm")
	b, _ := approvalPane(t, m, "solo-b", nativeExecFixture, "Press enter to confirm")
	c, _ := approvalPane(t, m, "solo-c", nativeMCPFixture, "enter to submit")
	for _, sess := range []store.Session{a, b, c} {
		if sess.ParentID != "" || sess.SpawnedBy != "" || sess.SkipPermissions {
			t.Fatalf("fixture %s must be a top-level prompted session", sess.ID)
		}
	}
	before := map[string]string{}
	for _, id := range []string{a.ID, b.ID, c.ID} {
		before[id] = capturePlain(t, m, id)
	}

	msg, ok := m.poller.refreshOnce().(refreshMsg)
	if !ok {
		t.Fatal("the poll pass did not return a refresh")
	}
	m.Update(msg)
	got := m.nativeApprovals
	if got[a.ID] == nil || got[b.ID] == nil || got[c.ID] == nil {
		t.Fatalf("top-level approvals were not observed: %+v", got)
	}
	if len(got[a.ID].Choices) != 3 || len(got[c.ID].Choices) != 4 {
		t.Fatalf("choices = %d and %d, want 3 and 4", len(got[a.ID].Choices), len(got[c.ID].Choices))
	}
	if got[a.ID].Screen != got[b.ID].Screen || got[a.ID].Ref == got[b.ID].Ref {
		t.Fatalf("identical siblings need different references: %q and %q", got[a.ID].Ref, got[b.ID].Ref)
	}

	m.rebuildRows()
	m.handleKey(key("ctrl+k"))
	view := ansi.Strip(m.View().Content)
	for _, sess := range []store.Session{a, b, c} {
		if !strings.Contains(view, "Open Codex approval in "+sess.Name) {
			t.Fatalf("the palette does not offer %s's approval:\n%s", sess.Name, view)
		}
	}
	matches := m.quickActionMatches()
	if len(matches) < 3 || matches[0].nativeRef == "" || matches[1].nativeRef == "" || matches[2].nativeRef == "" {
		t.Fatalf("waiting approvals do not lead the palette: %+v", matches[:min(3, len(matches))])
	}

	// Typing the sibling's name picks its entry, not the first sibling's
	// identical dialog.
	m.Update(tea.PasteMsg{Content: "approval solo-b"})
	if matches := m.quickActionMatches(); len(matches) == 0 || matches[0].nativeRef != got[b.ID].Ref {
		t.Fatalf("the sibling filter picked %+v", matches)
	}
	m.handleKey(enterKey())
	if selected, _ := m.selected(); selected.ID != b.ID || m.mode != modeFocus {
		t.Fatalf("the sibling's approval focused %q in mode %v (%q)", selected.ID, m.mode, m.errBar.text)
	}
	focused := ansi.Strip(m.View().Content)
	for _, text := range []string{"Yes, proceed", "Yes, and don't ask again", "No, and tell Codex"} {
		if !strings.Contains(focused, text) {
			t.Errorf("the focused command approval is missing %q:\n%s", text, focused)
		}
	}
	if strings.Contains(focused, "FAKE_FIXTURE_VALUE") {
		t.Fatalf("the command credential reached the rendered board:\n%s", focused)
	}
	t.Logf("Synthetic focused three-choice approval:\n%s", focused)
	m.mode = modeList

	// The dialog clears after the pass that listed it. The entry still
	// carries the old reference, and opening it must report that rather than
	// focus a pane that no longer shows it.
	if err := os.WriteFile(advanceA, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitPlain(t, m, a.ID, "hook needs review")
	m.handleKey(key("ctrl+k"))
	var stale quickActionEntry
	for _, entry := range m.quickActionMatches() {
		if entry.nativeRef == got[a.ID].Ref {
			stale = entry
		}
	}
	if stale.nativeRef == "" {
		t.Fatal("the carried entry for the cleared approval is missing")
	}
	m.runQuickAction(stale)
	if m.mode == modeFocus || !strings.Contains(m.errBar.text, "approval cleared") {
		t.Fatalf("a cleared approval opened in mode %v with result %q", m.mode, m.errBar.text)
	}

	msg, _ = m.poller.refreshOnce().(refreshMsg)
	m.Update(msg)
	if m.nativeApprovals[a.ID] != nil || m.nativeApprovals[c.ID] == nil {
		t.Fatalf("after the pass approvals are %+v, want only the live ones", m.nativeApprovals)
	}

	// Opening approvals focused panes; it never typed into them.
	for _, id := range []string{b.ID, c.ID} {
		if now := capturePlain(t, m, id); now != before[id] {
			t.Fatalf("pane %s changed while its approval was opened:\nbefore:\n%s\nafter:\n%s", id, before[id], now)
		}
	}
}

// A live approval whose session cannot be handed over says so, instead of
// closing the palette as if it had worked.
func TestOpenNativeApprovalReportsFocusFailure(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 150, 40
	a, _ := approvalPane(t, m, "solo-hidden", nativeMCPFixture, "enter to submit")
	approval := readNativeApprovalFixture(t, m, a)
	m.sessions = nil
	m.rebuildRows()
	m.openNativeApproval(approval.Ref)
	if m.mode == modeFocus || m.errBar.text == "" {
		t.Fatalf("an unfocusable approval opened in mode %v with result %q", m.mode, m.errBar.text)
	}
}

// approvalPane runs a top-level Codex session showing first, then a hook
// review screen once the returned file exists.
func approvalPane(t *testing.T, m *Model, id, first, marker string) (store.Session, string) {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range map[string]string{"first": first, "next": nativeHookReviewFixture} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sess := store.Session{ID: id, Name: id, Tool: "codex", Cwd: dir, Status: status.Waiting, CreatedAt: time.Now()}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	// The background sleep keeps a child under the shell for the whole run,
	// the way an agent's process tree looks to the poller.
	// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
	cmd := fmt.Sprintf("cd %q && { sleep 3600 & } && cat first && while [ ! -e advance ]; do sleep 0.02; done && printf '\\033[2J\\033[H' && cat next && sleep 3600; :", dir)
	if err := m.tmux.Create(id, dir, cmd, nil, 100, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(id) })
	awaitPlain(t, m, id, marker)
	m.sessions = append(m.sessions, sess)
	return sess, filepath.Join(dir, "advance")
}

func capturePlain(t *testing.T, m *Model, id string) string {
	t.Helper()
	pane, err := m.tmux.CapturePane(id)
	if err != nil {
		t.Fatal(err)
	}
	return ansi.Strip(pane)
}

func awaitPlain(t *testing.T, m *Model, id, marker string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pane, err := m.tmux.CapturePane(id); err == nil && strings.Contains(ansi.Strip(pane), marker) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pane %q never painted %q", id, marker)
}
