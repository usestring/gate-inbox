// Package followup fires the follow-ups sessions schedule for themselves.
//
// A session whose remaining work is a wait on something outside it (a
// deploy, CI, a review, a set time) schedules a follow-up and ends its turn;
// the board hibernates it and, on its ordinary passes, checks the follow-up
// with no model: the clock, a GitHub Actions run, a pull request's checks or
// its merge or close, another session's turn. When the time comes, the
// condition is met, the condition cannot be checked for good, or the deadline
// passes, it queues the session's note and what happened in its inbox, and
// the board's existing wake for hibernated sessions with mail brings it back
// on its conversation, through the relaunch pacing.
//
// Conditions are typed. An arbitrary shell command as a condition would run
// whatever an agent wrote, on the operator's machine, from the board, long
// after the turn that wrote it was reviewed; that is not offered.
package followup

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// DefaultDeadline is how long after its first check a condition is watched
// when the session names no deadline.
const DefaultDeadline = 24 * time.Hour

// MaxAhead is the furthest ahead a follow-up's time or deadline may be.
const MaxAhead = 7 * 24 * time.Hour

// MinCheckEvery is the shortest interval between two checks of one
// condition, and MaxCheckEvery the longest a healthy check backs off to.
const (
	MinCheckEvery = time.Minute
	MaxCheckEvery = 5 * time.Minute
	// maxFailureBackoff caps the wait after checks that could not be made.
	maxFailureBackoff = 15 * time.Minute
)

// FailuresShown is how many checks in a row must fail before the row says
// so.
const FailuresShown = 3

// MaxFiresPerPass staggers wakes: a pass fires at most this many follow-ups
// and leaves the rest due for the next pass, so many sessions whose time
// came together (a board opened after a night closed) do not all start at
// once. The relaunch pacing spaces the wakes further.
const MaxFiresPerPass = 3

// Spec is a follow-up as a caller asks for it, before it is checked.
type Spec struct {
	Note string
	// At is the earliest time: the follow-up's time, or when its condition
	// is first checked. Zero is now.
	At time.Time
	// Kind and Target name the condition; Kind empty is a time follow-up.
	Kind   string
	Target string
	// Deadline is when an unmet condition fires anyway. Zero is
	// DefaultDeadline after At.
	Deadline time.Time
}

// Build checks spec and turns it into the row to store for sessionID.
func Build(sessionID string, spec Spec, now time.Time) (store.FollowUp, error) {
	f := store.FollowUp{SessionID: sessionID, Note: strings.TrimSpace(spec.Note), Kind: spec.Kind, NotBefore: spec.At}
	if f.Kind == "" {
		f.Kind = store.FollowUpTime
	}
	if f.NotBefore.IsZero() || f.NotBefore.Before(now) {
		if f.Kind == store.FollowUpTime {
			return store.FollowUp{}, errors.New("a time follow-up needs a time in the future: pass at or in")
		}
		f.NotBefore = now
	}
	if f.NotBefore.Sub(now) > MaxAhead {
		return store.FollowUp{}, fmt.Errorf("a follow-up can be at most %s ahead", humanDuration(MaxAhead))
	}
	if f.Note == "" {
		return store.FollowUp{}, errors.New("a follow-up needs a note saying what to check when it fires")
	}
	target, err := NormalizeTarget(f.Kind, spec.Target)
	if err != nil {
		return store.FollowUp{}, err
	}
	f.Target = target
	if f.Kind == store.FollowUpTime {
		if !spec.Deadline.IsZero() {
			return store.FollowUp{}, errors.New("a time follow-up takes no deadline; the time is when it fires")
		}
		return f, nil
	}
	f.Deadline = spec.Deadline
	if f.Deadline.IsZero() {
		f.Deadline = f.NotBefore.Add(DefaultDeadline)
	}
	if !f.Deadline.After(f.NotBefore) {
		return store.FollowUp{}, errors.New("a follow-up's deadline has to come after its first check")
	}
	if f.Deadline.Sub(now) > MaxAhead {
		return store.FollowUp{}, fmt.Errorf("a follow-up's deadline can be at most %s ahead", humanDuration(MaxAhead))
	}
	return f, nil
}

var (
	prURL     = regexp.MustCompile(`^https?://github\.com/([\w.-]+/[\w.-]+)/pull/(\d+)(?:[/?#].*)?$`)
	prShort   = regexp.MustCompile(`^([\w.-]+/[\w.-]+)#(\d+)$`)
	runURL    = regexp.MustCompile(`^https?://github\.com/([\w.-]+/[\w.-]+)/actions/runs/(\d+)(?:[/?#].*)?$`)
	runShort  = regexp.MustCompile(`^([\w.-]+/[\w.-]+)/runs/(\d+)$`)
	sessionID = regexp.MustCompile(`^[\w-]{1,64}$`)
)

