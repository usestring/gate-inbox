package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func enqueueFrom(t *testing.T, st *store.Store, msg store.InboxMessage) int64 {
	t.Helper()
	if msg.SenderName == "" {
		msg.SenderName = "agent-" + msg.SenderID
	}
	msg.Fingerprint = msg.Body
	msg.SentAt = time.Now()
	id, _, err := st.Enqueue(msg, store.DefaultInboxLimits)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return id
}

// deliveredAll runs one delivery pass against an idle, drawn prompt.
func deliveredAll(t *testing.T, m *Model, sess store.Session) {
	t.Helper()
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), "❯ ", status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
}

func queued(t *testing.T, st *store.Store, sessionID string) []store.InboxMessage {
	t.Helper()
	msgs, err := st.QueuedMessages(sessionID, 100)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// One queued message goes in exactly as it did before coalescing existed:
// one envelope, no numbering line.
func TestCoalesceLeavesASingleMessageAsItWas(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	queueMessage(t, m, sess.ID, "ALONE-run the tests")
	deliveredAll(t, m, sess)
	pane := settledPane(t, m, sess.ID, "ALONE-run the tests")
	if strings.Contains(pane, batchLeadPrefix) {
		t.Fatalf("a lone message was numbered as part of a batch:\n%s", pane)
	}
	if n := strings.Count(pane, "[gate-inbox seal "+parentseal.Version+" m="); n != 1 {
		t.Fatalf("%d seal lines, want the one envelope's:\n%s", n, pane)
	}
	if left := queued(t, m.store, sess.ID); len(left) != 0 {
		t.Fatalf("%d messages still queued", len(left))
	}
}

// Several messages queued at a rest go in as one turn: every one of them,
// once, in the order they were sent, each under its own number.
func TestCoalesceDeliversEverythingQueuedInOneTurnInOrder(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	m.poller.mcpStyles[sess.Tool] = "claude"
	bodies := []string{"BATCH-A first", "BATCH-B second", "BATCH-C third"}
	ids := make([]int64, len(bodies))
	for i, body := range bodies {
		ids[i] = enqueueFrom(t, m.store, store.InboxMessage{SessionID: sess.ID, SenderID: []string{"aaaa0001", "bbbb0002", "aaaa0001"}[i],
			Body: body, Subject: "s" + body})
	}
	deliveredAll(t, m, sess)
	if left := queued(t, m.store, sess.ID); len(left) != 0 {
		t.Fatalf("%d of 3 messages still queued after one delivery", len(left))
	}
	settledPane(t, m, sess.ID, bodies[len(bodies)-1])
	// The whole turn, not the screen it ended on.
	pane, err := m.tmux.CaptureJoinedHistory(sess.ID, 2000)
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for i, body := range bodies {
		at := strings.Index(pane, body)
		if at <= last {
			t.Fatalf("message %d is out of order in the turn:\n%s", i+1, pane)
		}
		header := fmt.Sprintf(" m%d from ", ids[i])
		if !strings.Contains(pane[max(last, 0):at], header) {
			t.Fatalf("message %d has no matching receipt header before its body:\n%s", ids[i], pane)
		}
		if strings.Count(pane, body) != 1 {
			t.Fatalf("%q appears %d times:\n%s", body, strings.Count(pane, body), pane)
		}
		last = at
	}
	for _, lead := range []string{"[gate-inbox 1/3] m", "[gate-inbox 2/3] m", "[gate-inbox 3/3] m"} {
		if !strings.Contains(pane, lead) {
			t.Fatalf("no %q header:\n%s", lead, pane)
		}
	}
}

// Off, the queue drains one message per turn, as before.
func TestCoalesceOffDeliversOneMessagePerTurn(t *testing.T) {
	m := buildModel(t)
	m.poller.coalesce = false
	sess := spawnedSession(t, m, "ready-tool")
	queueMessage(t, m, sess.ID, "OFF-1")
	enqueueFrom(t, m.store, store.InboxMessage{SessionID: sess.ID, SenderID: "bbbb0002", Body: "OFF-2"})
	deliveredAll(t, m, sess)
	if left := queued(t, m.store, sess.ID); len(left) != 1 || left[0].Body != "OFF-2" {
		t.Fatalf("queue after one delivery with coalescing off = %+v, want OFF-2 alone", left)
	}
}

// An interrupt is typed in on its own, ahead of what another sender queued
// before it, and never carrying the ones after it.
func TestCoalesceNeverBatchesAnInterrupt(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	before := enqueueFrom(t, m.store, store.InboxMessage{SessionID: sess.ID, SenderID: "bbbb0002", Body: "INT-before"})
	queueInterrupt(t, m, sess.ID, "INT-stop")
	after := queueMessage(t, m, sess.ID, "INT-after")
	deliveredAll(t, m, sess)
	left := queued(t, m.store, sess.ID)
	if len(left) != 2 || left[0].ID != before || left[1].ID != after {
		t.Fatalf("after the first delivery the queue is %+v, want the interrupt gone and the rest kept", left)
	}
	pane := settledPane(t, m, sess.ID, "INT-stop")
	if strings.Contains(pane, "INT-before") || strings.Contains(pane, "INT-after") {
		t.Fatalf("the interrupt carried another message with it:\n%s", pane)
	}
}

// A relayed dialog, its clearing, and an approval carrying a relay
// attestation each keep their own turn: never merged into a batch, and
// never held back to make one (each goes in at the very next delivery
// after the messages ahead of it).
func TestCoalesceKeepsDialogsAndApprovalsOnTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		msg   func(sess store.Session) store.InboxMessage
		after func(t *testing.T, st *store.Store, id int64, sess store.Session)
	}{
		{name: "dialog relay", msg: func(sess store.Session) store.InboxMessage {
			return store.InboxMessage{SessionID: sess.ID, SenderID: "cccc0003", Subject: childDialogSubject, Body: "LONE-dialog"}
		}},
		{name: "dialog cleared", msg: func(sess store.Session) store.InboxMessage {
			return store.InboxMessage{SessionID: sess.ID, SenderID: "cccc0003", Subject: childDialogClearedSubject + "x", Body: "LONE-cleared"}
		}},
		{name: "attested approval", msg: func(sess store.Session) store.InboxMessage {
			return store.InboxMessage{SessionID: sess.ID, SenderID: "cccc0003", Body: "LONE-approved"}
		}, after: func(t *testing.T, st *store.Store, id int64, sess store.Session) {
			if err := st.RecordAttestation(store.Attestation{Nonce: "N1", MessageID: id, TargetSession: sess.ID,
				BySession: "cccc0003", Header: "Approval", Question: "Push?", Answer: "Yes", AnsweredAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "ready-tool")
			queueMessage(t, m, sess.ID, "AHEAD-1")
			msg := tc.msg(sess)
			id := enqueueFrom(t, m.store, msg)
			if tc.after != nil {
				tc.after(t, m.store, id, sess)
			}
			queueMessage(t, m, sess.ID, "BEHIND-1")
			deliveredAll(t, m, sess)
			if left := queued(t, m.store, sess.ID); len(left) != 2 || left[0].ID != id {
				t.Fatalf("queue %+v, want the %s next and alone", left, tc.name)
			}
			settledPane(t, m, sess.ID, "AHEAD-1")
			deliveredAll(t, m, sess)
			if left := queued(t, m.store, sess.ID); len(left) != 1 || left[0].Body != "BEHIND-1" {
				t.Fatalf("the %s was merged with what follows it: queue %+v", tc.name, left)
			}
			settledPane(t, m, sess.ID, msg.Body)
		})
	}
}

