package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// The mute key stores a flag on the session and the row wears it as its
// state: "muted" in place of the pane status, kept on the list rather than
// dropped from it.
func TestMuteKeyStoresTheFlagAndTheRowReadsMuted(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "busy": status.Working})
	m.rebuildRows()
	m.selectSessionRow(t, "ask")

	updated, _ := m.handleKey(key("ctrl+m"))
	m = updated.(*Model)
	ask := sessionNamed(t, m, "ask")
	if !ask.Muted {
		t.Fatalf("M did not mute: %s", m.errBar.text)
	}
	stored, err := m.store.Get(ask.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !stored.Muted {
		t.Fatal("the mute never reached the store")
	}
	rail := triageRail(m)
	if !strings.Contains(rail, mutedStatusLabel) {
		t.Fatalf("a muted row does not read %q:\n%s", mutedStatusLabel, rail)
	}
	if strings.Contains(rail, "waiting") {
		t.Fatalf("a muted row still reads its pane status:\n%s", rail)
	}
	if m.needsPerson(ask) || m.triageWalkable(ask) {
		t.Fatal("a muted session still counts as on the operator's queue")
	}

	// The same key puts it back.
	updated, _ = m.handleKey(key("ctrl+m"))
	m = updated.(*Model)
	if sessionNamed(t, m, "ask").Muted {
		t.Fatal("M did not unmute")
	}
	stored, err = m.store.Get(sessionNamed(t, m, "ask").ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if stored.Muted {
		t.Fatal("unmuting never reached the store")
	}
}

// A persistently muted session stays on the triage rail reading "muted",
// sorted last, and the drain walks past it until it is explicitly unmuted.
func TestMutedSessionStaysVisibleButSkippedInTriageUntilUnmuted(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "other": status.Waiting})
	m.rebuildRows()
	m.selectSessionRow(t, "ask")
	updated, _ := m.handleKey(key("ctrl+m"))
	m = updated.(*Model)

	m.triage = true
	m.rebuildRows()
	rail := triageRail(m)
	if !strings.Contains(rail, "ask") {
		t.Fatalf("a muted session left the triage rail:\n%s", rail)
	}
	if !strings.Contains(rail, mutedStatusLabel) {
		t.Fatalf("a muted session does not read %q in triage:\n%s", mutedStatusLabel, rail)
	}
	if names := sessionNames(m); len(names) != 2 || names[1] != "ask" {
		t.Fatalf("triage queue = %v, want ask sorted last", names)
	}
	if cmd := m.enterTriageHead(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if got := focusedName(t, m); got != "other" {
		t.Fatalf("the drain handed over %q, want other", got)
	}

	// Unmuting from the list returns the row to its queue position.
	m.mode = modeList
	m.triage = false
	m.rebuildRows()
	m.selectSessionRow(t, "ask")
	updated, _ = m.handleKey(key("ctrl+m"))
	m = updated.(*Model)
	m.triage = true
	m.rebuildRows()
	if rail := triageRail(m); !strings.Contains(rail, "ask") {
		t.Fatalf("an unmuted session did not return to triage:\n%s", rail)
	}
	if names := sessionNames(m); len(names) != 2 {
		t.Fatalf("triage queue = %v, want both sessions back", names)
	}
}

// The skip key on a muted row is the way back: it un-mutes rather than
// refusing the row as one that is not waiting on anybody.
func TestSkipKeyUnmutesADurablyMutedRow(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	m.rebuildRows()
	m.selectSessionRow(t, "ask")
	updated, _ := m.handleKey(key("ctrl+m"))
	m = updated.(*Model)

	updated, _ = m.handleKey(key("alt+."))
	m = updated.(*Model)
	if sessionNamed(t, m, "ask").Muted {
		t.Fatalf(`"." did not unmute the row: %s`, m.errBar.text)
	}
}

// A muted child stays visible at the end of triage without lifting its parent.
func TestMutedChildStaysVisibleButSkippedInTriage(t *testing.T) {
	m := childModel(t)
	for i := range m.sessions {
		if m.sessions[i].ID == "c2" {
			m.sessions[i].Muted = true
		}
	}
	m.triage = true
	m.rebuildRows()
	if got := joined(rowIDs(m)); !strings.Contains(got, "c2") {
		t.Fatalf("triage rows = %q, want the muted child kept on the rail", got)
	}
	if rail := triageRail(m); !strings.Contains(rail, mutedStatusLabel) {
		t.Fatalf("a muted child does not read %q in triage:\n%s", mutedStatusLabel, rail)
	}
	if ids := rowIDs(m); ids[len(ids)-1] != "c2" {
		t.Fatalf("triage rows = %v, want the muted child after every unmuted row", ids)
	}
}

