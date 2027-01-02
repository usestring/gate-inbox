package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// errorFallbackOrders is every order the queue can be sorted in.
var errorFallbackOrders = []struct {
	name          string
	smart, oldest bool
}{{"strict", false, false}, {"smart", true, false}, {"oldest", false, true}}

// errorFallbackFleet has an urgent error beside low-tier live work of every
// kind, so only the fallback can put the error under it.
func errorFallbackFleet(now time.Time) []store.Session {
	at := now.Add(-time.Minute)
	low := func(id, st string, age time.Duration) store.Session {
		return store.Session{ID: id, Status: st, Priority: priority.Low, LastStatusAt: at.Add(-age), OperatorAt: at.Add(-age)}
	}
	urgent := func(id, st string, age time.Duration) store.Session {
		sess := low(id, st, age)
		sess.Priority = priority.Urgent
		return sess
	}
	muted := urgent("muted", status.Waiting, 0)
	muted.Muted = true
	return []store.Session{
		urgent("urgent-error", status.Errored, 9*time.Hour),
		low("low-error", status.Errored, 8*time.Hour),
		urgent("gone", status.Dead, 7*time.Hour),
		muted,
		low("busy", status.Working, 6*time.Hour),
		low("fanout", status.Delegating, 5*time.Hour),
		low("booting", status.Starting, 4*time.Hour),
		low("shell", status.Background, 3*time.Hour),
		low("asleep", status.Hibernating, 2*time.Hour),
		low("napping", status.Idle, time.Hour),
		low("ask", status.Waiting, 0),
	}
}

// An errored row falls back behind all live unmuted work, a low-tier working,
// delegating or starting row included, in every order. Errors still rank by
// tier among themselves, and dead and muted rows stay under them.
func TestErroredRowsFallBackBehindLiveWorkWhateverTheirTier(t *testing.T) {
	for _, order := range errorFallbackOrders {
		t.Run(order.name, func(t *testing.T) {
			m := buildModel(t)
			m.smartTriage = order.smart
			if order.oldest {
				m.triageOrder = triageOrderOldest
			}
			sessions := errorFallbackFleet(m.now())
			m.sortTriage(sessions)
			var ids []string
			for _, sess := range sessions {
				ids = append(ids, sess.ID)
			}
			if got, want := ids[len(ids)-4:], []string{"urgent-error", "low-error", "gone", "muted"}; !slices.Equal(got, want) {
				t.Fatalf("order %v, want it to end %v", ids, want)
			}
			// The live rows keep the order they had without the errors:
			// walkable first, the hibernating row then the background shell
			// at the end of them, working, delegating and starting under all.
			live := ids[:len(ids)-4]
			if !sameSet(live[len(live)-3:], []string{"busy", "fanout", "booting"}) {
				t.Fatalf("order %v, want working, delegating and starting last among live rows", ids)
			}
			if slices.Index(live, "asleep") > slices.Index(live, "shell") || slices.Index(live, "napping") > slices.Index(live, "asleep") {
				t.Fatalf("order %v, want idle, then hibernating, then the background shell", ids)
			}
		})
	}
}

// The fallback is compared as one field, so the order stays a strict weak
// order over every kind of row: were it a special case for errored-versus-
// working pairs, an error could sort after a working row and before a
// walkable one that itself sorts before that working row.
func TestTriageKeyOrderIsTransitive(t *testing.T) {
	for _, order := range errorFallbackOrders {
		t.Run(order.name, func(t *testing.T) {
			m := buildModel(t)
			m.smartTriage = order.smart
			if order.oldest {
				m.triageOrder = triageOrderOldest
			}
			now := m.now()
			fleet := errorFallbackFleet(now)
			// Untiered twins so priority and state pull against each other.
			for _, sess := range errorFallbackFleet(now) {
				sess.ID += "-untiered"
				sess.Priority = priority.Unset
				fleet = append(fleet, sess)
			}
			m.triageDeferred = []string{"napping", "urgent-error-untiered"}
			keys := make([]triageKey, len(fleet))
			for i, sess := range fleet {
				keys[i] = m.triageKeyOf(sess, now)
			}
			for i, a := range keys {
				if a.before(a) {
					t.Fatalf("%s sorts before itself", fleet[i].ID)
				}
				for j, b := range keys {
					for k, c := range keys {
						if a.before(b) && b.before(c) && !a.before(c) {
							t.Fatalf("%s < %s < %s but not %s < %s", fleet[i].ID, fleet[j].ID, fleet[k].ID, fleet[i].ID, fleet[k].ID)
						}
					}
				}
			}
		})
	}
}

// The fallback moves only the rank. The drain still walks past a working row
// however urgent and hands the errored one over once the live work it can
// enter is done, in every order.
func TestTheDrainStillHandsOverAnErrorAfterLiveWork(t *testing.T) {
	for _, order := range errorFallbackOrders {
		t.Run(order.name, func(t *testing.T) {
			busy := smartSess("busy", status.Working, time.Minute)
			busy.Priority = priority.Urgent
			broke := smartSess("broke", status.Errored, 2*time.Hour)
			broke.Priority = priority.Urgent
			m := smartFleet(t, broke, busy, smartSess("done", status.Finished, time.Hour), smartSess("napping", status.Idle, 3*time.Hour))
			m.smartTriage = order.smart
			if order.oldest {
				m.triageOrder = triageOrderOldest
			}
			m.rebuildRows()
			rail := sessionNames(m)
			if got := rail[2:]; !slices.Equal(got, []string{"busy", "broke"}) {
				t.Fatalf("rail = %v, want the working row, then the errored one, last", rail)
			}
			if got := drainOrder(m); !slices.Equal(got, []string{rail[0], rail[1], "broke"}) {
				t.Fatalf("drain = %v, want the rail %v less the working row", got, rail)
			}
			sess, _ := m.sessionByID("broke")
			if !m.needsPerson(sess) || !m.triageWalkable(sess) {
				t.Fatal("the errored session is off the queue")
			}
		})
	}
}

// A row skipped this pass waits behind the errors, so two skipped rows cannot
// hand over to each other for ever and leave an error unreached; a skipped
// error comes after them. A working row, skipped or not, stays above the
// errors, and dead rows stay under everything unmuted.
func TestASkippedRowWaitsBehindErrors(t *testing.T) {
	for _, order := range errorFallbackOrders {
		t.Run(order.name, func(t *testing.T) {
			m := buildModel(t)
			m.smartTriage = order.smart
			if order.oldest {
				m.triageOrder = triageOrderOldest
			}
			at := m.now().Add(-time.Minute)
			sessions := []store.Session{
				{ID: "gone", Status: status.Dead, LastStatusAt: at},
				{ID: "skipped-error", Status: status.Errored, LastStatusAt: at},
				{ID: "skipped-idle", Status: status.Idle, LastStatusAt: at},
				{ID: "skipped-ask", Status: status.Waiting, LastStatusAt: at},
				{ID: "broke", Status: status.Errored, LastStatusAt: at},
				{ID: "skipped-busy", Status: status.Working, LastStatusAt: at},
				{ID: "napping", Status: status.Idle, LastStatusAt: at},
			}
			m.triageDeferred = []string{"skipped-idle", "skipped-ask", "skipped-error", "skipped-busy"}
			m.sortTriage(sessions)
			var ids []string
			for _, sess := range sessions {
				ids = append(ids, sess.ID)
			}
			want := []string{"napping", "skipped-busy", "broke", "skipped-idle", "skipped-ask", "skipped-error", "gone"}
			if !slices.Equal(ids, want) {
				t.Fatalf("order %v, want %v", ids, want)
			}
		})
	}
}
