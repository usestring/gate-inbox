package sessioncmd

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

func TestAdaptiveHibernatePreservesWorkAndStopsOnlyOldestExcess(t *testing.T) {
	h := newSessionHarness(t)
	old := restingRow(t, h, "old00001")
	young := restingRow(t, h, "young001")
	fresh := restingRow(t, h, "fresh001")
	busy := restingRow(t, h, "busy0001")
	mail := restingRow(t, h, "mail0001")
	now := time.Now()
	for i, sess := range []store.Session{mail, busy, old, young} {
		state := status.Finished
		if sess.ID == busy.ID {
			state = status.Working
		}
		if err := h.store.ApplyDerivedStates(now.Add(-time.Duration(8-i)*time.Hour),
			[]store.DerivedState{{ID: sess.ID, Status: state}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := h.store.Enqueue(store.InboxMessage{SessionID: mail.ID, SenderID: h.caller.ID, Body: "pending work"}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	memory := sysstat.Snapshot{MemOK: true, MemTotal: 10 << 30, MemPercent: 50}
	if result, err := h.sessions.HibernateAdaptive("balanced", memory, HibernateHold{}, false); err != nil || len(result.Hibernated) != 0 {
		t.Fatalf("stopped resting rows over the count with memory well clear of pressure: %+v, %v", result, err)
	}
	memory.MemPercent = 75
	for _, dryRun := range []bool{true, false} {
		result, err := h.sessions.HibernateAdaptive("balanced", memory, HibernateHold{}, dryRun)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Errors) != 0 || len(result.Hibernated) != 1 || result.Hibernated[0].ID != old.ID {
			t.Fatalf("dryRun=%v: %+v; want only the oldest eligible row", dryRun, result)
		}
		if h.driver.Exists(old.ID) != dryRun {
			t.Fatalf("dryRun=%v: oldest live=%v", dryRun, h.driver.Exists(old.ID))
		}
		for _, sess := range []store.Session{young, fresh, busy, mail} {
			if !h.driver.Exists(sess.ID) {
				t.Fatalf("stopped protected or within-budget row %s", sess.ID)
			}
		}
	}
	if !slices.Contains(hibernated(t, h), old.ID) {
		t.Fatal("stopped session lost its wake marker")
	}
	result, err := h.sessions.HibernateAdaptive("balanced", memory, HibernateHold{}, false)
	if err != nil || len(result.Hibernated) != 0 {
		t.Fatalf("sweep continued below budget: %+v, %v", result, err)
	}
}

// One sweep stops at most HibernateSweepMax sessions, the ones resting
// longest, however far over budget the board is; the next sweep takes the
// next batch.
func TestAdaptiveHibernateStopsAtMostOneBatchPerSweep(t *testing.T) {
	h := newSessionHarness(t)
	rows := make([]store.Session, HibernateSweepMax+3)
	now := time.Now()
	for i := range rows {
		rows[i] = restingRow(t, h, fmt.Sprintf("rest%04d", i))
		if err := h.store.ApplyDerivedStates(now.Add(-time.Duration(len(rows)-i)*time.Hour),
			[]store.DerivedState{{ID: rows[i].ID, Status: status.Finished}}); err != nil {
			t.Fatal(err)
		}
	}
	// Past balanced's threshold on a host whose budget is one agent.
	memory := sysstat.Snapshot{MemOK: true, MemTotal: 2 << 30, MemPercent: 90}
	stopped := func() []string {
		t.Helper()
		result, err := h.sessions.HibernateAdaptive("balanced", memory, HibernateHold{}, false)
		if err != nil || len(result.Errors) != 0 {
			t.Fatalf("sweep: %+v, %v", result, err)
		}
		ids := make([]string, len(result.Hibernated))
		for i, sess := range result.Hibernated {
			ids[i] = sess.ID
		}
		return ids
	}
	ids := func(sessions []store.Session) []string {
		out := make([]string, len(sessions))
		for i, sess := range sessions {
			out[i] = sess.ID
		}
		return out
	}

	if got, want := stopped(), ids(rows[:HibernateSweepMax]); !slices.Equal(got, want) {
		t.Fatalf("first sweep stopped %v, want the %d resting longest %v", got, HibernateSweepMax, want)
	}
	for _, sess := range rows[HibernateSweepMax:] {
		if !h.driver.Exists(sess.ID) {
			t.Fatalf("first sweep stopped %s past its batch", sess.ID)
		}
	}
	if got, want := stopped(), ids(rows[HibernateSweepMax:]); !slices.Equal(got, want) {
		t.Fatalf("second sweep stopped %v, want the rest %v", got, want)
	}
}

// The session the operator is in, and one among their next triage handoffs,
// stays up however long it has rested, and the sweep stops the next one in
// its place. Reading a pane moves no status time, so the first would
// otherwise go under the operator; triage warmed the second for them and
// will not warm it again.
func TestAdaptiveHibernateHoldsTheFocusedSessionAndTheNextTriageHandoffs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hold   func(id string) HibernateHold
		reason string
	}{
		{"focused", func(id string) HibernateHold { return HibernateHold{Focused: id} }, focusHoldReason},
		{"triage handoff", func(id string) HibernateHold { return HibernateHold{Triage: []string{id}} }, triageHoldReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSessionHarness(t)
			rows := make([]store.Session, 4)
			now := time.Now()
			for i := range rows {
				rows[i] = restingRow(t, h, fmt.Sprintf("idle%04d", i))
				if err := h.store.ApplyDerivedStates(now.Add(-time.Duration(len(rows)-i)*time.Hour),
					[]store.DerivedState{{ID: rows[i].ID, Status: status.Idle}}); err != nil {
					t.Fatal(err)
				}
			}
			// Within ten points of balanced's threshold on a host whose budget is
			// three agents, so the excess is smaller than the resting rows.
			memory := sysstat.Snapshot{MemOK: true, MemTotal: 6 << 30, MemPercent: 75}
			stopped := func(result HibernateResult) []string {
				t.Helper()
				ids := make([]string, len(result.Hibernated))
				for i, sess := range result.Hibernated {
					ids[i] = sess.ID
				}
				return ids
			}
			plan, err := h.sessions.HibernateAdaptive("balanced", memory, HibernateHold{}, true)
			if err != nil || len(plan.Errors) != 0 {
				t.Fatalf("dry run: %+v, %v", plan, err)
			}
			held, excess := rows[0], len(plan.Hibernated)
			if excess == 0 || excess >= len(rows) || stopped(plan)[0] != held.ID {
				t.Fatalf("fixture must have the sweep stop %s and leave a resting row up; plan %v", held.ID, stopped(plan))
			}

			result, err := h.sessions.HibernateAdaptive("balanced", memory, tc.hold(held.ID), false)
			if err != nil || len(result.Errors) != 0 {
				t.Fatalf("sweep: %+v, %v", result, err)
			}
			if !h.driver.Exists(held.ID) || slices.Contains(hibernated(t, h), held.ID) {
				t.Fatal("the sweep stopped a held session")
			}
			if want := held.ID + ": " + tc.reason; !slices.Contains(result.Held, want) {
				t.Fatalf("held %v, want %q", result.Held, want)
			}
			want := make([]string, excess)
			for i := range want {
				want[i] = rows[1+i].ID
			}
			if got := stopped(result); !slices.Equal(got, want) {
				t.Fatalf("with %s held the sweep stopped %v, want the next %d resting longest %v", held.ID, got, excess, want)
			}
		})
	}
}

