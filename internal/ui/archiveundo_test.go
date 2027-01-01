package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/store"
)

// answerDialog says yes to the dialog on screen, ticking its box first when
// it has one.
func answerDialog(t testing.TB, m *Model) {
	t.Helper()
	if m.mode != modeConfirmDelete {
		t.Fatalf("no confirmation on screen; mode is %v", m.mode)
	}
	if m.confirm.ack != "" {
		m.handleConfirmKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	}
	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.applyCmd(t, cmd)
}

// archived reports whether a named session is filed away, read back off the
// store rather than off the board: the board hides archived rows, so a row
// that has merely scrolled out of the tree would read the same as one that
// was archived.
func archived(t testing.TB, m *Model, name string) bool {
	t.Helper()
	sessions, err := m.store.ListSessions(true)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	for _, sess := range sessions {
		if sess.Name == name {
			return sess.Archived
		}
	}
	t.Fatalf("no session named %q in the store", name)
	return false
}

// Nothing stored means x does not ask, since the archive can be undone; a
// stored "always" still brings the dialog back.
func TestArchiveSkipsTheDialogUnlessAskedTo(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := storedArchiveConfirm(st); got != archiveConfirmNever {
		t.Fatalf("unset archive_confirm read as %q, want %q", got, archiveConfirmNever)
	}

	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("a stored always did not raise the dialog; mode is %v", m.mode)
	}
	if archived(t, m, "alpha") {
		t.Error("the session was archived before the dialog was answered")
	}
}

// With the setting off, x on one session files it away on the keystroke, and
// says so -- naming the way back, which is what the dialog it replaced used
// to do.
func TestArchiveWithoutAskingFilesItAndNamesTheWayBack(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.archiveConfirm = archiveConfirmNever
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete {
		t.Fatal("x still raised the dialog with the setting off")
	}
	if !archived(t, m, "alpha") {
		t.Fatalf("alpha was not archived; bar says %q", m.errBar.text)
	}
	if !m.errBar.worked() {
		t.Errorf("the notice read as a failure: %q", m.errBar.text)
	}
	if undo := m.hintKey(keymap.ContextList, keymap.UndoArchive); !strings.Contains(m.errBar.text, undo+" undoes it") {
		t.Errorf("notice %q does not name %q, the way to take it back", m.errBar.text, undo)
	}
	// The notice goes; the reason stays on the row, naming the key and the
	// setting that let it through without a dialog.
	why := archiveReasonOf(t, m, "alpha")
	if !strings.Contains(why, "archived from the board list with "+m.hintKey(keymap.ContextList, keymap.Archive)) ||
		!strings.Contains(why, "archive confirm is off in settings") {
		t.Errorf("archive reason = %q, want the key and the confirm setting named", why)
	}
}

// archiveReasonOf reads the reason recorded for a named session's archive.
func archiveReasonOf(t testing.TB, m *Model, name string) string {
	t.Helper()
	sessions, err := m.store.ListSessions(true)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	for _, sess := range sessions {
		if sess.Name == name {
			why, err := m.store.ArchiveReason(sess.ID)
			if err != nil {
				t.Fatalf("ArchiveReason: %v", err)
			}
			return why
		}
	}
	t.Fatalf("no session named %q in the store", name)
	return ""
}

// The wide gestures keep their dialog whatever the setting says. A silent
// answer is safe because the operator picked the session out; x on a group
// and X on the whole view are not that.
func TestTheWideArchiveGesturesStillAsk(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("team", dir); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	createSession(t, m, "alpha", dir, "team")
	createSession(t, m, "beta", dir, "team")
	m.archiveConfirm = archiveConfirmNever

	m.selectGroupRow(t, "team")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("x on a group skipped the dialog; mode is %v", m.mode)
	}
	m.mode, m.confirm = modeList, confirmTarget{}

	if _, cmd := m.archiveAllLive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("X skipped the dialog; mode is %v", m.mode)
	}
	if m.confirm.ack == "" {
		t.Error("X lost its tick")
	}
}

// The incident this closes: with the setting off, x on a parent ended it and
// every session it spawned on one keystroke, with no dialog to name them or
// offer k. A kill that reaches past the one window always asks, and the
// dialog never offers to stop asking.
func TestArchiveThatTakesChildrenAlwaysAsks(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "parent", t.TempDir(), "")
	m.selectSessionRow(t, "parent")
	child := spawnTerminal(t, m)
	m.archiveConfirm = archiveConfirmNever

	m.selectSessionRow(t, "parent")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("x on a parent with a child skipped the dialog; mode is %v", m.mode)
	}
	if archived(t, m, "parent") {
		t.Fatal("the parent was archived before the dialog was answered")
	}
	if m.confirmSilenceable() {
		t.Fatal("a kill that takes children should not offer don't ask again")
	}
	if strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("the dialog offers don't ask again:\n%s", cardText(m))
	}
	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.applyCmd(t, cmd)
	if !archived(t, m, "parent") {
		t.Fatalf("y did not archive the parent; bar says %q", m.errBar.text)
	}
	if !archived(t, m, child.Name) {
		t.Fatalf("y did not take the child along; bar says %q", m.errBar.text)
	}
	if m.archiveConfirm != archiveConfirmNever {
		t.Fatalf("answering the forced dialog changed the setting to %q", m.archiveConfirm)
	}
}

