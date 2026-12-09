// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// Waiting on another session is one parked tool call instead of a polling
// loop that reads a pane, and a screen read per tick is what makes an
// orchestrating agent expensive.
//
// Waiting on a set is the same trade made once for a whole fan-out. A
// coordinator on this board holds 44 children; one blocking call per child
// is not a strategy, and it was the only shape on offer. This call parks on
// the set, ends on the first arrival, and hands back where every member of
// the set stands -- so the parent that learns child three finished also
// learns what the other four are doing, without paying for a list.
const (
	// DefaultWaitTimeout sits under the 60s Codex CLI cuts a call at, so an
	// ordinary wait answers inside every client's own patience.
	DefaultWaitTimeout = 50 * time.Second
	// MaxWaitTimeout is what a client tolerates, not what this loop could
	// sit through. Callers cut the call at around 120s, and the 5 minute
	// ceiling this used to advertise was a maximum nobody could reach: 898
	// of 1127 waits on this board were backgrounded by the calling harness
	// instead, 33.2 hours parked, collected through 1729 notification turns
	// that each cost the manager a turn to read. A ceiling the client will
	// not honour buys a background task and a round trip rather than a
	// longer wait, so this is the longest one that still comes back as an
	// answer. A parent that needs more waits again, or waits on the whole
	// set and lets the first arrival end it.
	MaxWaitTimeout = 2 * time.Minute
	minWaitPoll    = 500 * time.Millisecond
	// waitPoll paces a wait's look at the store. A status lands when the
	// board's pass writes it, and a reply or a delivery when its own writer
	// commits; none of them on this call's clock. A wait that looked once per
	// pass interval answered each of them up to two seconds late, a second
	// on average, and a parent waits on its children hundreds of times a
	// day. The look is store reads only, half a millisecond for a set of
	// eight, so four a second cost a fifth of a percent of a core and cut
	// the average lag from a second to an eighth of one.
	waitPoll = 250 * time.Millisecond

	WaitReached  = "reached"
	WaitTimedOut = "timed_out"
	WaitDied     = "died"
	// existsEvery keeps the liveness check to one board pass in four, since
	// it forks a tmux process, while the status read is a cheap indexed
	// lookup. One scan answers for the whole set, so that cost does not grow
	// with it.
	existsEvery = 4
)

// restingStates is what "the session stopped working" means. Finished is
// rewritten to idle once the manager acknowledges it, and a manager tick
// can pass through both between two polls, so waiting on the whole set is
// the only way not to miss the moment. Delegating and background are not
// among them: those sessions ended their turns, but a child's result or a
// shell left running is still coming back into them.
var restingStates = []string{status.Finished, status.Waiting, status.Idle, status.Errored, status.Dead, status.Hibernating}

// WaitOptions says what one wait is parked on. MessageID selects a receipt
// instead of session states. Children is the set a parent
// means when it asks whether its wave is done; naming ids is for a subset of
// it, or for sessions the caller did not spawn -- this call has never
// required the target be a child.
type WaitOptions struct {
	MessageID     *int64
	SessionIDs    []string
	Children      bool
	Until         []string
	Timeout       time.Duration
	IncludeDigest bool
}

// WaitStanding is one waited-on session as the wait left it. The outcomes
// are the call's own three read per session: timed_out means this one had
// not arrived when the call returned, and Session.Status says what it was
// doing instead.
type WaitStanding struct {
	Session Session `json:"session" jsonschema:"the waited-on session as it stood when the wait returned"`
	Outcome string  `json:"outcome" jsonschema:"reached (it arrived at an awaited state), died (its pane is gone and dead was not among them), or timed_out (it had not arrived yet; session.status is what it was doing)"`
}

// knownStates is every state a row can hold. Both the wait states and the
// list's status filter are read against it, so a state added to one front
// is never accepted by one caller and refused by the other.
var knownStates = map[string]bool{
	status.Starting: true, status.Working: true, status.Waiting: true, status.Delegating: true,
	status.Background: true, status.Finished: true, status.Idle: true, status.Errored: true, status.Dead: true,
	status.Hibernating: true,
}

