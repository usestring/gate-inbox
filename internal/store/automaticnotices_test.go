package store

import (
	"testing"
	"time"
)

func TestDiscardAutomaticNoticesRetiresQueuedAndDeferredNotices(t *testing.T) {
	st := newTestStore(t)
	for _, id := range []string{"parent", "child", "peer"} {
		if err := st.CreateSession(sample(id, "g")); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	now := time.Now()
	notices := []struct {
		subject string
		body    string
	}{
		{ChildDialogSubject, "child (session child) is waiting on a native Codex approval."},
		{ChildDialogClearedSubject + ":ref", "child (session child): native approval ref is resolved."},
		{QuietChildRestSubject("child"), "child (session child), which you spawned, ended its turn."},
		{TaskCompletionSubject("a1a1a1a1"), "Task a1a1a1a1 you created is done: update the dashboard."},
		{deliveryFailureSubject, recipientEndedMessage("child", "child", []int64{1})},
		{"", recipientEndedMessage("child", "child", []int64{2})},
	}
	limits := DefaultInboxLimits
	limits.RateCap = 10
	for _, notice := range notices {
		if _, _, err := st.Enqueue(InboxMessage{
			SessionID: "parent", SenderID: "child", SenderName: "child",
			Subject: notice.subject, Body: notice.body, Fingerprint: notice.body, SentAt: now,
		}, limits); err != nil {
			t.Fatalf("queue notice %q: %v", notice.subject, err)
		}
	}
	explicit, _, err := st.Enqueue(InboxMessage{
		SessionID: "parent", SenderID: "peer", SenderName: "peer", Subject: ChildDialogSubject,
		Body: "The dashboard is ready to review.", Fingerprint: "dashboard", SentAt: now,
	}, limits)
	if err != nil {
		t.Fatalf("queue explicit message: %v", err)
	}
	if err := st.ApplyDerivedStates(now, []DerivedState{{
		ID: "child", ChildRest: &ChildRest{ParentID: "parent", ChildName: "child", Body: "deferred rest"},
	}}); err != nil {
		t.Fatalf("ApplyDerivedStates: %v", err)
	}

	if err := st.DiscardAutomaticNotices(now, AutomaticNotices{ChildDialogs: true}); err != nil {
		t.Fatalf("discard dialogs: %v", err)
	}
	if got := noticesFor(t, st, "parent"); len(got) != len(notices)-1 {
		t.Fatalf("disabling only dialogs left %d queued: %+v", len(got), got)
	}
	if err := st.DiscardAutomaticNotices(now, AutomaticNotices{
		ChildRests: true, TaskCompletions: true, DeliveryFailures: true,
	}); err != nil {
		t.Fatalf("discard remaining notices: %v", err)
	}
	if err := st.RelayChildRests(now, true); err != nil {
		t.Fatalf("RelayChildRests: %v", err)
	}
	if got := noticesFor(t, st, "parent"); len(got) != 1 || got[0].ID != explicit {
		t.Errorf("queue = %+v, want only explicit message %d", got, explicit)
	}
}
