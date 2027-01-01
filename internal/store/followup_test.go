package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func newFollowUpStore(t *testing.T) *Store {
	t.Helper()
	st := newTestStore(t)
	for _, id := range []string{"a", "b"} {
		if err := st.CreateSession(sample(id, "g1")); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	if err := st.SetSetting(FollowUpSetting, "on"); err != nil {
		t.Fatal(err)
	}
	return st
}

func timeFollowUp(session, note string, at time.Time) FollowUp {
	return FollowUp{SessionID: session, Note: note, Kind: FollowUpTime, NotBefore: at}
}

func TestSchedulingAFollowUpNeedsTheExperiment(t *testing.T) {
	st := newFollowUpStore(t)
	if err := st.SetSetting(FollowUpSetting, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := st.ScheduleFollowUp(timeFollowUp("a", "check CI", now.Add(time.Hour)), now); !errors.Is(err, ErrFollowUpsOff) {
		t.Fatalf("err = %v, want ErrFollowUpsOff", err)
	}
}

func TestSchedulingAgainReplacesThePendingFollowUp(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	first, err := st.ScheduleFollowUp(timeFollowUp("a", "first", now.Add(time.Hour)), now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.ScheduleFollowUp(FollowUp{SessionID: "a", Note: "second", Kind: FollowUpPRChecks,
		Target: "o/r#1", NotBefore: now, Deadline: now.Add(time.Hour)}, now)
	if err != nil {
		t.Fatal(err)
	}
	pending, ok, err := st.PendingFollowUp("a")
	if err != nil || !ok || pending.ID != second.ID || pending.Note != "second" {
		t.Fatalf("pending = %+v %v %v, want the second", pending, ok, err)
	}
	all, err := st.PendingFollowUps()
	if err != nil || len(all) != 1 {
		t.Fatalf("pending follow-ups = %d %v, want 1", len(all), err)
	}
	var state, outcome string
	if err := st.read().QueryRow(`SELECT state, outcome FROM follow_ups WHERE id = ?`, first.ID).Scan(&state, &outcome); err != nil {
		t.Fatal(err)
	}
	if state != FollowUpCancelled || !strings.Contains(outcome, "replaced") {
		t.Fatalf("first = %s %q, want cancelled as replaced", state, outcome)
	}
}

func TestAFollowUpFiresOnceAndQueuesItsNote(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	f, err := st.ScheduleFollowUp(timeFollowUp("a", "check CI", now.Add(time.Minute)), now)
	if err != nil {
		t.Fatal(err)
	}
	fired, err := st.FireFollowUp(f, "its time came", "wake body", now.Add(time.Minute))
	if err != nil || !fired {
		t.Fatalf("fire = %v %v, want fired", fired, err)
	}
	again, err := st.FireFollowUp(f, "its time came", "wake body", now.Add(2*time.Minute))
	if err != nil || again {
		t.Fatalf("second fire = %v %v, want a no-op", again, err)
	}
	if n, err := st.UndeliveredCount("a"); err != nil || n != 1 {
		t.Fatalf("undelivered = %d %v, want exactly one message", n, err)
	}
	last, ok, err := st.LastFollowUp("a")
	if err != nil || !ok || last.State != FollowUpFired || last.MessageID == 0 || last.Outcome != "its time came" {
		t.Fatalf("last = %+v %v %v", last, ok, err)
	}
	if _, ok, _ := st.PendingFollowUp("a"); ok {
		t.Fatal("a fired follow-up still reads as pending")
	}
}

func TestACancelledFollowUpNeverFires(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	f, err := st.ScheduleFollowUp(timeFollowUp("a", "check CI", now.Add(time.Minute)), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.CancelFollowUp("a", "the user cancelled it", now); err != nil || !ok {
		t.Fatalf("cancel = %v %v", ok, err)
	}
	if fired, err := st.FireFollowUp(f, "its time came", "body", now.Add(time.Minute)); err != nil || fired {
		t.Fatalf("fire after cancel = %v %v, want a no-op", fired, err)
	}
	if _, ok, err := st.CancelFollowUp("a", "again", now); err != nil || ok {
		t.Fatalf("second cancel = %v %v, want nothing to cancel", ok, err)
	}
}

func TestAFollowUpAfterAWakeCarriesThePreviousResultAndTheChainIsCapped(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	// An hour apart, inside the chain's day and clear of the inbox's
	// per-minute limit.
	for i := 0; i < MaxFollowUpChain; i++ {
		at := now.Add(time.Duration(i) * time.Hour)
		f, err := st.ScheduleFollowUp(timeFollowUp("a", "again", at.Add(time.Minute)), at)
		if err != nil {
			t.Fatalf("schedule %d: %v", i, err)
		}
		if f.Chain != i {
			t.Fatalf("follow-up %d has chain %d", i, f.Chain)
		}
		if i > 0 && f.Previous != "found nothing" {
			t.Fatalf("follow-up %d previous = %q", i, f.Previous)
		}
		if fired, err := st.FireFollowUp(f, "found nothing", "body", at.Add(time.Minute)); err != nil || !fired {
			t.Fatalf("fire %d = %v %v", i, fired, err)
		}
	}
	end := now.Add(MaxFollowUpChain * time.Hour)
	if _, err := st.ScheduleFollowUp(timeFollowUp("a", "again", end.Add(time.Minute)), end); err == nil {
		t.Fatalf("follow-up %d in a row was accepted", MaxFollowUpChain+1)
	}
	// A day later the chain starts over.
	later := end.Add(25 * time.Hour)
	f, err := st.ScheduleFollowUp(timeFollowUp("a", "fresh", later.Add(time.Minute)), later)
	if err != nil || f.Chain != 0 {
		t.Fatalf("after a day = chain %d %v, want a fresh chain", f.Chain, err)
	}
}

func TestRunNowMakesAFollowUpDueAndForced(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	if _, err := st.ScheduleFollowUp(timeFollowUp("a", "check", now.Add(time.Hour)), now); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RunFollowUpNow("a", "the user ran it early", now); err != nil || !ok {
		t.Fatalf("run now = %v %v", ok, err)
	}
	f, _, err := st.PendingFollowUp("a")
	if err != nil || !f.NextCheck.Equal(now.Truncate(time.Second)) && f.NextCheck.After(now) || f.Outcome != "the user ran it early" {
		t.Fatalf("after run now = %+v %v", f, err)
	}
	if ok, err := st.RunFollowUpNow("b", "x", now); err != nil || ok {
		t.Fatalf("run now with nothing pending = %v %v", ok, err)
	}
}

func TestAnArchivedSessionCannotScheduleAFollowUp(t *testing.T) {
	st := newFollowUpStore(t)
	if err := st.SetArchived("b", true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := st.ScheduleFollowUp(timeFollowUp("b", "x", now.Add(time.Hour)), now); err == nil {
		t.Fatal("an archived session scheduled a follow-up")
	}
}

func TestChecksCountFailuresInARow(t *testing.T) {
	st := newFollowUpStore(t)
	now := time.Now()
	f, err := st.ScheduleFollowUp(FollowUp{SessionID: "a", Note: "x", Kind: FollowUpRun, Target: "o/r/runs/1",
		NotBefore: now, Deadline: now.Add(time.Hour)}, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := st.RecordFollowUpCheck(f.ID, FollowUpCheck{Err: "gh is not logged in", Next: now.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	got, _, _ := st.PendingFollowUp("a")
	if got.Failures != 2 || got.LastError != "gh is not logged in" || got.Checks != 2 {
		t.Fatalf("after two failures = %+v", got)
	}
	if err := st.RecordFollowUpCheck(f.ID, FollowUpCheck{Seen: "in progress", Next: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = st.PendingFollowUp("a")
	if got.Failures != 0 || got.LastError != "" || got.LastSeen != "in progress" {
		t.Fatalf("after a good check = %+v", got)
	}
}