func TestTriageMovesMutedRowsBelowUnmutedDescendantsAndSiblings(t *testing.T) {
	for _, tc := range []struct {
		mutedIDs                    []string
		childDepth, grandchildDepth int
	}{
		{[]string{"p1"}, 0, 1},
		{[]string{"c1", "c2"}, 0, 0},
		{[]string{"p1", "c2"}, 1, 0},
	} {
		mutedIDs := tc.mutedIDs
		t.Run(joined(mutedIDs), func(t *testing.T) {
			m := childModel(t)
			m.sessions = append(m.sessions, childSess("g1", "nested", m.sessions[0].Group, "c2", status.Idle, time.Minute))
			for i := range m.sessions {
				for _, id := range mutedIDs {
					if m.sessions[i].ID == id {
						m.sessions[i].Muted = true
					}
				}
			}
			m.extUIs = []ExtensionUI{{Owner: "caption", OpenHeader: func(Press) error { return nil }}}
			m.extHeaders = map[string][]extHeader{"c2": {{owner: "caption", spans: []Span{{Text: "child work"}}}}}
			m.triage = true
			// The partition is about where a row sits once drawn, so open
			// every branch: the queue's own fold is childfold_test.go's.
			for _, sess := range m.sessions {
				m.setChildrenFolded(sess.ID, false)
			}
			m.rebuildRows()
			if ids := rowIDs(m); len(ids) != len(m.sessions) {
				t.Fatalf("triage rows = %v, want every session visible", ids)
			}
			seenMuted := false
			for i, row := range m.rows {
				if seenMuted && !row.sess.Muted {
					t.Fatalf("unmuted row %s followed a muted row in %v", row.sess.ID, rowIDs(m))
				}
				seenMuted = seenMuted || row.sess.Muted
				if row.isSession() && row.sess.ID == "c2" && row.depth != tc.childDepth {
					t.Fatalf("child depth = %d, want %d", row.depth, tc.childDepth)
				}
				if row.isSession() && row.sess.ID == "g1" && row.depth != tc.grandchildDepth {
					t.Fatalf("grandchild depth = %d, want %d", row.depth, tc.grandchildDepth)
				}
				if row.isHead() && (i+1 == len(m.rows) || !m.rows[i+1].isSession() || m.rows[i+1].sess.ID != row.sess.ID) {
					t.Fatalf("header for %s separated from its session", row.sess.ID)
				}
			}
		})
	}
}

// A question the parent is answering folds its child off the rail, but not a
// muted one: the mute is the operator's, and the rail is where they undo it.
func TestMutedChildStaysVisibleInTriageWhileItsParentOwnsItsQuestion(t *testing.T) {
	m := childModel(t)
	owned := func(muted bool) {
		for i := range m.sessions {
			if m.sessions[i].ID == "c2" {
				m.sessions[i].Muted = muted
				m.sessions[i].LastStatusAt = time.Now().Add(-time.Minute)
			}
		}
		m.answerableWait = map[string]bool{"c2": true}
		m.triageLiveness = triageLivenessFromScan(time.Now(), m.sessions, map[string]int{"p1": 1})
		m.triage = true
		m.rebuildRows()
	}
	owned(false)
	if got := joined(rowIDs(m)); strings.Contains(got, "c2") {
		t.Fatalf("triage rows = %q, want the parent-owned child folded away", got)
	}
	owned(true)
	if got := joined(rowIDs(m)); !strings.Contains(got, "c2") {
		t.Fatalf("triage rows = %q, want the muted child kept on the rail", got)
	}
}

func TestMutedChildDoesNotLiftItsParent(t *testing.T) {
	parent := childSess("p1", "worker", "build", "", status.Working, time.Hour)
	waiting := childSess("c1", "helper", "build", "p1", status.Waiting, 30*time.Minute)
	waiting.Muted = true
	idle := childSess("s9", "other", "build", "", status.Idle, 2*time.Hour)
	queue := []store.Session{parent, idle}
	kids := map[string][]store.Session{"p1": {waiting}}
	(&Model{}).sortTriageWithChildren(queue, kids)
	if queue[0].ID != "s9" {
		t.Fatalf("queue leads with %s, want the idle row, since a muted child lifts nothing", queue[0].ID)
	}
}

