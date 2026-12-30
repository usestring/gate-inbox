package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// deadFamily is a dead parent with two dead children under it, with v's
// cursor on the parent: the set v asks about before reviving.
func deadFamily(t *testing.T, m *Model) []store.Session {
	t.Helper()
	createSession(t, m, "parent", t.TempDir(), "")
	parent := m.sessionRows()[0]
	kids := []store.Session{
		seedSpawnedChild(t, m, parent.ID, "kid-one"),
		seedSpawnedChild(t, m, parent.ID, "kid-two"),
	}
	if err := m.tmux.Kill(parent.ID); err != nil {
		t.Fatalf("kill parent: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "parent")
	return append([]store.Session{parent}, kids...)
}

// A revive ends nothing, so the dialog for a dead parent with dead children
// offers "don't ask again" although it covers several sessions. A answers y
// and writes only revive_confirm; the next v on such a set revives the same
// sessions through the same bulk path without a dialog.
func TestConfirmAlwaysRevivesAndStopsAsking(t *testing.T) {
	m := buildModel(t)
	m.cfg.Relaunch.ConfirmAbove = 10
	family := deadFamily(t, m)

	if _, _ = m.reviveSelected(); m.mode != modeConfirmDelete || m.confirm.action != actionRevive {
		t.Fatalf("no revive dialog; mode %v action %q err %q", m.mode, m.confirm.action, m.errBar.text)
	}
	if !m.confirmSilenceable() || !strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("the revive dialog does not offer don't ask again:\n%s", cardText(m))
	}
	updated, cmd := m.handleConfirmKey(key("A"))
	*m = *updated.(*Model)
	m.drainBulk(t, cmd)
	if got := liveCount(m, family); got != len(family) {
		t.Fatalf("A brought back %d of %d; status %q", got, len(family), m.errBar.text)
	}
	if got := storedConfirmAsk(m.store, reviveConfirmSetting); got != confirmNever {
		t.Fatalf("stored revive_confirm = %q, want %q", got, confirmNever)
	}
	for _, setting := range []string{restartConfirmSetting, deleteConfirmSetting} {
		if got := storedConfirmAsk(m.store, setting); got != confirmAlways {
			t.Fatalf("A on a revive changed %s to %q", setting, got)
		}
	}
	if got := storedArchiveConfirm(m.store); got != archiveConfirmAlways {
		t.Fatalf("A on a revive changed archive_confirm to %q", got)
	}

	for _, sess := range family {
		if err := m.tmux.Kill(sess.ID); err != nil {
			t.Fatalf("kill %s: %v", sess.Name, err)
		}
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "parent")
	updated, cmd = m.reviveSelected()
	*m = *updated.(*Model)
	if m.mode == modeConfirmDelete {
		t.Fatal("the next revive of a dead family still asked")
	}
	m.drainBulk(t, cmd)
	if got := liveCount(m, family); got != len(family) {
		t.Fatalf("the silent revive brought back %d of %d; status %q", got, len(family), m.errBar.text)
	}
}

// The y-only dialog guards a mass launch, so it neither offers to stop
// asking nor is skipped when revive_confirm is already never, and A does
// not answer it.
func TestReviveConfirmNeverStillShowsTheYOnlyDialog(t *testing.T) {
	m := buildModel(t)
	m.cfg.Relaunch.ConfirmAbove = 2
	family := deadFamily(t, m)
	if err := m.store.SetSetting(reviveConfirmSetting, confirmNever); err != nil {
		t.Fatal(err)
	}
	m.reviveConfirm = confirmNever

	if _, cmd := m.reviveSelected(); cmd != nil || m.mode != modeConfirmDelete || !m.confirm.onlyY {
		t.Fatalf("a revive past the threshold skipped its y-only dialog; mode %v onlyY %v", m.mode, m.confirm.onlyY)
	}
	if m.confirmSilenceable() || strings.Contains(cardText(m), "don't ask again") {
		t.Fatalf("the y-only dialog offers don't ask again:\n%s", cardText(m))
	}
	updated, cmd := m.handleConfirmKey(key("A"))
	*m = *updated.(*Model)
	if m.bulk != nil || cmd != nil || liveCount(m, family) != 0 {
		t.Fatal("A answered the y-only dialog as a yes")
	}
}

// Silencing the revive dialog leaves the kill and restart dialogs asking.
func TestReviveConfirmNeverLeavesKillAndRestartAsking(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.reviveConfirm = confirmNever
	m.selectSessionRow(t, "alpha")
	if _, cmd := m.restartSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete || m.confirm.action != actionRestart {
		t.Fatalf("the restart did not ask; mode %v action %q", m.mode, m.confirm.action)
	}
	m.mode, m.confirm = modeList, confirmTarget{}
	if _, cmd := m.archiveSelected(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeConfirmDelete || m.confirm.action != actionArchive {
		t.Fatalf("the kill did not ask; mode %v action %q", m.mode, m.confirm.action)
	}
}

// The settings row cycles, saves, reloads into the board, and an unknown
// stored value reads as asking.
func TestReviveConfirmRoundTripsAndFailsSafe(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	m.settings.field = settingsFieldReviveConfirm
	if row := m.settingsRows(true)[settingsFieldReviveConfirm]; !strings.Contains(row, "ask before reviving") {
		t.Fatalf("settings row = %q", row)
	}
	m.applyCmd(t, m.cycleSetting(1))
	if _, cmd := m.saveAndCloseSettings(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if got := storedConfirmAsk(m.store, reviveConfirmSetting); got != confirmNever {
		t.Fatalf("revive_confirm stored %q, want %q", got, confirmNever)
	}
	if m.reviveConfirm != confirmNever {
		t.Fatalf("the board kept reviveConfirm = %q after save", m.reviveConfirm)
	}
	m.openSettings()
	if m.settings.reviveConfirm != confirmNever {
		t.Fatalf("settings reopened with %q", m.settings.reviveConfirm)
	}
	if err := m.store.SetSetting(reviveConfirmSetting, "sometimes"); err != nil {
		t.Fatal(err)
	}
	if got := storedConfirmAsk(m.store, reviveConfirmSetting); got != confirmAlways {
		t.Fatalf("an unknown value read as %q, want %q", got, confirmAlways)
	}
}

// Children archived on their own stay archived when their dead parent is
// revived, whether or not a listed child comes along with it. A parent that
// is itself archived brings its archived children back.
func TestReviveLeavesArchivedChildrenFiled(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		archiveParent, archiveBoth bool
		wantLive                   []string
	}{
		{name: "one child archived", wantLive: []string{"parent", "kid-two"}},
		{name: "every child archived", archiveBoth: true, wantLive: []string{"parent"}},
		{name: "parent archived too", archiveParent: true, archiveBoth: true, wantLive: []string{"parent", "kid-one", "kid-two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			m.cfg.Relaunch.ConfirmAbove = 10
			m.reviveConfirm = confirmNever
			family := deadFamily(t, m)
			archive := []store.Session{family[1]}
			if tc.archiveBoth {
				archive = append(archive, family[2])
			}
			if tc.archiveParent {
				archive = append(archive, family[0])
				m.showArchived = true
			}
			for _, sess := range archive {
				if err := m.store.SetArchived(sess.ID, true); err != nil {
					t.Fatalf("archive %s: %v", sess.Name, err)
				}
			}
			m.applyCmd(t, m.refreshCmd())
			m.selectSessionRow(t, "parent")

			updated, cmd := m.reviveSelected()
			*m = *updated.(*Model)
			if m.bulk != nil {
				m.drainBulk(t, cmd)
			} else {
				m.applyCmd(t, cmd)
			}
			var live []string
			for _, sess := range family {
				if m.tmux.Exists(sess.ID) {
					live = append(live, sess.Name)
				}
			}
			if !slices.Equal(live, tc.wantLive) {
				t.Fatalf("revived %v, want %v; status %q", live, tc.wantLive, m.errBar.text)
			}
		})
	}
}
