// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func message(body string, at time.Time) InboxMessage {
	return InboxMessage{
		SessionID:   "target01",
		SenderID:    "sender01",
		SenderName:  "payments-fix",
		Body:        body,
		Fingerprint: body,
		SentAt:      at,
	}
}

func TestEnqueueDeliverAndAck(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()

	id, _, err := st.Enqueue(message("rebase on main", now), DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if id == 0 {
		t.Fatal("Enqueue returned no id")
	}
	queued, err := st.QueuedCount("target01")
	if err != nil || queued != 1 {
		t.Fatalf("queued = %d, err %v", queued, err)
	}

	head, ok, err := st.HeadMessage("target01")
	if err != nil || !ok {
		t.Fatalf("HeadMessage: %v, ok=%v", err, ok)
	}
	if head.ID != id || head.Body != "rebase on main" || head.SenderName != "payments-fix" {
		t.Fatalf("head = %+v", head)
	}
	if !head.ClaimedAt.IsZero() {
		t.Fatalf("a fresh message must not read as claimed: %+v", head)
	}

	claimed, err := st.ClaimMessage(id, now)
	if err != nil || !claimed {
		t.Fatalf("ClaimMessage: %v, claimed=%v", err, claimed)
	}
	// A second claim is what a racing manager would attempt; only one may win.
	again, err := st.ClaimMessage(id, now)
	if err != nil || again {
		t.Fatalf("second claim = %v, err %v", again, err)
	}
	if err := st.MarkDelivered(id, now); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if _, ok, err := st.HeadMessage("target01"); err != nil || ok {
		t.Fatalf("a delivered message is still queued: ok=%v err=%v", ok, err)
	}

	state, err := st.Message(id, "sender01")
	if err != nil {
		t.Fatalf("Message: %v", err)
	}
	if state.DeliveredAt.IsZero() || !state.ReadAt.IsZero() {
		t.Fatalf("state = %+v", state)
	}
	if err := st.MarkRead("target01", "sender01", now); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	state, err = st.Message(id, "sender01")
	if err != nil || state.ReadAt.IsZero() {
		t.Fatalf("ack did not land: %+v err %v", state, err)
	}
}

func TestEnqueueGuardsAgainstLoops(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	limits := InboxLimits{QueueCap: 3, RateCap: 2, RateWindow: time.Minute, DedupeWindow: time.Minute}

	if _, _, err := st.Enqueue(message("first", now), limits); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, _, err := st.Enqueue(message("first", now), limits); !errors.Is(err, ErrInboxDuplicate) {
		t.Fatalf("repeat of an identical message = %v, want ErrInboxDuplicate", err)
	}
	if _, _, err := st.Enqueue(message("second", now), limits); err != nil {
		t.Fatalf("second: %v", err)
	}
	if _, _, err := st.Enqueue(message("third", now), limits); !errors.Is(err, ErrInboxRateLimited) {
		t.Fatalf("third within the window = %v, want ErrInboxRateLimited", err)
	}
	// Past the rate window the sender is allowed again, up to the queue cap.
	later := now.Add(2 * time.Minute)
	if _, _, err := st.Enqueue(message("third", later), limits); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	if _, _, err := st.Enqueue(message("fourth", later), limits); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("past the queue cap = %v, want ErrInboxFull", err)
	}
}

func pairMessage(from, to, body string, at time.Time) InboxMessage {
	return InboxMessage{
		SessionID:   to,
		SenderID:    from,
		SenderName:  from,
		Body:        body,
		Fingerprint: body,
		SentAt:      at,
	}
}

func TestEnqueueGuardsAPingPongBetweenAPair(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	ping := func(from, to string, n int) InboxMessage {
		body := from + "->" + to + ":" + string(rune('a'+n))
		return pairMessage(from, to, body, now)
	}
	for i := range 4 {
		if _, _, err := st.Enqueue(ping("sessA", "sessB", i), DefaultInboxLimits); err != nil {
			t.Fatalf("A->B %d: %v", i, err)
		}
		if _, _, err := st.Enqueue(ping("sessB", "sessA", i), DefaultInboxLimits); err != nil {
			t.Fatalf("B->A %d: %v", i, err)
		}
	}
	if _, _, err := st.Enqueue(ping("sessA", "sessB", 4), DefaultInboxLimits); !errors.Is(err, ErrInboxPairLimited) {
		t.Fatalf("9th between the pair = %v, want ErrInboxPairLimited", err)
	}
	if _, _, err := st.Enqueue(ping("sessA", "sessC", 0), DefaultInboxLimits); err != nil {
		t.Fatalf("A->C should not count against A<->B: %v", err)
	}
	later := pairMessage("sessA", "sessB", "after-window", now.Add(11*time.Minute))
	if _, _, err := st.Enqueue(later, DefaultInboxLimits); err != nil {
		t.Fatalf("after the pair window: %v", err)
	}
	for i := range DefaultInboxLimits.PairCap + 1 {
		body := "steer " + string(rune('a'+i))
		steer := pairMessage(HumanSenderID, "sessD", body, now.Add(time.Duration(i)*61*time.Second))
		if _, _, err := st.Enqueue(steer, DefaultInboxLimits); err != nil {
			t.Fatalf("operator send %d: %v", i, err)
		}
	}
}

