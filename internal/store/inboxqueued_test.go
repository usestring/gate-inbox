package store

import (
	"testing"
	"time"
)

// QueuedMessages is everything still waiting for one session, oldest first
// and claimed ones included, up to the limit; nothing delivered and nothing
// for another session.
func TestQueuedMessagesIsTheWaitingQueueInOrder(t *testing.T) {
	st := newTestStore(t)
	now := time.Now()
	var ids []int64
	for i, body := range []string{"one", "two", "three", "four"} {
		id, _, err := st.Enqueue(message(body, now.Add(time.Duration(i)*time.Second)), DefaultInboxLimits)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	other := message("elsewhere", now)
	other.SessionID = "target02"
	if _, _, err := st.Enqueue(other, DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkDeliveredFirst(ids[0], now); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimMessage(ids[1], now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	got, err := st.QueuedMessages("target01", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[1] || got[1].ID != ids[2] || got[0].ClaimedAt.IsZero() ||
		got[1].Body != "three" || got[0].SessionID != "target01" {
		t.Fatalf("QueuedMessages = %+v; want two and three, two claimed", got)
	}
	if got, err := st.QueuedMessages("target01", 0); err != nil || got != nil {
		t.Fatalf("a zero limit read %+v, %v", got, err)
	}
}