func normalizeState(raw string) (string, error) {
	state := strings.ToLower(strings.TrimSpace(raw))
	if !knownStates[state] {
		valid := make([]string, 0, len(knownStates))
		for name := range knownStates {
			valid = append(valid, name)
		}
		sort.Strings(valid)
		return "", fmt.Errorf("unknown state %q; valid states are %s", raw, strings.Join(valid, ", "))
	}
	return state, nil
}

type WaitResult struct {
	Session      Session        `json:"session,omitzero" jsonschema:"the session that decided this call: the one that arrived, or died, or the single target that did neither"`
	Reached      bool           `json:"reached" jsonschema:"true when a session reached an awaited state or the receipt reached the requested milestone"`
	Outcome      string         `json:"outcome" jsonschema:"reached (one of them arrived at an awaited state), died (one died and none arrived), or timed_out; receipt waits can also return held, dropped or superseded"`
	Waited       string         `json:"waited" jsonschema:"how long the wait lasted"`
	ManagerAwake bool           `json:"manager_awake" jsonschema:"whether Gate Inbox is running to advance session statuses and deliver queued messages"`
	Standing     []WaitStanding `json:"standing,omitempty" jsonschema:"where every waited-on session stood when this returned, so a fan-out never needs a follow-up list to find out what it is still waiting for"`
	Digest       *ReadDigest    `json:"digest,omitempty" jsonschema:"the deciding session's latest status, dialog and result, if include_digest was requested and the digest could be read"`
	Cursor       string         `json:"cursor,omitempty" jsonschema:"the digest's transcript position, usable as since in read_session"`
	Degraded     string         `json:"degraded,omitempty" jsonschema:"why the digest or its transcript was unavailable"`

	Receipt *MessageReceipt `json:"receipt,omitempty" jsonschema:"status of the exact message, present only for a receipt wait"`
}

func normalizeWaitTimeout(timeout time.Duration) (time.Duration, error) {
	switch {
	case timeout < 0 || timeout > MaxWaitTimeout:
		return 0, fmt.Errorf("timeout %s is outside 0 to %s; wait again when this one returns", timeout, MaxWaitTimeout)
	case timeout == 0:
		return DefaultWaitTimeout, nil
	default:
		return timeout, nil
	}
}

func normalizeWaitStates(until []string) ([]string, error) {
	if len(until) == 0 {
		return restingStates, nil
	}
	seen := map[string]bool{}
	states := make([]string, 0, len(until))
	for _, raw := range until {
		state, err := normalizeState(raw)
		if err != nil {
			return nil, err
		}
		if !seen[state] {
			seen[state] = true
			states = append(states, state)
		}
	}
	return states, nil
}