// A board extension waking the same session again and again is not two agents
// in a loop: only its rate cap per recipient bounds it.
func TestPairCapExemptsABoardExtension(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	from := ExtensionSenderID("charters")
	for i := range DefaultInboxLimits.PairCap + 1 {
		body := fmt.Sprintf("event %d", i)
		event := pairMessage(from, "manager01", body, now.Add(time.Duration(i)*61*time.Second))
		if _, _, err := st.Enqueue(event, DefaultInboxLimits); err != nil {
			t.Fatalf("extension send %d: %v", i, err)
		}
	}
}

// A parent and its child -- drawn under it, or spawned by it from deeper in
// the tree -- are exempt from the pair cap: a coordinator steering a child
// and the child's finished notices must never be refused. Two siblings are
// no such pair and still meet the cap.
func TestPairCapExemptsAParentAndItsChild(t *testing.T) {
	st := newTestStore(t)
	for _, sess := range []Session{
		{ID: "root01", Name: "coordinator", Tool: "t", Cwd: "/"},
		{ID: "child01", Name: "worker", Tool: "t", Cwd: "/", ParentID: "root01", SpawnedBy: "root01"},
		{ID: "grand01", Name: "helper", Tool: "t", Cwd: "/", ParentID: "root01", SpawnedBy: "child01"},
		{ID: "sib01", Name: "sibling", Tool: "t", Cwd: "/", ParentID: "root01", SpawnedBy: "root01"},
	} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatalf("create %s: %v", sess.ID, err)
		}
	}
	limits := DefaultInboxLimits
	limits.RateCap = 1000
	limits.QueueCap = 1000
	now := time.Now()
	exchange := func(a, b string, rounds int) error {
		for i := range rounds {
			for _, msg := range []InboxMessage{
				pairMessage(a, b, fmt.Sprintf("%s->%s %d", a, b, i), now),
				pairMessage(b, a, fmt.Sprintf("%s->%s %d", b, a, i), now),
			} {
				if _, _, err := st.Enqueue(msg, limits); err != nil {
					return err
				}
			}
		}
		return nil
	}
	past := limits.PairCap
	if err := exchange("root01", "child01", past); err != nil {
		t.Fatalf("parent<->child past the cap: %v", err)
	}
	if err := exchange("grand01", "child01", past); err != nil {
		t.Fatalf("spawner<->spawned past the cap: %v", err)
	}
	if err := exchange("child01", "sib01", limits.PairCap/2); err != nil {
		t.Fatalf("siblings up to the cap: %v", err)
	}
	if _, _, err := st.Enqueue(pairMessage("child01", "sib01", "one too many", now), limits); !errors.Is(err, ErrInboxPairLimited) {
		t.Fatalf("siblings at the cap = %v, want ErrInboxPairLimited", err)
	}
}

