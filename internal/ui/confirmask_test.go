package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
)

// The third choice is offered only where its setting can take effect: one
// thing the operator picked out. A group teardown and the ticked wide sweep
// keep their two answers.
func TestConfirmAlwaysIsOfferedOnlyOnAPickedOutAct(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("team", dir); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	createSession(t, m, "alpha", dir, "team")
	createSession(t, m, "beta", dir, "team")

	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !m.confirmSilenceable() {
		t.Fatal("a kill of one picked-out session should offer don't ask again")
	}
	if !strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("the dialog does not offer don't ask again:\n%s", cardText(m))
	}
	m.mode, m.confirm = modeList, confirmTarget{}

	m.selectGroupRow(t, "team")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.confirmSilenceable() {
		t.Fatal("a group kill should keep both answers")
	}
	if strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("the group dialog offers don't ask again:\n%s", cardText(m))
	}
	m.mode, m.confirm = modeList, confirmTarget{}

	if _, cmd := m.archiveAllLive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.confirmSilenceable() {
		t.Fatal("the ticked sweep should keep both answers")
	}
}

// A writes the action's own setting and answers the dialog in the same
// keystroke, so the next kill of one session never asks again.
func TestConfirmAlwaysKillsAndStopsAsking(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatalf("no dialog to answer; mode is %v", m.mode)
	}
	if _, cmd := m.handleConfirmKey(key("A")); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !archived(t, m, "alpha") {
		t.Fatalf("A did not archive alpha; bar says %q", m.errBar.text)
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmNever {
		t.Fatalf("stored archive_confirm = %q, want %q", got, archiveConfirmNever)
	}

	createSession(t, m, "beta", t.TempDir(), "")
	m.selectSessionRow(t, "beta")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete {
		t.Fatal("the next single-session kill still asked")
	}
	if !archived(t, m, "beta") {
		t.Fatalf("beta was not archived; bar says %q", m.errBar.text)
	}
}

// The restart setting is its own: silencing the kill dialog must not silence
// the restart one, and A on a restart writes only restart_confirm.
func TestConfirmAlwaysRestartsAndStopsAsking(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.restartSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete || m.confirm.action != actionRestart {
		t.Fatalf("no restart dialog; mode %v action %q", m.mode, m.confirm.action)
	}
	if _, cmd := m.handleConfirmKey(key("A")); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if got := storedConfirmAsk(m.store, restartConfirmSetting); got != confirmNever {
		t.Fatalf("stored restart_confirm = %q, want %q", got, confirmNever)
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmAlways {
		t.Fatalf("A on a restart changed archive_confirm to %q", got)
	}

	if _, cmd := m.restartSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete {
		t.Fatal("the next restart still asked")
	}
}

// Deleting an empty group is the one destructive act with nothing running
// under it, so it too offers the choice, and A takes the group and stops
// asking.
func TestConfirmAlwaysDeletesAnEmptyGroupAndStopsAsking(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("team", dir); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectGroupRow(t, "team")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete || m.confirm.action != actionDelete {
		t.Fatalf("no delete dialog; mode %v action %q", m.mode, m.confirm.action)
	}
	if _, cmd := m.handleConfirmKey(key("A")); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if got := storedConfirmAsk(m.store, deleteConfirmSetting); got != confirmNever {
		t.Fatalf("stored delete_confirm = %q, want %q", got, confirmNever)
	}
	if !strings.Contains(m.errBar.text, "deleted") {
		t.Fatalf("the group was not deleted; bar says %q", m.errBar.text)
	}

	if err := m.store.CreateGroup("team2", dir); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectGroupRow(t, "team2")
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete {
		t.Fatal("the next empty-group delete still asked")
	}
	if !strings.Contains(m.errBar.text, "deleted") {
		t.Fatalf("team2 was not deleted; bar says %q", m.errBar.text)
	}
}

// A on a ticked wide sweep is not an answer: the setting never silences it,
// so the key is ignored and the dialog stands.
func TestConfirmAlwaysKeyIsIgnoredOnAWideSweep(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	createSession(t, m, "beta", t.TempDir(), "")
	if _, cmd := m.archiveAllLive(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete || m.confirm.ack == "" {
		t.Fatalf("the sweep did not raise its ticked dialog; mode %v", m.mode)
	}
	if _, cmd := m.handleConfirmKey(key("A")); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatal("A answered the wide sweep")
	}
	if archived(t, m, "alpha") || archived(t, m, "beta") {
		t.Fatal("A archived a session on a wide sweep")
	}
}

// The two new settings round-trip through the panel and the store, and an
// unknown value reads as asking rather than as skipping.
func TestDeleteAndRestartConfirmRoundTripAndFailSafe(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	for _, tc := range []struct {
		field   int
		setting string
	}{
		{settingsFieldDeleteConfirm, deleteConfirmSetting},
		{settingsFieldRestartConfirm, restartConfirmSetting},
	} {
		m.settings.field = tc.field
		m.applyCmd(t, m.cycleSetting(1))
		if _, cmd := m.saveAndCloseSettings(); cmd != nil {
			m.applyCmd(t, cmd)
		}
		if got := storedConfirmAsk(m.store, tc.setting); got != confirmNever {
			t.Fatalf("%s stored %q, want %q", tc.setting, got, confirmNever)
		}
		if err := m.store.SetSetting(tc.setting, "sometimes"); err != nil {
			t.Fatal(err)
		}
		if got := storedConfirmAsk(m.store, tc.setting); got != confirmAlways {
			t.Fatalf("%s read an unknown value as %q, want %q", tc.setting, got, confirmAlways)
		}
	}
}

// A stray A on a dialog that has no setting is not an answer either: restore
// keeps its two keys.
func TestConfirmAlwaysIsIgnoredWhereThereIsNoSetting(t *testing.T) {
	m := buildModel(t)
	m.mode = modeConfirmDelete
	m.confirm = confirmTarget{
		action:   actionRestore,
		sessions: []store.Session{{ID: "one", Name: "alpha"}},
	}
	if _, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: 'A', Text: "A"}); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete {
		t.Fatal("A answered a restore, which has no don't-ask-again")
	}
}