// Wait parks on a message receipt or until one of the target sessions
// reaches one of the given states or the timeout expires. A timeout is an outcome rather than a
// failure: the caller gets each session's current state and decides what to
// do with it.
//
// The first arrival ends the call for the whole set, which is what makes
// this usable as a loop: park, act on whoever moved, park again on what is
// left. So does the set running out: every target settled, whether it
// arrived or died.
//
// Those two are the whole rule, and a death is deliberately not a third.
// Over one target "everything settled" is "that one died", so a single wait
// still returns the moment its session's pane goes -- the status of a
// session with no pane will never move again. Over five it is not: one
// child dying is no reason to stop waiting on the four still working, and
// ending there would make a children wait useless the moment a wave left a
// dead row behind. It would return that same death instantly, forever. The
// death is reported in the standing whenever the call does return.
func (s *Sessions) Wait(ctx context.Context, sessionID string, opts WaitOptions) (result WaitResult, err error) {
	if opts.MessageID != nil {
		return s.waitReceipt(ctx, sessionID, opts)
	}
	timeout := opts.Timeout
	// This one is long on purpose, so its duration says nothing on its own;
	// the outcome is what makes the span worth having. A board where waits
	// end in timed_out rather than reached is one whose poller is not
	// advancing statuses, and nothing else reports that in aggregate.
	op := start("sessioncmd.wait", sessionAttr(sessionID))
	defer func() {
		op.done(&err,
			tracing.Attr{Key: "outcome", Value: result.Outcome},
			tracing.Attr{Key: "targets", Value: len(result.Standing)},
			tracing.Attr{Key: "timeout", Value: timeout})
	}()
	states, err := normalizeWaitStates(opts.Until)
	if err != nil {
		return WaitResult{}, err
	}
	timeout, err = normalizeWaitTimeout(timeout)
	if err != nil {
		return WaitResult{}, err
	}
	runtime, err := s.open()
	if err != nil {
		return WaitResult{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return WaitResult{}, err
	}
	targets, err := runtime.waitTargets(caller, opts)
	if err != nil {
		return WaitResult{}, err
	}
	// The liveness scan only covers an adopted pane once the driver has been
	// told where it is. Without this an adopted child reads as having no pane
	// on the first scan, and the wait reports a running session as dead.
	for _, target := range targets {
		if err := runtime.reach(target); err != nil {
			return WaitResult{}, err
		}
	}

	wanted := map[string]bool{}
	for _, state := range states {
		wanted[state] = true
	}
	// The fork keeps the board's pace, not this loop's: what the scan
	// costs per minute is what it cost before the look got faster.
	liveEvery := existsEvery * max(runtime.cfg.PollInterval.Duration, minWaitPoll)
	var livedAt time.Time
	started := time.Now()
	deadline := started.Add(timeout)
	ticker := time.NewTicker(waitPoll)
	defer ticker.Stop()
	// Waking only on the poll would overshoot a timeout shorter than the
	// interval, which is the one thing a caller asked this call to bound.
	expiry := time.NewTimer(time.Until(deadline))
	defer expiry.Stop()

	// The liveness reading, carried between ticks so a scan that failed can
	// leave the last one standing. An id missing from this map reads as a
	// death, and inventing one for a session that is running is the single
	// answer this call must never give.
	live := make(map[string]bool, len(targets))
	for _, target := range targets {
		live[target.ID] = true
	}

	holds := pacedHolds(runtime.heldReason, max(runtime.cfg.PollInterval.Duration, minWaitPoll))
	pending := func(target store.Session) (bool, error) {
		return runtime.awaitsDeliveryHeld(caller.ID, target, holds)
	}

	for {
		current, err := runtime.waitSet(targets)
		if err != nil {
			return WaitResult{}, err
		}
		if time.Since(livedAt) >= liveEvery {
			runtime.refreshLive(live)
			livedAt = time.Now()
		}
		seen, outcome, settled, err := observeWait(current, live, wanted, pending)
		if err != nil {
			return WaitResult{}, err
		}
		if outcome == WaitReached || settled == len(seen) || !time.Now().Before(deadline) {
			// The cheap ticks trust the last scan; the answer we hand back
			// is worth one more fork to get right.
			runtime.refreshLive(live)
			seen, outcome, _, err = observeWait(current, live, wanted, pending)
			if err != nil {
				return WaitResult{}, err
			}
			if !opts.IncludeDigest {
				// Keep the existing finish acknowledgement for callers
				// using the status-only wait.
				for _, observed := range seen {
					noteSpawnerRead(runtime, caller.ID, observed.session)
				}
				return runtime.waitResult(seen, outcome, started)
			}
			result, err := runtime.waitResult(seen, outcome, started)
			if err == nil && result.Outcome != WaitTimedOut {
				for _, observed := range seen {
					if observed.session.ID == result.Session.ID {
						s.addWaitDigest(runtime, caller, observed.session, &result)
						break
					}
				}
			}
			return result, err
		}
		select {
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		case <-ticker.C:
		case <-expiry.C:
		}
	}
}

// waitSet reads the set as it stands this tick: store reads only, so a wait
// can afford one several times a second.
func (r *runtime) waitSet(targets []store.Session) ([]store.Session, error) {
	current := make([]store.Session, 0, len(targets))
	for _, target := range targets {
		// The manager writes status only for a session it can still see,
		// so a pane that vanished reads dead here before the next poll
		// lands.
		sess, err := r.agent(target.ID)
		if err != nil {
			return nil, err
		}
		current = append(current, sess)
	}
	// A child that ended its turn on a fan-out of its own reads delegating,
	// not finished, so the default wait does not hand it back before the
	// results it is waiting on.
	delegating, err := r.delegatingIDs()
	if err != nil {
		return nil, err
	}
	for i := range current {
		if delegating[current[i].ID] {
			current[i].Status = status.Delegating
		}
	}
	// A hibernated session is resting, not dead: it stopped only once it
	// was at rest, and it comes back on its next message.
	hibernated, err := r.store.Hibernated()
	if err != nil {
		return nil, err
	}
	return store.ApplyHibernated(current, hibernated), nil
}

// waitObservation is one target read on one tick, before it becomes the
// Session record the caller sees -- which costs a tmux call per running
// session and is only worth paying once, on the way out.
type waitObservation struct {
	session store.Session
	running bool
	state   string
	outcome string
}

// observeWait reads the whole set against what was awaited and returns the
// call's own outcome with it, plus how many of the set have stopped moving.
// The outcome is the best standing in the set, so a death is still what a
// caller is told about when nothing arrived; the count is what says the set
// is spent, and only that ends a wait the arrival did not.
//
// A running session whose status predates a message the caller queued for
// it is still on the turn before that message, so its state is not an
// arrival yet.
func observeWait(current []store.Session, live, wanted map[string]bool, pending func(store.Session) (bool, error)) ([]waitObservation, string, int, error) {
	seen := make([]waitObservation, 0, len(current))
	overall := WaitTimedOut
	settled := 0
	for _, sess := range current {
		running := live[sess.ID]
		state := sess.Status
		if !running && state != status.Hibernating {
			state = status.Dead
		}
		observed := waitObservation{session: sess, running: running, state: state, outcome: WaitTimedOut}
		reached := wanted[state]
		if reached && running {
			awaiting, err := pending(sess)
			if err != nil {
				return nil, "", 0, err
			}
			reached = !awaiting
		}
		switch {
		case reached:
			observed.outcome = WaitReached
		case !running && state != status.Hibernating:
			observed.outcome = WaitDied
		}
		if observed.outcome != WaitTimedOut {
			settled++
		}
		if observed.outcome == WaitReached || (observed.outcome == WaitDied && overall == WaitTimedOut) {
			overall = observed.outcome
		}
		seen = append(seen, observed)
	}
	return seen, overall, settled, nil
}

// waitTargets resolves what this call parks on. A children wait reads
// parent_id as the board stores it, so a parent's set is exactly what the
// board says it spawned.
func (r *runtime) waitTargets(caller store.Session, opts WaitOptions) ([]store.Session, error) {
	if opts.Children {
		if len(opts.SessionIDs) > 0 {
			return nil, errors.New("wait on children or on named sessions, not both; children is every session you spawned")
		}
		return r.callerChildren(caller)
	}
	if len(opts.SessionIDs) == 0 {
		return nil, fmt.Errorf(
			"nothing to wait on; name the sessions by id from %s, or wait on children to park on every session you spawned",
			r.words.ListSessions)
	}
	seen := map[string]bool{}
	targets := make([]store.Session, 0, len(opts.SessionIDs))
	for _, id := range opts.SessionIDs {
		target, err := r.agent(id)
		if err != nil {
			return nil, err
		}
		if target.ID == caller.ID {
			return nil, errors.New("a session cannot wait on itself; it is the one making this call")
		}
		if target.Archived {
			return nil, fmt.Errorf("session %s is archived, so its status no longer advances; restore it with %s first", target.ID, r.words.Restore)
		}
		if seen[target.ID] {
			continue
		}
		seen[target.ID] = true
		targets = append(targets, target)
	}
	return targets, nil
}

// callerChildren is the caller's fan-out as the board holds it. An archived
// child is left out rather than refused the way a named one is: it is no
// longer part of the wave, and one filed away should not stop a wait on the
// four still running. A terminal is a shell, never an agent with a turn to
// end.
func (r *runtime) callerChildren(caller store.Session) ([]store.Session, error) {
	sessions, err := r.store.ListSessions(true)
	if err != nil {
		return nil, err
	}
	children := make([]store.Session, 0, len(sessions))
	for _, child := range sessions {
		if child.ParentID != caller.ID || child.Archived || r.cfg.Tools[child.Tool].Shell {
			continue
		}
		children = append(children, child)
	}
	if len(children) == 0 {
		return nil, ErrNoChildren
	}
	return children, nil
}

// ErrNoChildren refuses a wait on the children of a session with none here.
var ErrNoChildren = errors.New(
	"this session has no children to wait on; spawn them first, or name the sessions to wait on by id")

// refreshLive replaces the liveness reading in place when tmux answers. One
// scan covers the whole set, adopted panes on other servers included, so
// this costs a fork per tick rather than a fork per child. A scan that
// failed is not an answer about anybody, so the previous reading stands and
// the wait is late rather than wrong.
func (r *runtime) refreshLive(live map[string]bool) {
	panes, err := r.driver.Panes()
	if err != nil {
		logging.Info("wait could not read pane liveness", "error", err)
		return
	}
	for id := range live {
		_, running := panes[id]
		live[id] = running
	}
}

// awaitsDelivery reports a message from the caller that target's status
// predates, which leaves that status on the turn before the message.
func (r *runtime) awaitsDelivery(callerID string, target store.Session) (bool, error) {
	return r.awaitsDeliveryHeld(callerID, target, r.heldReason)
}

// awaitsDeliveryHeld is awaitsDelivery with the hold read through held.
func (r *runtime) awaitsDeliveryHeld(callerID string, target store.Session, held func(string) (string, error)) (bool, error) {
	queued, typedSince, err := r.store.HandoffFrom(target.ID, callerID, target.LastStatusAt)
	if err != nil || typedSince || !queued {
		return typedSince, err
	}
	reason, err := held(target.ID)
	return reason == "", err
}

// pacedHolds answers read from a reading of the same session no older than
// every. A hold read forks tmux and captures the pane, and a wait looks far
// more often than a hold can change: it comes and goes with the board's pass,
// which is the pace this keeps. Whether the message has been typed is a store
// read, and that one runs on every look.
func pacedHolds(read func(string) (string, error), every time.Duration) func(string) (string, error) {
	type reading struct {
		at     time.Time
		reason string
	}
	last := map[string]reading{}
	return func(id string) (string, error) {
		if got, ok := last[id]; ok && time.Since(got.at) < every {
			return got.reason, nil
		}
		reason, err := read(id)
		if err != nil {
			return "", err
		}
		last[id] = reading{at: time.Now(), reason: reason}
		return reason, nil
	}
}

func (r *runtime) waitResult(seen []waitObservation, outcome string, started time.Time) (WaitResult, error) {
	awake, err := r.managerAwake(time.Now())
	if err != nil {
		return WaitResult{}, err
	}
	result := WaitResult{
		Reached:      outcome == WaitReached,
		Outcome:      outcome,
		Waited:       time.Since(started).Round(time.Second).String(),
		ManagerAwake: awake,
		Standing:     make([]WaitStanding, 0, len(seen)),
	}
	for _, observed := range seen {
		info := r.sessionInfo(observed.session, observed.running, false)
		info.Status = observed.state
		result.Standing = append(result.Standing, WaitStanding{Session: info, Outcome: observed.outcome})
	}
	// Session is whichever one decided the call, so a single-target wait
	// answers exactly as it always did and a fan-out leads with the session
	// that moved rather than an arbitrary member of the set.
	result.Session = result.Standing[0].Session
	for _, standing := range result.Standing {
		if standing.Outcome == outcome {
			result.Session = standing.Session
			break
		}
	}
	return result, nil
}

// addWaitDigest reads only the session that decided the wait, after polling
// has ended. A pane can disappear between that observation and the capture.
func (s *Sessions) addWaitDigest(r *runtime, caller, target store.Session, result *WaitResult) {
	target.Status = result.Session.Status
	screen, err := s.readScreen(r, caller, target, result.Session, ReadOptions{View: ReadDigestView})
	if err != nil {
		logging.Info("wait could not read the deciding session's digest", "session", target.ID, logging.Err(err))
		result.Degraded = "the deciding session's pane could not be captured for its digest"
		return
	}
	result.Digest, result.Cursor, result.Degraded = &screen.Digest, screen.Cursor, screen.Degraded
	// Only the result can stand in for the finish notice that would
	// otherwise be delivered before this child becomes eligible to file.
	if result.Session.Status == status.Finished && screen.Digest.Result != "" {
		noteSpawnerRead(r, caller.ID, target)
	}
}
