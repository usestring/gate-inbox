package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A session's snooze of itself sits out messages from Gate Inbox, other
// sessions and extensions, and lifts on the operator's own line, so their
// reply is not hidden from them. A snooze the operator set does not lift.
func TestASelfSnoozeLiftsOnTheOperatorsLineOnly(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "claude-hooked")
	if err := m.store.SetSetting(store.SnoozeSetting, "on"); err != nil {
		t.Fatal(err)
	}
	deliverAll := func() {
		t.Helper()
		for attempt := 0; attempt < 20; attempt++ {
			if queued, _ := m.store.QueuedCount(sess.ID); queued == 0 {
				return
			}
			if err := deliverInbox(t, m, sess, queuedHeads(t, m), "❯ ", status.Idle, true); err != nil {
				t.Fatalf("maybeDeliverInbox: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("a message was never delivered")
	}
	muted := func() bool {
		t.Helper()
		got, err := m.store.Get(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Muted
	}

	if err := m.store.SetSelfSnoozed(sess.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("self-snooze: %v", err)
	}
	queueFrom(t, m, sess.ID, store.SystemSenderID, "cache warm")
	queueFrom(t, m, sess.ID, "sender01", "from another agent")
	queueFrom(t, m, sess.ID, store.ExtensionSenderID("watcher"), "from an extension")
	deliverAll()
	if !muted() {
		t.Fatal("a message nobody typed lifted the session's own snooze")
	}

	queueFrom(t, m, sess.ID, store.HumanSenderID, "how is it going?")
	deliverAll()
	if muted() {
		t.Fatal("the operator's own line left the session's own snooze in place")
	}

	// A prompt typed on the board lifts it too, and leaves the operator's
	// own snooze alone.
	if err := m.store.SetSelfSnoozed(sess.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("self-snooze again: %v", err)
	}
	m.answerLanded(pendingLanding{
		sess: sess, via: extension.OperatorPrompt, text: "go on",
		armed: time.Now(), probe: &landingProbe{},
	})
	m.store.FlushWrites()
	if muted() {
		t.Fatal("a prompt typed on the board left the session's own snooze in place")
	}
	if err := m.store.SetSnoozed(sess.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	queueFrom(t, m, sess.ID, store.HumanSenderID, "carry on")
	deliverAll()
	if !muted() {
		t.Fatal("the operator's line lifted a snooze the operator set")
	}
}