func TestFocusedArchiveCanStopAsking(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		sess := seedSession(t, m.store, store.Session{ID: name, Name: name, Tool: "terminal", Cwd: dir})
		if err := m.tmux.Create(sess.ID, dir, "cat", nil, 120, 30); err != nil {
			t.Fatal(err)
		}
	}
	loadStoredRows(t, m)
	m.enterFocusOn(t, "alpha")
	m.pressMsg(t, ctrlX())

	if m.mode != modeConfirmDelete || !strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("focused archive did not offer to stop asking:\n%s", cardText(m))
	}
	m.pressMsg(t, key("A"))
	if !archived(t, m, "alpha") || m.tmux.Exists("alpha") {
		t.Fatalf("A did not archive the focused session: %q", m.errBar.text)
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmNever {
		t.Fatalf("stored archive confirmation = %q, want %q", got, archiveConfirmNever)
	}

	m.enterFocusOn(t, "beta")
	m.pressMsg(t, ctrlX())
	if m.mode != modeList || !archived(t, m, "beta") || m.tmux.Exists("beta") {
		t.Fatalf("Ctrl+X did not archive the next focused session directly: %q", m.errBar.text)
	}
	if m.undo.label != "beta" || !strings.Contains(m.errBar.text, "undoes it") {
		t.Fatalf("silent archive did not offer to undo beta: undo %q, message %q", m.undo.label, m.errBar.text)
	}
	// Once the notice has gone, the archived row still says what took it:
	// the key pressed inside its pane, and the setting that skipped the ask.
	want := "archived from the board inside its pane with " + m.hintKey(keymap.ContextFocus, keymap.Archive) +
		", without a confirm (archive confirm is off in settings)"
	if why := archiveReasonOf(t, m, "beta"); why != want {
		t.Fatalf("archive reason = %q, want %q", why, want)
	}
	refresh, ok := m.refreshCmd()().(refreshMsg)
	if !ok {
		t.Fatal("the refresh did not report the board")
	}
	m.Update(refresh)
	// The archived view lists the row from the store; the refresh is what
	// brings the reasons in.
	beta, err := m.store.Get("beta")
	if err != nil {
		t.Fatal(err)
	}
	if tag := m.summaryTag(beta, 400, func(s string) string { return s }); !strings.Contains(tag, want) {
		t.Fatalf("the archived row reads %q, without its reason", tag)
	}
}

func TestSilentRestartHonorsReboundConfirmKey(t *testing.T) {
	m := buildModel(t)
	writeKeys(t, m, "[confirm]\nconfirm = [\"ctrl+y\"]\n")
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	sess := m.sessionRows()[0]
	if err := m.store.SetSetting(restartConfirmSetting, confirmNever); err != nil {
		t.Fatal(err)
	}
	m.restartConfirm = confirmNever
	if _, cmd := m.restartSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete || m.errBar.text != "" {
		t.Fatalf("silent restart failed: mode %v, error %q", m.mode, m.errBar.text)
	}
	got, err := m.store.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LaunchTime().After(sess.LaunchTime()) || !m.tmux.Exists(sess.ID) {
		t.Fatal("silent restart did not relaunch the session")
	}
}

func TestSilentEmptyGroupDeleteHonorsReboundConfirmKey(t *testing.T) {
	m := buildModel(t)
	writeKeys(t, m, "[confirm]\nconfirm = [\"ctrl+y\"]\n")
	if err := m.store.CreateGroup("team", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectGroupRow(t, "team")
	if err := m.store.SetSetting(deleteConfirmSetting, confirmNever); err != nil {
		t.Fatal(err)
	}
	m.deleteConfirm = confirmNever
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode == modeConfirmDelete || !strings.Contains(m.errBar.text, "deleted") {
		t.Fatalf("silent deletion failed: mode %v, message %q", m.mode, m.errBar.text)
	}
	groups, err := m.store.Groups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatalf("group still exists: %v", groups)
	}
}
