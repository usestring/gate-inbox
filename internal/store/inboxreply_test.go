package store

import (
	"errors"
	"testing"
	"time"
)

func TestInvalidReplyLeavesTheExistingMessageOnItsSubjectQueued(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	original := message("request", now)
	originalID, _, err := st.Enqueue(original, DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDelivered(originalID, now); err != nil {
		t.Fatal(err)
	}
	earlier := subjectMessage("draft", "result", now)
	earlier.SessionID, earlier.SenderID = original.SenderID, "other01"
	earlierID, _, err := st.Enqueue(earlier, DefaultInboxLimits)
	if err != nil {
		t.Fatal(err)
	}
	reply := subjectMessage("answer", earlier.Subject, now)
	reply.SessionID, reply.SenderID = earlier.SessionID, earlier.SenderID
	reply.InReplyToMessageID = originalID
	if _, _, err := st.Enqueue(reply, DefaultInboxLimits); !errors.Is(err, ErrInvalidReplyTo) {
		t.Fatalf("enqueue linked to another session's message: %v", err)
	}
	head, ok, err := st.HeadMessage(earlier.SessionID)
	if err != nil || !ok || head.ID != earlierID {
		t.Fatalf("queue after refused link: head %+v, found %t, error %v", head, ok, err)
	}
}