// U is the undo the setting is paid for with: the session comes back out of
// the archive and back onto the board.
func TestUndoBringsTheLastArchiveBack(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.archiveConfirm = archiveConfirmNever
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !archived(t, m, "alpha") {
		t.Fatalf("alpha was not archived; bar says %q", m.errBar.text)
	}

	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if archived(t, m, "alpha") {
		t.Fatalf("U left alpha archived; bar says %q", m.errBar.text)
	}
	if !m.errBar.worked() {
		t.Errorf("the undo notice read as a failure: %q", m.errBar.text)
	}
}

// A confirmed archive is offered back too. The dialog said what was about to
// happen, not that it was meant, and a mis-keyed y is as worth taking back
// as a mis-keyed x.
func TestAConfirmedArchiveIsAlsoUndoable(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	answerDialog(t, m)
	if !archived(t, m, "alpha") {
		t.Fatalf("alpha was not archived; bar says %q", m.errBar.text)
	}

	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if archived(t, m, "alpha") {
		t.Errorf("U left a confirmed archive in place; bar says %q", m.errBar.text)
	}
}

// The undo relaunches the session, and its entry in the launch pacer's queue
// is written under the config directory off the event loop. Waiting on
// paceRecords has to cover that write, or a test's cleanup removes the
// directory while the write is still filling it.
func TestPaceRecordsCoverTheUndosRelaunch(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.archiveConfirm = archiveConfirmNever
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.paceRecords == nil {
		t.Fatal("the relaunch left nothing to wait for")
	}
	m.paceRecords.Wait()
	queue, err := os.ReadFile(filepath.Join(m.configDir(), launchpace.FileName))
	if id := sessionID(t, m, "alpha"); err != nil || !strings.Contains(string(queue), id) {
		t.Fatalf("after the wait the pacer's queue holds %q (%v), want an entry for %s", queue, err, id)
	}
}

// The undo is spent once, so a second U cannot re-run a restore that has
// already happened or re-report one that failed.
func TestUndoIsSpentOnce(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.archiveConfirm = archiveConfirmNever
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !strings.Contains(m.errBar.text, "nothing archived") {
		t.Errorf("a second U said %q; it should report there is nothing left to undo", m.errBar.text)
	}
}

// With nothing archived yet, U refuses rather than acting on whatever the
// cursor is on -- which is u's job, not this key's.
func TestUndoRefusesWithNothingArchived(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.undoArchive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if archived(t, m, "alpha") {
		t.Fatal("U archived the row under the cursor")
	}
	if !strings.Contains(m.errBar.text, "nothing archived") {
		t.Errorf("bar said %q, want a report that there is nothing to undo", m.errBar.text)
	}
}

// The footer names undo's key only once there is something to take back.
func TestTheFooterNamesUndoOnlyAfterAnArchive(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "alpha", dir, "")
	createSession(t, m, "beta", dir, "")
	m.archiveConfirm = archiveConfirmNever
	m.selectSessionRow(t, "beta")
	if legendPair(m.rowLegend(), m.tightCap(keymap.ContextList, keymap.UndoArchive)) {
		t.Error("the footer named undo with nothing archived")
	}
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.selectSessionRow(t, "beta")
	if !legendPair(m.rowLegend(), m.tightCap(keymap.ContextList, keymap.UndoArchive)) {
		t.Error("the footer did not name undo after an archive")
	}
}

func legendPair(section legendSection, key string) bool {
	for _, pair := range section.pairs {
		if pair[0] == key {
			return true
		}
	}
	return false
}

// The choice survives the settings panel and the store, and a value this
// build does not know reads as the safe end of the setting rather than as
// no confirmation at all.
func TestArchiveConfirmRoundTripsAndFailsSafe(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	m.settings.field = settingsFieldArchiveConfirm
	m.applyCmd(t, m.cycleSetting(1))
	if _, cmd := m.saveAndCloseSettings(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.archiveConfirm != archiveConfirmNever {
		t.Fatalf("model archiveConfirm %q, want %q", m.archiveConfirm, archiveConfirmNever)
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmNever {
		t.Fatalf("stored %q, want %q", got, archiveConfirmNever)
	}

	if err := m.store.SetSetting(archiveConfirmSetting, "sometimes"); err != nil {
		t.Fatal(err)
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmAlways {
		t.Errorf("an unknown stored value read as %q; it must fail safe to %q", got, archiveConfirmAlways)
	}
}
