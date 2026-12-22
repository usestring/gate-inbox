package store

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
)

// A hibernated row keeps its mail to be woken by it, until it is archived:
// then nothing will wake it, and a revive would type stale instructions into
// it. Two such messages sat queued on 2026-12-02, four days after their
// recipients were filed away. The sender reads the drop in message_status
// and is not woken for it.
func TestAnArchivedHibernatedRowDropsItsQueueQuietly(t *testing.T) {
	st := newTestStore(t)
	for _, id := range []string{"worker", "boss"} {
		if err := st.CreateSession(sample(id, "g")); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpdateStatus("worker", status.Dead); err != nil {
		t.Fatal(err)
	}
	if err := st.AddHibernated([]string{"worker"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	id := queueFor(t, st, "worker", "boss", "wake up and carry on", now)

	if dropped, err := st.ResolveEndedRecipient("worker", now, false); err != nil || len(dropped) != 0 {
		t.Fatalf("hibernated, not archived: dropped %d, %v; want its mail kept", len(dropped), err)
	}
	if err := st.SetArchived("worker", true); err != nil {
		t.Fatal(err)
	}
	dropped, err := st.ResolveEndedRecipient("worker", now.Add(time.Second), false)
	if err != nil || len(dropped) != 1 || dropped[0].ID != id {
		t.Fatalf("archived: dropped %+v, %v; want message %d", dropped, err, id)
	}
	msg, err := st.Message(id, "boss")
	if err != nil || msg.DropReason != DropRecipientEnded {
		t.Fatalf("message_status reads %+v, %v; want dropped as %q", msg, err, DropRecipientEnded)
	}
	if notices := noticesFor(t, st, "boss"); len(notices) != 0 {
		t.Fatalf("the sender was woken with %d notices", len(notices))
	}
}
