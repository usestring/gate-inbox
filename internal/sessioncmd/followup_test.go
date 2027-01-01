package sessioncmd

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestParseFollowUp(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.Local)
	spec, err := ParseFollowUp(FollowUpRequest{Note: "n", At: "14:30"}, now)
	if err != nil || !spec.At.Equal(time.Date(2030, 1, 2, 14, 30, 0, 0, time.Local)) || spec.Kind != "" {
		t.Fatalf("at 14:30 = %+v %v", spec, err)
	}
	spec, err = ParseFollowUp(FollowUpRequest{Note: "n", Kind: "session", Target: "abc123", Deadline: "18:00"}, now)
	if err != nil || spec.Kind != store.FollowUpSession || !spec.At.IsZero() || !spec.Deadline.Equal(time.Date(2030, 1, 2, 18, 0, 0, 0, time.Local)) {
		t.Fatalf("session with a deadline time = %+v %v", spec, err)
	}
	spec, err = ParseFollowUp(FollowUpRequest{Note: "n", Kind: "time", In: "1d"}, now)
	if err != nil || spec.Kind != "" || !spec.At.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("time in 1d = %+v %v", spec, err)
	}
	for _, bad := range []FollowUpRequest{
		{Note: "n", In: "5m", At: "14:00"},
		{Note: "n", Kind: "shell", Target: "true"},
		{Note: "n", Kind: "run", Target: "o/r/runs/1", Deadline: "soon"},
	} {
		if _, err := ParseFollowUp(bad, now); err == nil {
			t.Errorf("ParseFollowUp(%+v) was accepted", bad)
		}
	}
}

func TestFormatFollowUpSaysWhatItWaitsOn(t *testing.T) {
	got := FormatFollowUp(FollowUpInfo{ID: 3, SessionID: "abc", State: "pending", Waiting: "waiting on PR checks", Note: "merge it"})
	if !strings.Contains(got, "waiting on PR checks") || !strings.Contains(got, "merge it") {
		t.Fatalf("FormatFollowUp = %q", got)
	}
}

// The board hibernates a session that has a follow-up pending once it has
// rested, and leaves one still working, one with no follow-up, and one
// whose time follow-up is due within a few minutes.
func TestHibernateForFollowUpsStopsOnlyRestingWaiters(t *testing.T) {
	h := newSessionHarness(t)
	if err := h.store.SetSetting(store.FollowUpSetting, "on"); err != nil {
		t.Fatal(err)
	}
	waiter := restingRow(t, h, "wait0001")
	soon := restingRow(t, h, "soon0001")
	busy := restingRow(t, h, "busy0001")
	idle := restingRow(t, h, "idle0001")
	now := time.Now()
	for _, sess := range []store.Session{waiter, soon, busy, idle} {
		state := status.Finished
		if sess.ID == busy.ID {
			state = status.Working
		}
		if err := h.store.ApplyDerivedStates(now.Add(-time.Hour), []store.DerivedState{{ID: sess.ID, Status: state}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []store.FollowUp{
		{SessionID: waiter.ID, Note: "merge it", Kind: store.FollowUpPRChecks, Target: "octo/app#1", NotBefore: now, Deadline: now.Add(time.Hour)},
		{SessionID: soon.ID, Note: "look again", Kind: store.FollowUpTime, NotBefore: now.Add(time.Minute)},
		{SessionID: busy.ID, Note: "later", Kind: store.FollowUpTime, NotBefore: now.Add(time.Hour)},
	} {
		if _, err := h.store.ScheduleFollowUp(f, now); err != nil {
			t.Fatal(err)
		}
	}
	result, err := h.sessions.HibernateForFollowUps(HibernateHold{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hibernated) != 1 || result.Hibernated[0].ID != waiter.ID {
		t.Fatalf("hibernated %+v (held %v), want only the resting waiter", result.Hibernated, result.Held)
	}
	for _, sess := range []store.Session{soon, busy, idle} {
		if !h.driver.Exists(sess.ID) {
			t.Fatalf("stopped %s", sess.ID)
		}
	}
	if again, err := h.sessions.HibernateForFollowUps(HibernateHold{}); err != nil || len(again.Hibernated) != 0 {
		t.Fatalf("second sweep = %+v %v, want nothing more", again, err)
	}
}

func TestScheduleFollowUpSaysWhetherTheSessionWillSleep(t *testing.T) {
	h := newSessionHarness(t)
	if err := h.store.SetSetting(store.FollowUpSetting, "on"); err != nil {
		t.Fatal(err)
	}
	sess := restingRow(t, h, "5eed0001")
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{2 * time.Minute, "stays up"},
		{time.Hour, "hibernates it"},
	} {
		result, err := h.sessions.ScheduleFollowUp(sess.ID, followup.Spec{Note: "look", At: time.Now().Add(tc.in)})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Sleep, tc.want) {
			t.Errorf("in %s: Sleep = %q, want it to say %q", tc.in, result.Sleep, tc.want)
		}
	}
}

func TestScheduleFollowUpRefusesASessionNothingCanTypeInto(t *testing.T) {
	h := newSessionHarness(t)
	if err := h.store.SetSetting(store.FollowUpSetting, "on"); err != nil {
		t.Fatal(err)
	}
	sess := childRow(t, h, store.Session{ID: "b11d0001", Name: "blind", Tool: "blind"}, true)
	_, err := h.sessions.ScheduleFollowUp(sess.ID, followup.Spec{Note: "look", At: time.Now().Add(time.Hour)})
	if err == nil || !strings.Contains(err.Error(), "activity_cutoff") {
		t.Fatalf("err = %v, want a refusal naming activity_cutoff", err)
	}
	if pending, _ := h.store.PendingFollowUps(); len(pending) != 0 {
		t.Fatalf("stored %+v for a session it could never wake", pending)
	}
}
