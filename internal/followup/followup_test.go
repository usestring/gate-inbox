package followup

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestNormalizeTargetAcceptsShortFormsAndURLs(t *testing.T) {
	for _, c := range []struct{ kind, in, want string }{
		{store.FollowUpPRChecks, "octo/app#12", "octo/app#12"},
		{store.FollowUpPRClosed, "https://github.com/octo/app/pull/12", "octo/app#12"},
		{store.FollowUpPRChecks, "https://github.com/octo/app/pull/12/checks", "octo/app#12"},
		{store.FollowUpRun, "octo/app/runs/99", "octo/app/runs/99"},
		{store.FollowUpRun, "https://github.com/octo/app/actions/runs/99/job/5", "octo/app/runs/99"},
		{store.FollowUpSession, "abc123", "abc123"},
	} {
		got, err := NormalizeTarget(c.kind, c.in)
		if err != nil || got != c.want {
			t.Errorf("NormalizeTarget(%s, %q) = %q %v, want %q", c.kind, c.in, got, err, c.want)
		}
	}
	for _, c := range []struct{ kind, in string }{
		{store.FollowUpPRChecks, "octo/app"},
		{store.FollowUpRun, "octo/app#12"},
		{store.FollowUpSession, "a b; rm"},
		{store.FollowUpTime, "octo/app#1"},
		{"shell", "true"},
	} {
		if got, err := NormalizeTarget(c.kind, c.in); err == nil {
			t.Errorf("NormalizeTarget(%s, %q) = %q, want an error", c.kind, c.in, got)
		}
	}
}

func TestBuildChecksTimesAndDeadlines(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.Local)
	if _, err := Build("a", Spec{Note: "x"}, now); err == nil {
		t.Error("a time follow-up with no time was accepted")
	}
	if _, err := Build("a", Spec{Note: " ", At: now.Add(time.Hour)}, now); err == nil {
		t.Error("a follow-up with no note was accepted")
	}
	if _, err := Build("a", Spec{Note: "x", At: now.Add(8 * 24 * time.Hour)}, now); err == nil {
		t.Error("a follow-up eight days ahead was accepted")
	}
	if _, err := Build("a", Spec{Note: "x", At: now.Add(time.Hour), Deadline: now.Add(2 * time.Hour)}, now); err == nil {
		t.Error("a time follow-up took a deadline")
	}
	f, err := Build("a", Spec{Note: "x", Kind: store.FollowUpPRChecks, Target: "octo/app#1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !f.NotBefore.Equal(now) || !f.Deadline.Equal(now.Add(DefaultDeadline)) {
		t.Errorf("condition = first check %v deadline %v, want now and a day later", f.NotBefore, f.Deadline)
	}
	if _, err := Build("a", Spec{Note: "x", Kind: store.FollowUpRun, Target: "octo/app/runs/1", At: now.Add(time.Hour), Deadline: now.Add(30 * time.Minute)}, now); err == nil {
		t.Error("a deadline before the first check was accepted")
	}
}

func TestDecide(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.Local)
	cond := store.FollowUp{Kind: store.FollowUpRun, NotBefore: now.Add(-time.Hour), Deadline: now.Add(time.Hour)}
	past := cond
	past.Deadline = now.Add(-time.Minute)
	for _, c := range []struct {
		name string
		f    store.FollowUp
		r    result
		fire bool
		want string
	}{
		{"time on time", store.FollowUp{Kind: store.FollowUpTime, NotBefore: now.Add(-time.Minute)}, result{}, true, "its time came (09:59)"},
		{"time late", store.FollowUp{Kind: store.FollowUpTime, NotBefore: now.Add(-2 * time.Hour)}, result{}, true, "2h0m0s late"},
		{"met", cond, result{met: true, seen: "run 1 finished: success"}, true, "run 1 finished: success"},
		{"pending", cond, result{seen: "run 1 is in_progress"}, false, ""},
		{"failing before the deadline", cond, result{err: &CheckError{Reason: "gh is not logged in"}}, false, ""},
		{"failing at the deadline", past, result{err: &CheckError{Reason: "gh is not logged in"}}, true, "could not be checked: gh is not logged in"},
		{"permanent", cond, result{err: &CheckError{Reason: "the run was deleted", Permanent: true}}, true, "cannot be checked: the run was deleted"},
		{"deadline", past, result{seen: "run 1 is queued"}, true, "it still stood at: run 1 is queued"},
		{"forced", store.FollowUp{Kind: store.FollowUpRun, Deadline: now.Add(time.Hour), Outcome: "the user ran it early"}, result{seen: "run 1 is queued"}, true, "the user ran it early; the condition then stood at: run 1 is queued"},
	} {
		got, fire := decide(c.f, c.r, now)
		if fire != c.fire || !strings.Contains(got, c.want) {
			t.Errorf("%s: decide = %q %v, want %q %v", c.name, got, fire, c.want, c.fire)
		}
	}
}