// NormalizeTarget checks that target names what kind is about and returns
// it in one form: owner/repo#123 for a pull request, owner/repo/runs/123
// for an Actions run. A pull request or run may be given as its GitHub URL.
func NormalizeTarget(kind, target string) (string, error) {
	target = strings.TrimSpace(target)
	switch kind {
	case store.FollowUpTime:
		if target != "" {
			return "", errors.New("a time follow-up takes no target")
		}
		return "", nil
	case store.FollowUpPRChecks, store.FollowUpPRClosed:
		for _, re := range []*regexp.Regexp{prURL, prShort} {
			if m := re.FindStringSubmatch(target); m != nil {
				return m[1] + "#" + m[2], nil
			}
		}
		return "", fmt.Errorf("%s needs a pull request as owner/repo#123 or its GitHub URL, not %q", kind, target)
	case store.FollowUpRun:
		for _, re := range []*regexp.Regexp{runURL, runShort} {
			if m := re.FindStringSubmatch(target); m != nil {
				return m[1] + "/runs/" + m[2], nil
			}
		}
		return "", fmt.Errorf("run needs a GitHub Actions run as owner/repo/runs/123 or its URL, not %q", target)
	case store.FollowUpSession:
		if !sessionID.MatchString(target) {
			return "", fmt.Errorf("session needs a session id from list_sessions, not %q", target)
		}
		return target, nil
	}
	return "", fmt.Errorf("follow-up kind %q is not one of %s", kind, strings.Join(store.FollowUpKinds, ", "))
}

// splitPR reads a normalized pull request target.
func splitPR(target string) (string, int) {
	repo, num, _ := strings.Cut(target, "#")
	n, _ := strconv.Atoi(num)
	return repo, n
}

// splitRun reads a normalized run target.
func splitRun(target string) (string, string) {
	repo, id, _ := strings.Cut(target, "/runs/")
	return repo, id
}

// Waiting is what a pending follow-up waits on, in a few words for its row:
// "follow-up 14:30", "waiting on PR checks".
func Waiting(f store.FollowUp, now time.Time) string {
	if f.Failures >= FailuresShown {
		return "follow-up check failing"
	}
	switch f.Kind {
	case store.FollowUpRun:
		return "waiting on a CI run"
	case store.FollowUpPRChecks:
		return "waiting on PR checks"
	case store.FollowUpPRClosed:
		return "waiting on a PR merge"
	case store.FollowUpSession:
		return "waiting on a session"
	}
	return "follow-up " + Clock(f.NotBefore, now)
}

// Clock is a time the way a row shows it: 14:30 today, Thu 09:00 this
// week, Dec 1 beyond.
func Clock(at, now time.Time) string {
	at = at.In(now.Location())
	switch {
	case sameDay(at, now):
		return at.Format("15:04")
	case at.Sub(now) < 6*24*time.Hour && at.After(now):
		return at.Format("Mon 15:04")
	}
	return at.Format("Jan 2")
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// Describe is the condition in a sentence's words: "PR owner/repo#12's
// checks to finish".
func Describe(f store.FollowUp) string {
	switch f.Kind {
	case store.FollowUpRun:
		return "GitHub Actions run " + f.Target + " to finish"
	case store.FollowUpPRChecks:
		return "the checks on pull request " + f.Target + " to finish"
	case store.FollowUpPRClosed:
		return "pull request " + f.Target + " to be merged or closed"
	case store.FollowUpSession:
		return "session " + f.Target + " to finish its turn"
	}
	return f.NotBefore.Format("2006-01-02 15:04 MST")
}

// WakeBody is the message a fired follow-up leaves in its session's inbox:
// the note it left itself, what happened, and what it may do next.
func WakeBody(f store.FollowUp, outcome string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scheduled follow-up %d fired: %s.\n", f.ID, outcome)
	fmt.Fprintf(&b, "Your note: %s\n", f.Note)
	if f.Condition() {
		fmt.Fprintf(&b, "It waited on %s.", Describe(f))
		if f.LastSeen != "" {
			fmt.Fprintf(&b, " The last check saw: %s.", f.LastSeen)
		}
		b.WriteString("\n")
	}
	if f.Previous != "" {
		fmt.Fprintf(&b, "This is follow-up %d in a row; the one before fired because: %s.\n", f.Chain+1, f.Previous)
	}
	b.WriteString("Check the current state yourself before acting; this fired on what the board saw, and it grants no approval. " +
		"If there is still nothing to act on, schedule another with a condition (schedule_follow_up, or gate-inbox follow-up from a shell) and end your turn. " +
		"If you already handled this, carry on.")
	return b.String()
}

// stopped is whether a session's turn has ended for a session condition.
func stopped(sess store.Session) bool {
	if sess.Archived {
		return true
	}
	switch sess.Status {
	case status.Working, status.Starting, status.Pending, status.Delegating, status.Background:
		return false
	}
	return true
}

func humanDuration(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
	return d.String()
}
