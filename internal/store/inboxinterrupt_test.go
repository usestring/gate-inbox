package store

import (
	"testing"
	"time"
)

func interruptMessage(body string, at time.Time) InboxMessage {
	msg := message(body, at)
	msg.Interrupt, msg.ReplacesQueue = true, true
	return msg
}

// The 2026-12-01 shape: a parent queues work, then sends a stop with
// interrupt. The stop is what the child reads, and the work it replaced is
// reported to the sender as superseded, never as dropped.
func TestAnInterruptReplacesItsSendersQueuedMessages(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	work, _, err := st.Enqueue(subjectMessage("audit the priorities", "audit-priorities", now), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	other := message("a different sender's report", now.Add(time.Second))
	other.SenderID = "sender02"
	otherID, _, err := st.Enqueue(other, DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	stop, superseded, err := st.Enqueue(interruptMessage("stop and wrap up", now.Add(2*time.Second)), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if superseded != 1 {
		t.Fatalf("the interrupt replaced %d of its sender's messages, want 1", superseded)
	}
	replaced, err := st.Message(work, "sender01")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.SupersededBy != stop || !replaced.DroppedAt.IsZero() {
		t.Fatalf("replaced message = superseded_by %d, dropped %v; want superseded by %d and not dropped",
			replaced.SupersededBy, replaced.DroppedAt, stop)
	}
	queued, err := st.QueuedMessages("target01", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 2 || queued[0].ID != otherID || queued[1].ID != stop {
		t.Fatalf("queue = %+v, want the other sender's report kept and the interrupt", queued)
	}
}

// A relay sent in a child's name with interrupt (a dialog notice) leaves the
// child's queued report where it is.
func TestABoardRelayedInterruptKeepsTheSendersQueue(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	report, _, err := st.Enqueue(subjectMessage("the report", "final-report", now), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	notice := subjectMessage("waiting on a dialog", "child-dialog", now.Add(time.Second))
	notice.Interrupt = true
	if _, superseded, err := st.Enqueue(notice, DefaultInboxLimits); err != nil || superseded != 0 {
		t.Fatalf("relayed interrupt: superseded %d, err %v; want 0", superseded, err)
	}
	if kept, err := st.Message(report, "sender01"); err != nil || kept.SupersededBy != 0 || !kept.DeliveredAt.IsZero() {
		t.Fatalf("report = %+v, %v; want it still queued", kept, err)
	}
}

// An interrupt is the head ahead of older messages from anyone else, so its
// keys go out however long the queue in front of it is.
func TestAnInterruptIsTheHeadAheadOfOlderMessages(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	older := message("a report from another session", now)
	older.SenderID = "sender02"
	if _, _, err := st.Enqueue(older, DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	stop, _, err := st.Enqueue(interruptMessage("stop", now.Add(time.Second)), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if position, err := st.QueuePosition("target01", stop); err != nil || position != 1 {
		t.Fatalf("QueuePosition = %d, %v; want the interrupt next", position, err)
	}
	head, ok, err := st.HeadMessage("target01")
	if err != nil || !ok || head.ID != stop {
		t.Fatalf("HeadMessage = %d, %v, %v; want the interrupt %d", head.ID, ok, err, stop)
	}
	heads, err := st.HeadMessages()
	if err != nil {
		t.Fatal(err)
	}
	if heads["target01"].ID != stop || !heads["target01"].Interrupt {
		t.Fatalf("HeadMessages = %+v, want the interrupt %d", heads["target01"], stop)
	}
}

// A claimed message stays the head while its paste is out: typing an
// interrupt over it would join the two in one prompt.
func TestAClaimedMessageStaysTheHeadAheadOfAnInterrupt(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	older := message("a report from another session", now)
	older.SenderID = "sender02"
	first, _, err := st.Enqueue(older, DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Enqueue(interruptMessage("stop", now.Add(time.Second)), DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimMessage(first, now.Add(2*time.Second)); err != nil || !ok {
		t.Fatalf("ClaimMessage: %v %v", ok, err)
	}
	later, _, err := st.Enqueue(interruptMessage("stop now", now.Add(3*time.Second)), DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if position, err := st.QueuePosition("target01", later); err != nil || position != 2 {
		t.Fatalf("QueuePosition = %d, %v; want behind the claimed message only", position, err)
	}
	heads, err := st.HeadMessages()
	if err != nil {
		t.Fatal(err)
	}
	if heads["target01"].ID != first {
		t.Fatalf("head = %d, want the claimed %d", heads["target01"].ID, first)
	}
	head, _, err := st.HeadMessage("target01")
	if err != nil || head.ID != first {
		t.Fatalf("HeadMessage = %d, %v; want the claimed %d", head.ID, err, first)
	}
}
