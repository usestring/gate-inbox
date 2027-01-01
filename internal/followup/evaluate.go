package followup

import (
	"errors"
	"fmt"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/store"
)

// Source reads the outside state conditions wait on. GitHubSource is the
// board's; tests describe responses without a network.
type Source interface {
	// PullRequests looks up each normalized owner/repo#123 target at once.
	// A target missing from both maps was not answered this time.
	PullRequests(targets []string) (found map[string]forge.PR, failed map[string]CheckError)
	// Run looks up one Actions run.
	Run(repo, id string) (RunState, *CheckError)
}

// RunState is an Actions run as a condition needs it.
type RunState struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Name       string `json:"name"`
	URL        string `json:"url"`
}

// CheckError is why a condition could not be checked. Permanent is for
// what no later check can change, such as a run or pull request that does
// not exist: that fires at once rather than at the deadline.
type CheckError struct {
	Reason    string
	Permanent bool
}

func (e CheckError) Error() string { return e.Reason }

// Evaluator checks pending follow-ups and fires the ones that are due.
type Evaluator struct {
	Store  *store.Store
	Source Source
	Now    func() time.Time
}

// PassResult says what one pass did.
type PassResult struct {
	Fired     []store.FollowUp
	Cancelled []store.FollowUp
	Checked   int
}

// result is one follow-up's look this pass.
type result struct {
	met  bool
	seen string
	err  *CheckError
}

// Pass looks at every pending follow-up once. A follow-up whose session was
// archived or is gone is cancelled, since no one is left to wake. One whose
// session merely died (a crash, a hibernation) stays: its message waits in
// the inbox and a hibernated session wakes for it. A board that was closed,
// or a Mac that slept, when a follow-up came due fires it on the first pass
// back, saying it is late.
func (e *Evaluator) Pass() (PassResult, error) {
	var out PassResult
	pending, err := e.Store.PendingFollowUps()
	if err != nil || len(pending) == 0 {
		return out, err
	}
	now := e.now()
	var due []store.FollowUp
	var errs []error
	for _, f := range pending {
		sess, err := e.Store.GetAny(f.SessionID)
		gone := errors.Is(err, store.ErrSessionGone)
		if err != nil && !gone {
			errs = append(errs, err)
			continue
		}
		if gone || sess.Archived {
			reason := "its session was archived"
			if gone {
				reason = "its session no longer exists"
			}
			if c, ok, err := e.Store.CancelFollowUp(f.SessionID, reason, now); err != nil {
				errs = append(errs, err)
			} else if ok {
				out.Cancelled = append(out.Cancelled, c)
			}
			continue
		}
		if now.Before(f.NextCheck) || now.Before(f.NotBefore) {
			continue
		}
		due = append(due, f)
	}
	var prTargets []string
	seenTarget := map[string]bool{}
	for _, f := range due {
		if (f.Kind == store.FollowUpPRChecks || f.Kind == store.FollowUpPRClosed) && !seenTarget[f.Target] {
			seenTarget[f.Target] = true
			prTargets = append(prTargets, f.Target)
		}
	}
	var prs map[string]forge.PR
	var prFailed map[string]CheckError
	if len(prTargets) > 0 && e.Source != nil {
		prs, prFailed = e.Source.PullRequests(prTargets)
	}
	for _, f := range due {
		if len(out.Fired) >= MaxFiresPerPass {
			break
		}
		r := e.look(f, prs, prFailed)
		out.Checked++
		outcome, fire := decide(f, r, now)
		if !fire {
			check := store.FollowUpCheck{Seen: r.seen, Next: nextCheck(f, r, now)}
			if r.err != nil {
				check.Err = r.err.Reason
			}
			errs = append(errs, e.Store.RecordFollowUpCheck(f.ID, check))
			continue
		}
		if r.seen != "" {
			f.LastSeen = r.seen
		}
		fired, err := e.Store.FireFollowUp(f, outcome, WakeBody(f, outcome), now)
		if err != nil {
			errs = append(errs, fmt.Errorf("fire follow-up %d for session %s: %w", f.ID, f.SessionID, err))
			continue
		}
		if fired {
			f.State, f.Outcome, f.EndedAt = store.FollowUpFired, outcome, now
			out.Fired = append(out.Fired, f)
		}
	}
	return out, errors.Join(errs...)
}

func (e *Evaluator) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

// lateAfter is how far past its time a follow-up has to fire before the
// message says it is late.
const lateAfter = 10 * time.Minute

