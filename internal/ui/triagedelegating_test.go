package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// delegatingFleet is a board with a parent at rest on a fan-out beside
// sessions that really are done, laid over the way the poller lays it.
func delegatingFleet(t *testing.T, m *Model, helper string) {
	t.Helper()
	base := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	for i, sess := range []store.Session{
		// The lead has waited longest, so on its own pane's reading it would
		// head the finished tier.
		{ID: "lead0001", Name: "lead", Status: status.Finished},
		{ID: "help0001", Name: "helper", ParentID: "lead0001", SpawnedBy: "lead0001", Status: helper},
		{ID: "done0001", Name: "done", Status: status.Finished},
		{ID: "rest0001", Name: "rest", Status: status.Idle},
	} {
		sess.Tool = "claude"
		sess.Cwd = "/tmp"
		sess.CreatedAt = base
		sess.LastStatusAt = base.Add(time.Duration(i) * time.Minute)
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatalf("create session %q: %v", sess.ID, err)
		}
	}
	loadStoredRows(t, m)
	shown, err := m.poller.delegated(m.sessions)
	if err != nil {
		t.Fatalf("delegated: %v", err)
	}
	m.sessions = shown
	m.triage = true
	m.rebuildRows()
}

func TestTriageSkipsDelegatingProgress(t *testing.T) {
	for _, smart := range []bool{false, true} {
		m := buildModel(t)
		m.smartTriage = smart
		delegatingFleet(t, m, status.Working)
		for i, sess := range m.sessions {
			switch sess.Name {
			case "lead":
				m.sessions[i].Priority = priority.Urgent
				m.queuedMessages = map[string]int{sess.ID: 1}
			case "done":
				m.sessions[i].Status = status.Waiting
			case "rest":
				m.sessions[i].Status = status.Errored
			}
		}
		child := childSess("progress", "progress", "", "lead0001", status.Finished, time.Minute)
		m.sessions = append(m.sessions, child)
		m.rebuildRows()

		assertRail(t, m, "done", "rest", "lead")
		if got := drainOrder(m); !slices.Equal(got, []string{"done", "rest"}) {
			t.Fatalf("smart=%v: progress interrupted the drain: %v", smart, got)
		}
		m.selectSessionRow(t, "lead")
		if m.triagePickupReady(m.rows[m.cursor]) {
			t.Fatal("an informational turn can reopen a drained queue")
		}
	}
}

func TestTriageHandsOverAWaitingChildOfADelegatingParent(t *testing.T) {
	for _, relays := range []bool{false, true} {
		m := buildModel(t)
		m.cfg.Delivery.ChildDialogs = new(relays)
		delegatingFleet(t, m, status.Waiting)

		if got := sessionNamed(t, m, "lead").Status; got != status.Delegating {
			t.Fatalf("lead = %q, want delegating while its helper asks", got)
		}
		assertRail(t, m, "lead", "helper", "done", "rest")
		if got := drainOrder(m); !slices.Equal(got, []string{"helper", "done", "rest"}) {
			t.Fatalf("relays=%v: drain = %v, want the waiting child first", relays, got)
		}
	}
}

func TestDelegatingIsOffTheAttentionFilter(t *testing.T) {
	if requiresInput(status.Delegating) || statusFilterAttention.matches(status.Delegating) {
		t.Fatal("a delegated parent is on the attention filter")
	}
}

func TestDelegatingParentReturnsForADialogOrFinalResult(t *testing.T) {
	m := buildModel(t)
	delegatingFleet(t, m, status.Working)
	// A working helper folds behind its parent's badge, so it is taken from
	// the board rather than from the drawn rows.
	lead := sessionNamed(t, m, "lead")
	var child store.Session
	for _, sess := range m.sessions {
		if sess.ID == "help0001" {
			child = sess
		}
	}
	if child.ID == "" {
		t.Fatal("helper is not on the board")
	}
	setStatus := func(id, state string) {
		t.Helper()
		if err := m.store.UpdateStatus(id, state); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string, actionable bool) {
		t.Helper()
		loadStoredRows(t, m)
		shown, err := m.poller.delegated(m.sessions)
		if err != nil {
			t.Fatal(err)
		}
		m.sessions = shown
		m.rebuildRows()
		m.selectSessionRow(t, "lead")
		if got := m.rows[m.cursor].sess.Status; got != want {
			t.Fatalf("parent = %s, want %s", got, want)
		}
		if got := drainOrder(m); slices.Contains(got, "lead") != actionable {
			t.Fatalf("parent = %s, drain = %v, want parent eligible=%v", want, got, actionable)
		}
		if m.triagePickupReady(m.rows[m.cursor]) != actionable {
			t.Fatalf("parent = %s, want drain to reopen for it=%v", want, actionable)
		}
	}

	setStatus(child.ID, status.Waiting)
	if err := m.poller.relayChildQuestion(child, status.Waiting, askPane); err != nil {
		t.Fatal(err)
	}
	question, found, err := m.store.HeadMessage(lead.ID)
	if err != nil || !found || question.SenderID != child.ID || !strings.Contains(question.Body, "Which storefront should the census cover?") {
		t.Fatalf("parent inbox did not contain the child dialog: found=%v, err=%v", found, err)
	}
	m.answerableWait = map[string]bool{child.ID: true}
	check(status.Delegating, false)
	setStatus(lead.ID, status.Working)
	if err := m.store.MarkDelivered(question.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(status.Working, false)
	setStatus(lead.ID, status.Waiting)
	check(status.Waiting, true)
	m.answerableWait = nil
	setStatus(child.ID, status.Working)
	setStatus(lead.ID, status.Errored)
	check(status.Errored, true)
	setStatus(lead.ID, status.Finished)
	check(status.Delegating, false)

	setStatus(child.ID, status.Finished)
	if err := m.poller.relayChildRest(child, status.Finished); err != nil {
		t.Fatal(err)
	}
	report, found, err := m.store.HeadMessage(lead.ID)
	if err != nil || !found {
		t.Fatalf("child completion report found=%v, err=%v", found, err)
	}
	check(status.Delegating, false)

	setStatus(lead.ID, status.Working)
	if err := m.store.MarkDelivered(report.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(status.Working, false)

	setStatus(lead.ID, status.Finished)
	check(status.Finished, true)
}
