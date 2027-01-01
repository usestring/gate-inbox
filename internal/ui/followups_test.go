package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A session that ended its turn to wait on a follow-up is not the
// operator's to pick up, so triage leaves it out until the follow-up fires;
// a question it asks meanwhile still comes up.
func TestTriageSkipsASessionWaitingOnAFollowUp(t *testing.T) {
	waiter := store.Session{ID: "a1a10001", Status: status.Finished}
	m := &Model{followUps: map[string]store.FollowUp{waiter.ID: {SessionID: waiter.ID}}}
	if m.inTriageRotation(waiter) {
		t.Fatal("triage hands over a session waiting on its follow-up")
	}
	asking := store.Session{ID: waiter.ID, Status: status.Waiting}
	if !m.inTriageRotation(asking) {
		t.Fatal("triage hides a question from a session waiting on its follow-up")
	}
	delete(m.followUps, waiter.ID)
	if !m.inTriageRotation(waiter) {
		t.Fatal("triage still skips the session after its follow-up fired")
	}
}

// The follow-up pass and the settle pass take turns: settle forgets a
// hibernated id whose row is not dead yet, so one running while the
// follow-up pass stops a session would drop that session's record.
func TestFollowUpHibernationTakesTurnsWithTheSettlePass(t *testing.T) {
	m := buildModel(t)
	m.hibernating = true
	if cmd := m.runFollowUps(); cmd == nil {
		t.Fatal("the follow-up pass did not run")
	} else if msg := cmd().(followUpPassMsg); msg.slept {
		t.Fatal("the follow-up pass hibernated while a settle was running")
	} else {
		m.applyFollowUpPass(msg)
	}
	if !m.hibernating {
		t.Fatal("the follow-up pass released the settle pass's turn")
	}

	m.hibernating = false
	cmd := m.runFollowUps()
	if !m.hibernating {
		t.Fatal("the follow-up pass hibernates without taking the turn")
	}
	if m.settleHibernated() != nil {
		t.Fatal("a settle started during the follow-up pass")
	}
	m.applyFollowUpPass(cmd().(followUpPassMsg))
	if m.hibernating {
		t.Fatal("the follow-up pass kept the turn after it finished")
	}
}