func TestInboxIsScopedPerRecipientAndSweptWhenDelivered(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	limits := DefaultInboxLimits

	first, _, err := st.Enqueue(message("for target", now), limits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	other := message("for the other one", now)
	other.SessionID = "target02"
	if _, _, err := st.Enqueue(other, limits); err != nil {
		t.Fatalf("Enqueue other: %v", err)
	}
	counts, err := st.QueuedCounts()
	if err != nil {
		t.Fatalf("QueuedCounts: %v", err)
	}
	if counts["target01"].Total != 1 || counts["target02"].Total != 1 {
		t.Fatalf("counts = %v", counts)
	}

	if err := st.MarkDelivered(first, now); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if err := st.PruneInbox(now.Add(time.Hour)); err != nil {
		t.Fatalf("PruneInbox: %v", err)
	}
	counts, err = st.QueuedCounts()
	if err != nil {
		t.Fatalf("QueuedCounts after prune: %v", err)
	}
	if _, swept := counts["target01"]; swept {
		t.Fatalf("delivered message survived the prune: %v", counts)
	}
	// An undelivered message is the queue itself and must never be swept.
	if counts["target02"].Total != 1 {
		t.Fatalf("prune took a queued message: %v", counts)
	}
}

// The retention window is the sender's window to read a receipt, and it
// runs from delivery: an undelivered message is never swept, so one can
// wait days behind an agent parked on a dialog and still be brand new to
// its sender when it finally lands.
func TestPruneMeasuresRetentionFromDeliveryRatherThanFromSending(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	id, _, err := st.Enqueue(message("rebase on main", now.Add(-30*time.Hour)), DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.MarkDelivered(id, now); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if err := st.PruneInbox(now.Add(-24 * time.Hour)); err != nil {
		t.Fatalf("PruneInbox: %v", err)
	}
	if _, err := st.Message(id, "sender01"); err != nil {
		t.Fatalf("a message delivered a moment ago was swept: %v", err)
	}
	// Its own window passing is what retires it.
	if err := st.PruneInbox(now.Add(time.Hour)); err != nil {
		t.Fatalf("PruneInbox: %v", err)
	}
	if _, err := st.Message(id, "sender01"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a message past its own window survived: %v", err)
	}
}

func TestDeletingASessionTakesItsMessagesBothWays(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	for _, sess := range []Session{
		{ID: "target01", Name: "target", Tool: "claude", Cwd: "/tmp", Status: "idle"},
		{ID: "sender01", Name: "sender", Tool: "claude", Cwd: "/tmp", Status: "idle"},
	} {
		if err := st.CreateSession(sess); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
	}
	if _, _, err := st.Enqueue(message("inbound", now), DefaultInboxLimits); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	// Either end must clear the message: ids come from a fresh UUID prefix,
	// so a survivor could re-attach to a later session.
	if err := st.Delete("target01"); err != nil {
		t.Fatalf("Delete the recipient: %v", err)
	}
	counts, err := st.QueuedCounts()
	if err != nil {
		t.Fatalf("QueuedCounts: %v", err)
	}
	if len(counts) != 0 {
		t.Fatalf("messages survived their recipient: %v", counts)
	}
	if _, _, err := st.Enqueue(message("inbound again", now), DefaultInboxLimits); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.Delete("sender01"); err != nil {
		t.Fatalf("Delete the sender: %v", err)
	}
	counts, err = st.QueuedCounts()
	if err != nil {
		t.Fatalf("QueuedCounts: %v", err)
	}
	if len(counts) != 0 {
		t.Fatalf("messages survived their sender: %v", counts)
	}
}

// MarkDropped retires a message the poller could not prove reached the
// pane: it leaves the queue for good, and a later ack from its recipient
// must not dress it up as read.
func TestMarkDroppedRetiresTheMessageForGood(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()

	id, _, err := st.Enqueue(message("rebase on main", now), DefaultInboxLimits)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := st.MarkDropped(id, now); err != nil {
		t.Fatalf("MarkDropped: %v", err)
	}
	if _, ok, err := st.HeadMessage("target01"); err != nil || ok {
		t.Fatalf("a dropped message is still queued: ok=%v err=%v", ok, err)
	}
	state, err := st.Message(id, "sender01")
	if err != nil {
		t.Fatalf("Message: %v", err)
	}
	if state.DroppedAt.IsZero() || state.DeliveredAt.IsZero() {
		t.Fatalf("dropping did not retire the row: %+v", state)
	}
	if err := st.MarkRead("target01", "sender01", now); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	state, err = st.Message(id, "sender01")
	if err != nil || !state.ReadAt.IsZero() {
		t.Fatalf("an ack reached a dropped message: %+v err %v", state, err)
	}
}

// Withdrawing takes back only what the one sender still has queued, on the
// subject asked for, and leaves a claimed message to its paste.
func TestWithdrawDropsOnlyTheSendersQueuedMessages(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	send := func(sender, subject, body string) int64 {
		t.Helper()
		msg := message(body, now)
		msg.SenderID, msg.Subject = sender, subject
		id, _, err := st.Enqueue(msg, DefaultInboxLimits)
		if err != nil {
			t.Fatalf("Enqueue %q: %v", body, err)
		}
		return id
	}
	send("extension/ext1", "continue", "carry on")
	send("extension/ext1", "note", "remember the tests")
	claimed := send("extension/ext1", "continue-later", "and then this")
	other := send("sender01", "continue", "from a session")
	if ok, err := st.ClaimMessage(claimed, now); err != nil || !ok {
		t.Fatalf("ClaimMessage: %v, %v", ok, err)
	}

	dropped, err := st.Withdraw("target01", "extension/ext1", "continue", now)
	if err != nil || dropped != 1 {
		t.Fatalf("Withdraw on a subject = %d, %v; want the one message on it", dropped, err)
	}
	dropped, err = st.Withdraw("target01", "extension/ext1", "", now)
	if err != nil || dropped != 1 {
		t.Fatalf("Withdraw of everything = %d, %v; want the note, not the claimed one", dropped, err)
	}
	queued, err := st.QueuedCount("target01")
	if err != nil || queued != 2 {
		t.Fatalf("queued = %d, %v; want the claimed message and the session's", queued, err)
	}
	kept, err := st.Message(other, "sender01")
	if err != nil || !kept.DroppedAt.IsZero() || !kept.DeliveredAt.IsZero() {
		t.Fatalf("another sender's message = %+v, %v; want it still queued", kept, err)
	}
}

func TestConfirmLaunchesDefaultsOn(t *testing.T) {
	st := newTestStore(t)
	if !st.ConfirmLaunches() {
		t.Fatal("unset confirm_launches should confirm")
	}
	if err := st.SetSetting(ConfirmLaunchesKey, "off"); err != nil {
		t.Fatal(err)
	}
	if st.ConfirmLaunches() {
		t.Fatal(`confirm_launches = "off" should not confirm`)
	}
}