// decide is whether f fires on look r, and the outcome its message gives.
func decide(f store.FollowUp, r result, now time.Time) (string, bool) {
	if f.Outcome != "" {
		// Run now: the operator asked for it whatever the condition says.
		if r.seen != "" {
			return f.Outcome + "; the condition then stood at: " + r.seen, true
		}
		return f.Outcome, true
	}
	if !f.Condition() {
		outcome := "its time came (" + f.NotBefore.Format("15:04") + ")"
		if now.Sub(f.NotBefore) > lateAfter {
			outcome += fmt.Sprintf(", %s late because the board was not running or the machine was asleep when it was due", now.Sub(f.NotBefore).Round(time.Minute))
		}
		return outcome, true
	}
	switch {
	case r.met:
		return r.seen, true
	case r.err != nil && r.err.Permanent:
		return "its condition cannot be checked: " + r.err.Reason, true
	case now.Before(f.Deadline):
		return "", false
	case r.err != nil:
		return "its deadline passed and the condition could not be checked: " + r.err.Reason, true
	}
	return "its deadline passed before the condition was met; it still stood at: " + r.seen, true
}

// nextCheck is when to look at f again after look r left it pending. A
// healthy condition is checked every minute at first and backs off to
// MaxCheckEvery the longer it waits; a look that failed waits twice as long
// each time, up to maxFailureBackoff. Never past the deadline, and offset a
// few seconds by id so follow-ups scheduled together do not all ask at once.
func nextCheck(f store.FollowUp, r result, now time.Time) time.Time {
	every := MinCheckEvery
	switch {
	case r.err != nil:
		every = MinCheckEvery << min(f.Failures+1, 4)
		every = min(every, maxFailureBackoff)
	case f.Checks >= 30:
		every = MaxCheckEvery
	case f.Checks >= 10:
		every = 2 * time.Minute
	}
	next := now.Add(every + time.Duration(f.ID%15)*time.Second)
	if f.Condition() && next.After(f.Deadline) && now.Before(f.Deadline) {
		next = f.Deadline
	}
	return next
}

// noChecksAfter is how many looks a pull request may report no checks at
// all before pr_checks takes it that none are coming.
const noChecksAfter = 10

// look checks f's condition.
func (e *Evaluator) look(f store.FollowUp, prs map[string]forge.PR, prFailed map[string]CheckError) result {
	switch f.Kind {
	case store.FollowUpPRChecks, store.FollowUpPRClosed:
		if e.Source == nil {
			return result{err: &CheckError{Reason: "GitHub is not available to the board"}}
		}
		pr, ok := prs[f.Target]
		if !ok {
			if failure, failed := prFailed[f.Target]; failed {
				return result{err: &failure}
			}
			return result{err: &CheckError{Reason: "GitHub did not answer for this pull request"}}
		}
		return lookPR(f, pr)
	case store.FollowUpRun:
		if e.Source == nil {
			return result{err: &CheckError{Reason: "GitHub is not available to the board"}}
		}
		repo, id := splitRun(f.Target)
		run, err := e.Source.Run(repo, id)
		if err != nil {
			return result{err: err}
		}
		if run.Status == "completed" {
			return result{met: true, seen: fmt.Sprintf("run %s finished: %s", runLabel(run, id), run.Conclusion)}
		}
		return result{seen: fmt.Sprintf("run %s is %s", runLabel(run, id), run.Status)}
	case store.FollowUpSession:
		sess, err := e.Store.GetAny(f.Target)
		if errors.Is(err, store.ErrSessionGone) {
			return result{met: true, seen: "session " + f.Target + " no longer exists"}
		}
		if err != nil {
			return result{err: &CheckError{Reason: err.Error()}}
		}
		if stopped(sess) {
			state := sess.Status
			if sess.Archived {
				state = "archived"
			}
			return result{met: true, seen: fmt.Sprintf("session %s ended its turn (%s)", f.Target, state)}
		}
		return result{seen: fmt.Sprintf("session %s is %s", f.Target, sess.Status)}
	}
	return result{}
}

func runLabel(run RunState, id string) string {
	if run.Name != "" {
		return fmt.Sprintf("%q (%s)", run.Name, id)
	}
	return id
}

func lookPR(f store.FollowUp, pr forge.PR) result {
	switch pr.State {
	case forge.PRMerged:
		return result{met: true, seen: "pull request " + f.Target + " was merged"}
	case forge.PRClosed:
		return result{met: true, seen: "pull request " + f.Target + " was closed without merging"}
	}
	if f.Kind == store.FollowUpPRClosed {
		return result{seen: fmt.Sprintf("pull request %s is %s, checks %s", f.Target, pr.State, pr.Checks)}
	}
	switch pr.Checks {
	case forge.ChecksPassing:
		return result{met: true, seen: "the checks on " + f.Target + " passed"}
	case forge.ChecksFailing:
		return result{met: true, seen: fmt.Sprintf("the checks on %s finished with %d failing", f.Target, pr.FailingChecks)}
	case forge.ChecksNone:
		if f.Checks+1 >= noChecksAfter {
			return result{met: true, seen: "pull request " + f.Target + " still reports no checks at all"}
		}
		return result{seen: "pull request " + f.Target + " reports no checks yet"}
	}
	return result{seen: "the checks on " + f.Target + " are still running"}
}