// A muted row reads "muted", so search finds it by that word.
func TestSearchFindsAMutedRowByItsLabel(t *testing.T) {
	sess := childSess("c1", "helper", "build", "", status.Waiting, time.Minute)
	if matchesMetadata(sess, "", mutedStatusLabel) {
		t.Fatal("an unmuted row matched the muted label")
	}
	sess.Muted = true
	if q := search.ParseQuery(mutedStatusLabel); literalMetadataTerms(sess, "", q) != q.Full() {
		t.Fatal("literal search missed a muted row by the label it shows")
	}
	if _, ok := fuzzyMetadataScore(sess, mutedStatusLabel); !ok {
		t.Fatal("fuzzy search missed a muted row by the label it shows")
	}
}

// Muting the selected row under w takes it off the filter: the hold that keeps
// the cursor's row listed is for a status that moved, not for a mute.
func TestAttentionFilterDropsTheRowMutedUnderTheCursor(t *testing.T) {
	m := childModel(t)
	m.statusFilter = statusFilterAttention
	m.rebuildRows()
	for i, row := range m.rows {
		if row.isSession() && row.sess.ID == "c2" {
			m.cursor = i
		}
	}
	if sess, ok := m.selected(); !ok || sess.ID != "c2" {
		t.Fatal("the waiting child is not selectable under w")
	}
	for i := range m.sessions {
		if m.sessions[i].ID == "c2" {
			m.sessions[i].Muted = true
		}
	}
	for _, sess := range m.computeListedSessions() {
		if sess.ID == "c2" {
			t.Fatal("the row muted under the cursor stayed on w")
		}
	}
}

// The attention filter keeps a muted branch out: a muted row's own escalation
// does not hold it on w, and a muted child does not hold its parent there.
func TestAttentionFilterLeavesMutedBranchesOut(t *testing.T) {
	m := childModel(t)
	m.statusFilter = statusFilterAttention
	parent := m.sessions[0]
	if !m.attentionViaChild(parent) {
		t.Fatal("the children needing a person did not hold their parent on w before any mute")
	}
	for i := range m.sessions {
		if m.sessions[i].ParentID == parent.ID {
			m.sessions[i].Muted = true
		}
	}
	if m.attentionViaChild(parent) {
		t.Fatal("muted children still hold their parent on w")
	}
	m.extAttention = map[string]Attention{parent.ID: {NeedsPerson: true}}
	parent.Muted = true
	if m.attentionViaChild(parent) {
		t.Fatal("a muted row's own escalation still holds it on w")
	}
}

// A muted parent takes its unmuted children off w with it. Without that the
// waiting child stays listed, loses its parent, and paints as a top-level row.
func TestAttentionFilterDropsChildrenOfAMutedParent(t *testing.T) {
	m := childModel(t)
	m.statusFilter = statusFilterAttention
	m.sessions[0].Muted = true
	m.rebuildRows()
	for _, sess := range m.computeListedSessions() {
		if sess.ID == "p1" || sess.ParentID == "p1" {
			t.Fatalf("%s from the muted branch stayed on w", sess.ID)
		}
	}
	if got := joined(rowIDs(m)); strings.Contains(got, "c2") {
		t.Fatalf("rows = %q, want the muted parent's waiting child left out", got)
	}
}

// A muted row that is still working shows the mute mark on its conversation
// status row, not the working spinner.
func TestMutedWorkingRowDropsTheSpinner(t *testing.T) {
	m := childModel(t)
	m.sessions[0].Muted = true
	m.rebuildRows()
	m.conversation = &conversationView{hovered: -1}
	for i, row := range m.rows {
		if row.isSession() && row.sess.ID == "p1" {
			m.cursor = i
		}
	}
	if !m.conversationWorking() {
		t.Fatal("the working row is not drawn for the selected working session")
	}
	rows := m.withWorkingRow(nil, 80)
	got := ansi.Strip(rows[len(rows)-1])
	if !strings.HasPrefix(got, mutedGlyph()) || !strings.Contains(got, mutedStatusLabel) {
		t.Fatalf("working row = %q, want the mute mark beside %q", got, mutedStatusLabel)
	}
	for _, frame := range startupFrames {
		if strings.HasPrefix(got, ansi.Strip(frame)) {
			t.Fatalf("working row = %q still leads with the spinner", got)
		}
	}
}

// ctrl+m mutes from the list and from inside a focused session. Without an
// enhanced keyboard protocol the terminal sends it as enter, which stays a
// submit; the test presses the chord as the enhanced protocol reports it.
func TestCtrlMMutesOnBothScreens(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "rest": status.Idle})
	ctrlM := tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl}

	m.selectSessionRow(t, "rest")
	pressKey(t, m, ctrlM)
	if !sessionNamed(t, m, "rest").Muted {
		t.Fatalf("ctrl+m on the list did not mute: %s", m.errBar.text)
	}

	m.enterFocusOn(t, "ask")
	if _, _ = m.handleFocusKey(ctrlM); m.mode != modeFocus {
		t.Fatalf("ctrl+m left focus for mode %v", m.mode)
	}
	if got, _ := m.store.Get(sessionID(t, m, "ask")); !got.Muted {
		t.Fatal("ctrl+m in focus never reached the store")
	}
	if _, _ = m.handleFocusKey(ctrlM); sessionNamed(t, m, "ask").Muted {
		t.Fatal("ctrl+m in focus did not unmute")
	}
}

