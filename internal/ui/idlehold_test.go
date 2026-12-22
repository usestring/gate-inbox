package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/promptcache"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// idleCache makes every session's last turn age ago, as the transcript reader
// would report it.
func idleCache(m *Model, age time.Duration, known bool) {
	m.poller.cacheState = func(store.Session) promptcache.State {
		return promptcache.State{Known: known, TTL: promptcache.TTLLong, LastTurnAt: time.Now().Add(-age)}
	}
}

func childRestFrom(t *testing.T, m *Model, parent store.Session, childID, body string) int64 {
	t.Helper()
	return enqueueFrom(t, m.store, store.InboxMessage{SessionID: parent.ID, SenderID: childID,
		Body: body, Subject: store.ChildRestSubject(childID)})
}

func seedChildren(t *testing.T, m *Model, parent store.Session, statuses map[string]string) {
	t.Helper()
	for id, st := range statuses {
		seedSession(t, m.store, store.Session{ID: id, Name: "kid-" + id, ParentID: parent.ID, SpawnedBy: parent.ID, Status: st})
	}
}

func queuedIDs(t *testing.T, m *Model, sessionID string) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	for _, msg := range queued(t, m.store, sessionID) {
		out[msg.ID] = true
	}
	return out
}

// A child's turn-ended notice to a parent idle for an hour waits while
// another child still works, and goes in once the parent's cache is warm.
func TestIdleHoldKeepsAChildNoticeForAColdParent(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	seedChildren(t, m, sess, map[string]string{"kid00001": status.Finished, "kid00002": status.Working})
	id := childRestFrom(t, m, sess, "kid00001", "kid-kid00001 has finished its turn.")
	idleCache(m, 2*time.Hour, true)
	deliveredAll(t, m, sess)
	if !queuedIDs(t, m, sess.ID)[id] {
		t.Fatal("the notice went in to a parent whose cache was cold")
	}
	idleCache(m, time.Minute, true)
	m.poller.idleHolds = nil
	deliveredAll(t, m, sess)
	settledPane(t, m, sess.ID, "has finished its turn")
	if queuedIDs(t, m, sess.ID)[id] {
		t.Fatal("the notice stayed held once the cache was warm")
	}
}

// The last child to finish is what a waiting parent needs, so it is never
// held; nor is a dead child's notice, nor anything to a session whose cache
// age is unknown.
func TestIdleHoldNeverDelaysWhatAParentWaitsOn(t *testing.T) {
	for name, tc := range map[string]struct {
		kids  map[string]string
		body  string
		known bool
	}{
		"last child":    {map[string]string{"kid00001": status.Finished}, "kid-kid00001 has finished its turn.", true},
		"dead child":    {map[string]string{"kid00001": status.Dead, "kid00002": status.Working}, "kid-kid00001 has died.", true},
		"unknown cache": {map[string]string{"kid00001": status.Finished, "kid00002": status.Working}, "kid-kid00001 has finished its turn.", false},
	} {
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "ready-tool")
			seedChildren(t, m, sess, tc.kids)
			id := childRestFrom(t, m, sess, "kid00001", tc.body)
			idleCache(m, 2*time.Hour, tc.known)
			deliveredAll(t, m, sess)
			settledPane(t, m, sess.ID, "kid-kid00001")
			if queuedIDs(t, m, sess.ID)[id] {
				t.Fatal("the notice was held")
			}
		})
	}
}

// An urgent message queued behind a held notice goes in at once; the notice
// keeps waiting rather than delaying it.
func TestIdleHoldLetsAnUnheldMessagePass(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	seedChildren(t, m, sess, map[string]string{"kid00001": status.Finished, "kid00002": status.Working})
	held := childRestFrom(t, m, sess, "kid00001", "kid-kid00001 has finished its turn.")
	urgent := enqueueFrom(t, m.store, store.InboxMessage{SessionID: sess.ID, SenderID: "aaaa0001", Body: "URGENT-review this"})
	idleCache(m, 2*time.Hour, true)
	deliveredAll(t, m, sess)
	settledPane(t, m, sess.ID, "URGENT-review this")
	left := queuedIDs(t, m, sess.ID)
	if left[urgent] || !left[held] {
		t.Fatalf("queued after delivery = %v; want only the held notice %d", left, held)
	}
}

// An extension opts a message into the hold with its subject; any other
// extension message goes in as it always did.
func TestIdleHoldExtensionOptIn(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	idleCache(m, 2*time.Hour, true)
	sender := store.ExtensionSenderID("helper")
	optIn := store.InboxMessage{SessionID: sess.ID, SenderID: sender, Body: "x", Subject: extension.IdleHoldSubjectPrefix + "handoff"}
	plain := store.InboxMessage{SessionID: sess.ID, SenderID: sender, Body: "x", Subject: "continue"}
	if !m.poller.holdable(sess, optIn) {
		t.Error("an opted-in extension message is not holdable")
	}
	if m.poller.holdable(sess, plain) {
		t.Error("an extension message that did not opt in is holdable")
	}
	optIn.Interrupt = true
	if m.poller.holdable(sess, optIn) {
		t.Error("an interrupt is holdable")
	}
	agent := store.InboxMessage{SessionID: sess.ID, SenderID: "aaaa0001", Body: "x", Subject: extension.IdleHoldSubjectPrefix + "x"}
	if m.poller.holdable(sess, agent) {
		t.Error("an agent message is holdable")
	}
}
