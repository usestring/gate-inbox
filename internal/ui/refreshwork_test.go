package ui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tracetest"
)

// resumeHeldSnippetsNow resumes the held snippets and settles the baselines
// that leaves in flight, which is what the runtime does with the command.
func (m *Model) resumeHeldSnippetsNow(t testing.TB) {
	t.Helper()
	m.resumeHeldSnippets()
	m.settleHeldProbes(t)
}

// The settle helpers below rebuild an in-flight command from its marker, as
// settleResize does, since applyCmd drops the commands Update returns.

func (m *Model) settleHeldProbes(t testing.TB) {
	t.Helper()
	for _, pending := range m.heldSnippets {
		if held := pending.probing; held != nil {
			updated, _ := m.Update(held.cmd(pending)())
			*m = *updated.(*Model)
		}
	}
}

func (m *Model) settleInstallCheck(t testing.TB) {
	t.Helper()
	if m.install == nil || !m.install.checking {
		return
	}
	m.install.checking = false
	updated, _ := m.Update(m.settleInstall()())
	*m = *updated.(*Model)
}

func (m *Model) settleLeaveOut(t testing.TB) {
	t.Helper()
	var rows []store.Session
	for _, sess := range m.sessions {
		if m.leavingOut[sess.ID] {
			rows = append(rows, sess)
		}
	}
	m.leavingOut = nil
	if _, leave := m.leaveOutPanes(rows); leave != nil {
		updated, _ := m.Update(leave())
		*m = *updated.(*Model)
	}
}

func onBoard(m *Model, id string) bool {
	for _, sess := range m.sessions {
		if sess.ID == id {
			return true
		}
	}
	return false
}

// A refresh took a held snippet's new baseline, looked for a pending
// install's shell and read the PIDs of the panes it was leaving out, all
// through tmux and all before the board could draw again. It now hands the
// three to commands and acts on what they bring back.
func TestARefreshLeavesItsTmuxReadsToCommands(t *testing.T) {
	m := reopening(t)
	setMode(t, m, outsidePanesSetting, paneIgnore)
	sess := spawnedSession(t, m, "claude-hooked")
	adoptForeignPane(t, m, "byhand", "byhand", status.Idle)
	restore := goOffline(t, m)
	m.sendSentence(sess, "ship it", `"ship it"`, true, true)
	head := queuedHeads(t, m)[sess.ID]
	restore()
	// As after a restart: the snippet is held in the store with no baseline.
	m.heldSnippets = nil
	m.heldSnippetsRestored = false
	m.poller.snippetRecipients.Clear()
	m.install = &pendingInstall{sessionID: "installer", name: "install-tool", binary: "tool",
		statusFile: filepath.Join(t.TempDir(), "status")}

	refresh := m.refreshCmd()()
	read := tracetest.Capture(t)
	before := time.Now()
	updated, _ := m.Update(refresh)
	after := time.Now()
	*m = *updated.(*Model)
	// The capture, the shell's has-session and the PID's display-message.
	// The startup pass has tmux work of its own on the loop, which is not
	// this test's.
	moved := map[string]bool{"tmux.capture-pane": true, "tmux.has-session": true, "tmux.display-message": true}
	for _, span := range read() {
		if moved[span.Name] && !span.Start.Before(before) && !span.End.After(after) {
			t.Errorf("the refresh ran %s on the loop", span.Name)
		}
	}

	pending := m.heldSnippets[head.ID]
	if pending == nil || pending.probing == nil {
		t.Fatal("the refresh did not send the held snippet's baseline off the loop")
	}
	if _, ready := m.poller.snippetRecipients.Load(head.ID); ready {
		t.Fatal("the snippet was armed before its baseline was taken")
	}
	if m.install == nil || !m.install.checking {
		t.Fatal("the refresh settled the install on the loop")
	}
	if !m.leavingOut["byhand"] || !onBoard(m, "byhand") {
		t.Fatal("the refresh left the pane out on the loop")
	}

	m.settleHeldProbes(t)
	m.settleInstallCheck(t)
	m.settleLeaveOut(t)
	if _, ready := m.poller.snippetRecipients.Load(head.ID); !ready || pending.probing != nil || pending.probe == nil || pending.sess.ID != sess.ID {
		t.Fatal("the baseline did not arm the snippet once it came back")
	}
	if m.install != nil {
		t.Fatal("an install whose shell is gone is still pending")
	}
	if _, err := m.store.Get("byhand"); err == nil || onBoard(m, "byhand") {
		t.Fatal("the pane being left out is still on the board")
	}
}

// What comes back for something the board has since moved past is dropped,
// not applied to whatever is there now.
func TestLateRefreshReadsAreDropped(t *testing.T) {
	m := buildModel(t)

	gone := &pendingInstall{sessionID: "installer", statusFile: filepath.Join(t.TempDir(), "status")}
	m.install = gone
	check := m.settleInstall()
	next := &pendingInstall{sessionID: "next", statusFile: filepath.Join(t.TempDir(), "status")}
	m.install = next
	m.Update(check())
	if m.install != next || gone.checking {
		t.Fatal("a check for an install that was replaced settled the new one")
	}

	adoptForeignPane(t, m, "byhand", "byhand", status.Idle)
	m.applyCmd(t, nil)
	m.oweTakeover("byhand")
	n, leave := m.leaveOutPanes(m.adoptedCandidates())
	if again, _ := m.leaveOutPanes(m.adoptedCandidates()); n != 1 || again != 0 {
		t.Fatalf("left out %d, then %d more while the first was out", n, again)
	}
	if m.takeover.pending["byhand"] {
		t.Fatal("a pane being left out is still owed the takeover")
	}
	for i := range m.sessions {
		if m.sessions[i].ID == "byhand" {
			m.sessions[i].TmuxPaneID = "%999"
		}
	}
	m.Update(leave())
	if _, err := m.store.Get("byhand"); err != nil || m.leavingOut["byhand"] {
		t.Fatalf("a row whose pane changed was left out anyway: %v", err)
	}
	if len(loadPaneDecisions(m.store).ignoredPaneKeys()) != 0 {
		t.Fatal("the ledger took a pane the row no longer has")
	}

	sess := spawnedSession(t, m, "claude-hooked")
	restore := goOffline(t, m)
	m.sendSentence(sess, "ship it", `"ship it"`, true, true)
	head := queuedHeads(t, m)[sess.ID]
	restore()
	m.heldSnippets = nil
	m.heldSnippetsRestored = false
	m.poller.snippetRecipients.Clear()
	m.resumeHeldSnippets()
	pending := m.heldSnippets[head.ID]
	if pending == nil || pending.probing == nil {
		t.Fatal("no baseline in flight")
	}
	probed := pending.probing.cmd(pending)()
	m.heldSnippets = nil
	m.heldSnippetsRestored = false
	m.Update(probed)
	if _, ready := m.poller.snippetRecipients.Load(head.ID); ready || pending.probe != nil {
		t.Fatal("a baseline for a snippet the board has since reloaded armed it")
	}
}