func TestUnmuteAllListedRespectsSearch(t *testing.T) {
	for _, tc := range []struct {
		name             string
		query            string
		paneText         string
		history          bool
		wantVisibleMuted bool
		wantHiddenMuted  bool
	}{
		{name: "no search"},
		{name: "metadata", query: "  VISIBLE  ", wantHiddenMuted: true},
		{name: "pane", query: "needle987", paneText: "needle987", wantHiddenMuted: true},
		{name: "history", query: "needle987", history: true, wantHiddenMuted: true},
		{name: "no matches", query: "needle987", wantVisibleMuted: true, wantHiddenMuted: true},
		{name: "muted label", query: "muted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			liveTriageFleet(t, m, map[string]string{"visible": status.Waiting, "hidden": status.Waiting})
			for i := range m.sessions {
				if err := m.store.SetMuted(m.sessions[i].ID, true); err != nil {
					t.Fatal(err)
				}
				m.sessions[i].Muted = true
			}
			visible := sessionNamed(t, m, "visible")
			hidden := sessionNamed(t, m, "hidden")
			m.search = tc.query
			m.searchText = map[string]string{visible.ID: tc.paneText}
			if tc.history {
				m.historyQuery = tc.query
				m.historyHits = map[string]search.Hit{visible.ID: {Key: visible.ID, Terms: 1}}
			}
			m.rebuildRows()
			wantApplies := !tc.wantVisibleMuted || !tc.wantHiddenMuted
			if got := m.applies(keymap.ContextList, keymap.UnmuteAll, treeRow{}); got != wantApplies {
				t.Errorf("unmute-all applies = %v, want %v", got, wantApplies)
			}
			m.unmuteAllListed()
			if m.applies(keymap.ContextList, keymap.UnmuteAll, treeRow{}) {
				t.Error("unmute-all still offered after unmuting every match")
			}
			for id, want := range map[string]bool{visible.ID: tc.wantVisibleMuted, hidden.ID: tc.wantHiddenMuted} {
				sess, ok := m.sessionByID(id)
				if !ok {
					t.Fatalf("session %s missing from model", id)
				}
				if sess.Muted != want {
					t.Errorf("%s local muted = %v, want %v", sess.Name, sess.Muted, want)
				}
				stored, err := m.store.Get(sess.ID)
				if err != nil {
					t.Fatal(err)
				}
				if stored.Muted != want {
					t.Errorf("%s stored muted = %v, want %v", sess.Name, stored.Muted, want)
				}
			}
		})
	}
}

func TestMutingInTriageMovesToTheNextSession(t *testing.T) {
	for _, focused := range []bool{false, true} {
		t.Run(fmt.Sprintf("focused=%t", focused), func(t *testing.T) {
			m := queuedKillFleet(t)
			m.triage = true
			m.autoProceed = false
			m.rebuildRows()
			if focused {
				m.enterFocusOn(t, "ask")
			} else {
				m.selectSessionRow(t, "ask")
			}
			updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl})
			m = updated.(*Model)
			if m.mode != modeFocus {
				t.Fatalf("muting left mode %v, want focus", m.mode)
			}
			if got := focusedName(t, m); got != "zap" {
				t.Fatalf("muting handed over %q, want zap", got)
			}
			if !sessionNamed(t, m, "ask").Muted {
				t.Fatal("the session left behind was not muted")
			}
			if m.triageResume {
				t.Fatal("the drain stayed pending after entering the next session")
			}
		})
	}
}

func TestMutingTheLastTriageSessionLeavesTheDrainOpen(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	m.triage = true
	m.rebuildRows()
	m.enterFocusOn(t, "ask")

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl})
	m = updated.(*Model)
	if m.mode != modeList || !m.triageResume || !m.triage {
		t.Fatalf("muting the last session left mode %v, triage %t, resume %t", m.mode, m.triage, m.triageResume)
	}
	if !sessionNamed(t, m, "ask").Muted {
		t.Fatal("the last session was not muted")
	}

	updated, _ = m.handleKey(key("ctrl+m"))
	m = updated.(*Model)
	if m.mode != modeList || sessionNamed(t, m, "ask").Muted {
		t.Fatalf("unmuting should stay on the list, got mode %v", m.mode)
	}
}