// A warm may start anywhere below the 90% ceiling, past every sensitivity's
// sweep threshold: the sweep holds what a warm fills. High's 70% used to
// refuse every warm on a Mac that sits near 72%.
func TestHibernateWarmAllowedBelowTheCeiling(t *testing.T) {
	at := func(percent float64) sysstat.Snapshot {
		return sysstat.Snapshot{MemOK: true, MemTotal: 24 << 30, MemPercent: percent}
	}
	for _, tc := range []struct {
		sensitivity string
		memory      sysstat.Snapshot
		want        bool
	}{
		{"high", at(65), true},
		{"high", at(72), true},
		{"high", at(89), true},
		{"high", at(90), false},
		{"balanced", at(85), true},
		{"balanced", at(90), false},
		{"low", at(89), true},
		{"low", at(90), false},
		{"off", at(99), true},
		{"high", sysstat.Snapshot{}, true},
		{"high", sysstat.Snapshot{MemOK: true, MemPercent: 99}, true},
	} {
		if got := HibernateWarmAllowed(tc.sensitivity, tc.memory); got != tc.want {
			t.Errorf("%s at %+v: allowed = %v, want %v", tc.sensitivity, tc.memory, got, tc.want)
		}
	}
}

func TestAdaptiveHibernateRequiresEnabledPolicyAndMemoryReading(t *testing.T) {
	h := newSessionHarness(t)
	rest := restingRow(t, h, "rest0001")
	if err := h.store.ApplyDerivedStates(time.Now().Add(-time.Hour), []store.DerivedState{{ID: rest.ID, Status: status.Finished}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sensitivity string
		memory      sysstat.Snapshot
	}{
		{"off", sysstat.Snapshot{MemOK: true, MemTotal: 1 << 30, MemPercent: 99}},
		{"balanced", sysstat.Snapshot{}},
		{"balanced", sysstat.Snapshot{MemOK: true, MemPercent: 99}},
	} {
		result, err := h.sessions.HibernateAdaptive(tc.sensitivity, tc.memory, HibernateHold{}, false)
		if err != nil || len(result.Hibernated) != 0 || !h.driver.Exists(rest.ID) {
			t.Fatalf("disabled or unreadable policy stopped work: %+v, %v", result, err)
		}
	}
}

func TestHibernateBudgetRespondsToMemoryAndSensitivity(t *testing.T) {
	memory := sysstat.Snapshot{MemOK: true, MemTotal: 16 << 30, MemPercent: 50}
	for _, sensitivity := range []string{"low", "balanced", "high"} {
		if got := hibernateBudget(sensitivity, memory, 200); got != 200 {
			t.Fatalf("%s budget at 50%% memory = %d, want no count limit", sensitivity, got)
		}
	}
	memory.MemPercent = 75
	low := hibernateBudget("low", memory, 20)
	balanced := hibernateBudget("", memory, 20)
	high := hibernateBudget("high", memory, 20)
	if !(low > balanced && balanced > high) {
		t.Fatalf("budgets low=%d balanced=%d high=%d", low, balanced, high)
	}
	memory.MemTotal *= 2
	if hibernateBudget("balanced", memory, 20) <= balanced {
		t.Fatal("more RAM did not increase the budget")
	}
	memory.MemPercent = 99
	if hibernateBudget("balanced", memory, 4) >= 4 {
		t.Fatal("memory pressure did not reclaim an idle slot below the normal budget")
	}
}