func TestNextCheckBacksOffAndStopsAtTheDeadline(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.Local)
	f := store.FollowUp{ID: 15, Kind: store.FollowUpRun, Deadline: now.Add(time.Hour)}
	if got := nextCheck(f, result{}, now); got != now.Add(MinCheckEvery) {
		t.Errorf("first check = %v", got.Sub(now))
	}
	f.Checks = 40
	if got := nextCheck(f, result{}, now); got != now.Add(MaxCheckEvery) {
		t.Errorf("a long wait = %v, want %v", got.Sub(now), MaxCheckEvery)
	}
	failing := store.FollowUp{ID: 15, Kind: store.FollowUpRun, Deadline: now.Add(time.Hour), Failures: 10}
	if got := nextCheck(failing, result{err: &CheckError{Reason: "x"}}, now); got != now.Add(maxFailureBackoff) {
		t.Errorf("failing = %v, want %v", got.Sub(now), maxFailureBackoff)
	}
	soon := store.FollowUp{ID: 15, Kind: store.FollowUpRun, Deadline: now.Add(10 * time.Second)}
	if got := nextCheck(soon, result{}, now); !got.Equal(soon.Deadline) {
		t.Errorf("near the deadline = %v, want the deadline", got.Sub(now))
	}
}

type fakeSource struct {
	prs     map[string]forge.PR
	failed  map[string]CheckError
	run     RunState
	runErr  *CheckError
	prCalls int
}

func (s *fakeSource) PullRequests(targets []string) (map[string]forge.PR, map[string]CheckError) {
	s.prCalls++
	return s.prs, s.failed
}

func (s *fakeSource) Run(repo, id string) (RunState, *CheckError) { return s.run, s.runErr }

func passStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, id := range []string{"a", "b", "c", "d"} {
		if err := st.CreateSession(store.Session{ID: id, Name: id, Tool: "claude", Cwd: "/tmp", Status: "idle"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetSetting(store.FollowUpSetting, "on"); err != nil {
		t.Fatal(err)
	}
	return st
}

func schedule(t *testing.T, st *store.Store, session string, spec Spec, now time.Time) store.FollowUp {
	t.Helper()
	f, err := Build(session, spec, now)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.ScheduleFollowUp(f, now)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestAPassFiresWhatIsDueAndChecksTheRest(t *testing.T) {
	st := passStore(t)
	now := time.Now()
	schedule(t, st, "a", Spec{Note: "merge it", Kind: store.FollowUpPRChecks, Target: "octo/app#1"}, now)
	schedule(t, st, "b", Spec{Note: "read the logs", Kind: store.FollowUpRun, Target: "octo/app/runs/9"}, now)
	schedule(t, st, "c", Spec{Note: "later", At: now.Add(time.Hour)}, now)
	schedule(t, st, "d", Spec{Note: "gone PR", Kind: store.FollowUpPRClosed, Target: "octo/app#2"}, now)
	source := &fakeSource{
		prs:    map[string]forge.PR{"octo/app#1": {State: forge.PROpen, Checks: forge.ChecksPassing}},
		failed: map[string]CheckError{"octo/app#2": {Reason: "GitHub has no such pull request", Permanent: true}},
		run:    RunState{Status: "in_progress"},
	}
	ev := Evaluator{Store: st, Source: source, Now: func() time.Time { return now.Add(time.Second) }}
	got, err := ev.Pass()
	if err != nil {
		t.Fatal(err)
	}
	if source.prCalls != 1 {
		t.Errorf("pull requests looked up in %d calls, want one batch", source.prCalls)
	}
	fired := map[string]string{}
	for _, f := range got.Fired {
		fired[f.SessionID] = f.Outcome
	}
	if !strings.Contains(fired["a"], "passed") || !strings.Contains(fired["d"], "cannot be checked") || len(fired) != 2 {
		t.Fatalf("fired = %v, want a (checks passed) and d (no such PR)", fired)
	}
	b, ok, _ := st.PendingFollowUp("b")
	if !ok || b.Checks != 1 || !strings.Contains(b.LastSeen, "in_progress") || !b.NextCheck.After(now) {
		t.Fatalf("b = %+v, want still pending with one check recorded", b)
	}
	if _, ok, _ := st.PendingFollowUp("c"); !ok {
		t.Fatal("c fired before its time")
	}
	if n, _ := st.UndeliveredCount("a"); n != 1 {
		t.Fatalf("a has %d messages, want its wake note", n)
	}
	// A second pass straight after fires nothing again.
	again, err := ev.Pass()
	if err != nil || len(again.Fired) != 0 {
		t.Fatalf("second pass fired %d (%v)", len(again.Fired), err)
	}
}

func TestAConditionThatCannotBeCheckedFiresAtItsDeadlineWithTheReason(t *testing.T) {
	st := passStore(t)
	now := time.Now()
	schedule(t, st, "a", Spec{Note: "read the logs", Kind: store.FollowUpRun, Target: "octo/app/runs/9", Deadline: now.Add(time.Hour)}, now)
	source := &fakeSource{runErr: &CheckError{Reason: "gh: not logged in"}}
	clock := now.Add(time.Second)
	ev := Evaluator{Store: st, Source: source, Now: func() time.Time { return clock }}
	for i := 0; i < FailuresShown; i++ {
		if got, err := ev.Pass(); err != nil || len(got.Fired) != 0 {
			t.Fatalf("pass %d fired %d (%v) before the deadline", i, len(got.Fired), err)
		}
		f, _, _ := st.PendingFollowUp("a")
		clock = f.NextCheck
	}
	f, _, _ := st.PendingFollowUp("a")
	if Waiting(f, clock) != "follow-up check failing" {
		t.Fatalf("row reads %q after %d failures", Waiting(f, clock), f.Failures)
	}
	clock = now.Add(time.Hour + time.Second)
	got, err := ev.Pass()
	if err != nil || len(got.Fired) != 1 || !strings.Contains(got.Fired[0].Outcome, "gh: not logged in") {
		t.Fatalf("at the deadline = %+v %v, want it fired with the reason", got.Fired, err)
	}
	last, _, _ := st.LastFollowUp("a")
	body := WakeBody(last, last.Outcome)
	for _, want := range []string{"read the logs", "gh: not logged in", "schedule_follow_up"} {
		if !strings.Contains(body, want) {
			t.Errorf("wake note lacks %q:\n%s", want, body)
		}
	}
}

func TestAPassCancelsAnArchivedSessionsFollowUpAndKeepsADeadOnes(t *testing.T) {
	st := passStore(t)
	now := time.Now()
	schedule(t, st, "a", Spec{Note: "x", At: now.Add(time.Hour)}, now)
	schedule(t, st, "b", Spec{Note: "y", At: now.Add(time.Hour)}, now)
	if err := st.SetArchived("a", true); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateStatus("b", "dead"); err != nil {
		t.Fatal(err)
	}
	got, err := (&Evaluator{Store: st}).Pass()
	if err != nil || len(got.Cancelled) != 1 || got.Cancelled[0].SessionID != "a" {
		t.Fatalf("cancelled = %+v %v, want only a", got.Cancelled, err)
	}
	if _, ok, _ := st.PendingFollowUp("b"); !ok {
		t.Fatal("a dead session lost its follow-up")
	}
}

func TestWaitingLabels(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.Local)
	for _, c := range []struct {
		f    store.FollowUp
		want string
	}{
		{store.FollowUp{Kind: store.FollowUpTime, NotBefore: now.Add(4*time.Hour + 30*time.Minute)}, "follow-up 14:30"},
		{store.FollowUp{Kind: store.FollowUpPRChecks}, "waiting on PR checks"},
		{store.FollowUp{Kind: store.FollowUpRun}, "waiting on a CI run"},
		{store.FollowUp{Kind: store.FollowUpPRClosed}, "waiting on a PR merge"},
		{store.FollowUp{Kind: store.FollowUpSession}, "waiting on a session"},
	} {
		if got := Waiting(c.f, now); got != c.want {
			t.Errorf("Waiting(%s) = %q, want %q", c.f.Kind, got, c.want)
		}
	}
}