// Messages from the session that tracks the recipient are its task and are
// read alone; so are the operator's words and the board's own notices.
func TestCoalesceBatchableSenders(t *testing.T) {
	p, sess := newTestPollerWithSession(t)
	sess.ParentID, sess.SpawnedBy = "parent01", "parent01"
	for _, tc := range []struct {
		msg  store.InboxMessage
		want bool
	}{
		{store.InboxMessage{ID: 1, SenderID: "sibling1"}, true},
		{store.InboxMessage{ID: 2, SenderID: "sibling1", Subject: store.ChildRestSubject("sibling1")}, true},
		{store.InboxMessage{ID: 3, SenderID: "sibling1", Interrupt: true}, false},
		{store.InboxMessage{ID: 4, SenderID: "parent01"}, false},
		{store.InboxMessage{ID: 5, SenderID: store.HumanSenderID}, false},
		{store.InboxMessage{ID: 6, SenderID: store.SnippetSenderID}, false},
		{store.InboxMessage{ID: 7, SenderID: store.SystemSenderID}, false},
		{store.InboxMessage{ID: 8, SenderID: store.ExtensionSenderID("ext")}, false},
		{store.InboxMessage{ID: 9, SenderID: "sibling1", Subject: childDialogSubject}, false},
	} {
		if got := p.batchable(sess, tc.msg); got != tc.want {
			t.Errorf("batchable(%+v) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

// Each part of a coalesced turn carries its own seal, and the recipient's
// hook reads every part back and verifies it on its own.
func TestCoalescedTurnSealsEveryPart(t *testing.T) {
	p, sess := newTestPollerWithSession(t)
	msgs := []store.InboxMessage{
		{ID: 11, SessionID: sess.ID, SenderID: "aaaa0001", SenderName: "one", Body: "first", SentAt: time.Now()},
		{ID: 12, SessionID: sess.ID, SenderID: "bbbb0002", SenderName: "two", Body: "second", SentAt: time.Now()},
	}
	text := p.batchText(sess, msgs)
	parts, ok := parentseal.SplitAll(text)
	if !ok || len(parts) != 2 {
		t.Fatalf("SplitAll found %d parts (ok %v) in:\n%s", len(parts), ok, text)
	}
	key, err := parentseal.PublicKey(p.hooks.ConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	for i, part := range parts {
		if part.MessageID != msgs[i].ID ||
			!parentseal.Verify(key, part.MessageID, sess.ID, msgs[i].SenderID, part.Text, part.Token) {
			t.Fatalf("part %d does not verify as message %d:\n%s", i+1, msgs[i].ID, part.Text)
		}
		if !strings.Contains(part.Text, msgs[i].Body) {
			t.Fatalf("part %d lacks its body:\n%s", i+1, part.Text)
		}
	}
}

// A child's turn-ended notice is left out of a turn that also carries the
// child's own message; a death, or another child's notice, still goes in.
func TestDropRestsBesideReports(t *testing.T) {
	rest := func(id int64, child, body string) store.InboxMessage {
		return store.InboxMessage{ID: id, SenderID: child, Subject: store.ChildRestSubject(child), Body: child + " (session " + child + "), which you spawned, " + body}
	}
	report := store.InboxMessage{ID: 2, SenderID: "kid00001", Body: "done: PR opened"}
	finished := rest(1, "kid00001", restRelay[status.Finished])
	quiet := rest(3, "kid00001", restRelay[status.Background])
	quiet.Subject = store.QuietChildRestSubject("kid00001")
	dead := rest(4, "kid00001", restRelay[status.Dead])
	other := rest(5, "kid00002", restRelay[status.Finished])

	got := dropRestsBesideReports([]store.InboxMessage{finished, report, quiet, dead, other})
	var ids []int64
	for _, msg := range got {
		ids = append(ids, msg.ID)
	}
	if !slices.Equal(ids, []int64{2, 4, 5}) {
		t.Fatalf("kept %v, want the report, the death and the other child's notice", ids)
	}
	if got := dropRestsBesideReports([]store.InboxMessage{finished, other}); len(got) != 2 {
		t.Fatalf("notices with no report beside them were dropped: %v", got)
	}
}
