package sessioncmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/store"
)

// FollowUpInfo is a follow-up as the tools report it.
type FollowUpInfo struct {
	ID        int64  `json:"id"`
	SessionID string `json:"session_id"`
	Note      string `json:"note"`
	Kind      string `json:"kind" jsonschema:"time, run, pr_checks, pr_closed or session"`
	Target    string `json:"target,omitempty"`
	At        string `json:"at" jsonschema:"earliest fire or first check, RFC3339"`
	Deadline  string `json:"deadline,omitempty" jsonschema:"when an unmet condition fires anyway, RFC3339"`
	State     string `json:"state" jsonschema:"pending, fired or cancelled"`
	Waiting   string `json:"waiting,omitempty" jsonschema:"what the row says while it is pending"`
	Chain     int    `json:"chain,omitempty" jsonschema:"follow-ups in a row before this one"`
	LastSeen  string `json:"last_seen,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
}

func followUpInfo(f store.FollowUp, now time.Time) FollowUpInfo {
	info := FollowUpInfo{
		ID: f.ID, SessionID: f.SessionID, Note: f.Note, Kind: f.Kind, Target: f.Target,
		At: f.NotBefore.Format(time.RFC3339), State: f.State, Chain: f.Chain,
		LastSeen: f.LastSeen, LastError: f.LastError, Outcome: f.Outcome,
	}
	if !f.Deadline.IsZero() {
		info.Deadline = f.Deadline.Format(time.RFC3339)
	}
	if f.State == store.FollowUpPending {
		info.Waiting = followup.Waiting(f, now)
		if f.Outcome != "" {
			// Run now is queued; outcome stays empty until the row ends.
			info.Outcome = ""
		}
	}
	return info
}

// FollowUpResult is what scheduling a follow-up did.
type FollowUpResult struct {
	FollowUp FollowUpInfo `json:"follow_up"`
	// Sleep says what happens to the calling session now.
	Sleep string `json:"sleep"`
}

// followUpRest is how long a session with a pending follow-up must rest at
// its prompt before the board hibernates it. Long enough that a session the
// operator is talking to is not stopped between their messages, short
// enough that one that only waits gives its memory back within the pass or
// two after its turn.
const followUpRest = 90 * time.Second

// ScheduleFollowUp records a follow-up for the calling session, replacing
// any it already had. It is the Scheduled follow-ups experiment and refuses
// while that is off. It does not stop the caller: once the caller's turn
// ends and it has rested, the board hibernates it (HibernateForFollowUps),
// and the follow-up's message wakes it. Sleep says whether that will
// happen, and why not when it cannot.
func (s *Sessions) ScheduleFollowUp(sessionID string, spec followup.Spec) (result FollowUpResult, err error) {
	defer start("sessioncmd.schedule_follow_up", sessionAttr(sessionID)).done(&err)
	if strings.TrimSpace(sessionID) == "" {
		return FollowUpResult{}, errors.New("a follow-up is scheduled by the session it wakes: run this from a session Gate Inbox manages")
	}
	runtime, err := s.open()
	if err != nil {
		return FollowUpResult{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return FollowUpResult{}, err
	}
	if runtime.cfg.Tools[caller.Tool].ActivityCutoff == "" {
		return FollowUpResult{}, fmt.Errorf("tool %q declares no activity_cutoff, so Gate Inbox could never type a follow-up into %s; add one to config.toml", caller.Tool, caller.ID)
	}
	now := time.Now()
	f, err := followup.Build(caller.ID, spec, now)
	if err != nil {
		return FollowUpResult{}, err
	}
	if f.Kind == store.FollowUpSession {
		if f.Target == caller.ID {
			return FollowUpResult{}, errors.New("a session cannot wait on its own turn to end")
		}
		if _, err := runtime.store.GetAny(f.Target); err != nil {
			return FollowUpResult{}, fmt.Errorf("session %s: %w", f.Target, err)
		}
	}
	stored, err := runtime.store.ScheduleFollowUp(f, now)
	if err != nil {
		return FollowUpResult{}, err
	}
	result.FollowUp = followUpInfo(stored, now)
	if warning := reviveWarning(runtime, caller); warning != "" {
		result.Sleep = "this session will not hibernate (" + warning + "); it stays up and the follow-up arrives in its inbox"
	} else if dueTooSoonToSleep(stored, now) {
		result.Sleep = "end your turn now: the follow-up is due within a few minutes, so this session stays up and it arrives in its inbox"
	} else {
		result.Sleep = fmt.Sprintf("end your turn now: once this session has rested at its prompt for %d seconds the board hibernates it, unless it still has background work running or the user is in it, and the follow-up wakes it on this conversation", int(followUpRest.Seconds()))
	}
	return result, nil
}

// FollowUp is targetID's pending follow-up, else its newest one; ok is
// false when it never had one. An empty targetID is the caller.
func (s *Sessions) FollowUp(sessionID, targetID string) (info FollowUpInfo, ok bool, err error) {
	runtime, err := s.open()
	if err != nil {
		return FollowUpInfo{}, false, err
	}
	defer runtime.store.Close()
	id, err := followUpTarget(runtime, sessionID, targetID)
	if err != nil {
		return FollowUpInfo{}, false, err
	}
	f, ok, err := runtime.store.PendingFollowUp(id)
	if err == nil && !ok {
		f, ok, err = runtime.store.LastFollowUp(id)
	}
	if err != nil || !ok {
		return FollowUpInfo{}, false, err
	}
	return followUpInfo(f, time.Now()), true, nil
}

// CancelFollowUp cancels targetID's pending follow-up. A session may cancel
// only its own (an empty targetID); an operator's shell, with no calling
// session, names the session.
func (s *Sessions) CancelFollowUp(sessionID, targetID string) (info FollowUpInfo, err error) {
	defer start("sessioncmd.cancel_follow_up", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return FollowUpInfo{}, err
	}
	defer runtime.store.Close()
	id, err := followUpTarget(runtime, sessionID, targetID)
	if err != nil {
		return FollowUpInfo{}, err
	}
	reason := "the user cancelled it"
	if sessionID != "" {
		reason = "the session cancelled it"
	}
	f, ok, err := runtime.store.CancelFollowUp(id, reason, time.Now())
	if err != nil {
		return FollowUpInfo{}, err
	}
	if !ok {
		return FollowUpInfo{}, fmt.Errorf("session %s has no pending follow-up", id)
	}
	return followUpInfo(f, time.Now()), nil
}

// RunFollowUpNow makes targetID's pending follow-up fire on the board's next
// pass, whatever its time or condition. It is the operator's: a session
// wanting to act now simply acts.
func (s *Sessions) RunFollowUpNow(sessionID, targetID string) (err error) {
	defer start("sessioncmd.run_follow_up_now", sessionAttr(targetID)).done(&err)
	if sessionID != "" {
		return errors.New("a session does not run its own follow-up early: it can act now, or cancel it")
	}
	runtime, err := s.open()
	if err != nil {
		return err
	}
	defer runtime.store.Close()
	ok, err := runtime.store.RunFollowUpNow(targetID, "the user ran it early", time.Now())
	if err == nil && !ok {
		err = fmt.Errorf("session %s has no pending follow-up", targetID)
	}
	return err
}

// followUpTarget is the session a follow-up command is about: the caller's
// own when it names none, and never another session's for a caller.
func followUpTarget(runtime *runtime, sessionID, targetID string) (string, error) {
	targetID = strings.TrimSpace(targetID)
	if sessionID == "" {
		if targetID == "" {
			return "", errors.New("name the session whose follow-up this is")
		}
		sess, err := runtime.store.GetAny(targetID)
		return sess.ID, err
	}
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return "", err
	}
	if targetID != "" && targetID != caller.ID {
		return "", errors.New("a session can only see or change its own follow-up")
	}
	return caller.ID, nil
}

// dueTooSoonToSleep is a time follow-up due so soon that a stop and
// relaunch would cost more than keeping the session up saves.
func dueTooSoonToSleep(f store.FollowUp, now time.Time) bool {
	return f.Kind == store.FollowUpTime && !f.NotBefore.After(now.Add(3*followUpRest))
}

// HibernateForFollowUps hibernates every session that has a pending
// follow-up and has rested at its prompt for followUpRest, without waiting
// for memory pressure: all it has left is the wait, and the follow-up wakes
// it. It passes every check Hibernate makes, so a session with background
// work running, a dialog up or a draft typed stays up, as does one hold
// names (the session the operator is in, triage's next handoffs).
func (s *Sessions) HibernateForFollowUps(hold HibernateHold) (result HibernateResult, err error) {
	defer start("sessioncmd.hibernate_follow_ups").done(&err)
	runtime, err := s.open()
	if err != nil {
		return result, err
	}
	defer runtime.store.Close()
	pending, err := runtime.store.PendingFollowUps()
	if err != nil || len(pending) == 0 {
		return result, err
	}
	hibernated, err := runtime.store.Hibernated()
	if err != nil {
		return result, err
	}
	asleep := map[string]bool{}
	for _, id := range hibernated {
		asleep[id] = true
	}
	var rows []store.Session
	now := time.Now()
	procs := agentsession.NewProcs()
	for _, f := range pending {
		if asleep[f.SessionID] || dueTooSoonToSleep(f, now) {
			continue
		}
		sess, err := runtime.store.Get(f.SessionID)
		if err != nil {
			continue
		}
		if !runtime.driver.Exists(sess.ID) {
			continue
		}
		if reason := hold.reason(sess.ID); reason != "" {
			result.Held = append(result.Held, sess.ID+": "+reason)
			continue
		}
		if rows == nil {
			if rows, err = runtime.store.ListSessions(false); err != nil {
				return result, err
			}
		}
		if reason := s.hibernateBlocker(runtime, sess, rows, followUpRest, now, procs); reason != "" {
			result.Held = append(result.Held, sess.ID+": "+reason)
			continue
		}
		s.hibernateOne(runtime, sess, &result)
	}
	return result, nil
}

// FollowUpsEnabled reports whether the Scheduled follow-ups experiment is
// on, which decides whether the follow-up tools are offered at all. Like
// SnoozeEnabled it opens the state database read-only.
func (s *Sessions) FollowUpsEnabled() bool {
	st, err := store.OpenReadOnly(s.statePath())
	if err != nil {
		return false
	}
	defer st.Close()
	return st.FollowUpsEnabled()
}

// FollowUpRequest is a follow-up as the MCP tool and the CLI take it, in
// words: a length or a clock time, a condition, a deadline.
type FollowUpRequest struct {
	Note string
	// In is a length from now, such as 20m, 2h or 1d; At is a moment
	// (15:04, 2006-01-02 15:04 or RFC3339). At most one; neither is now.
	In, At string
	// Kind is empty for a time follow-up, else one of store.FollowUpKinds;
	// Target is its PR, run or session.
	Kind, Target string
	// Deadline is a length from At or a moment.
	Deadline string
}

// ParseFollowUp turns req into a Spec; Build does the rest of the checking.
func ParseFollowUp(req FollowUpRequest, now time.Time) (followup.Spec, error) {
	spec := followup.Spec{Note: req.Note, Kind: strings.TrimSpace(req.Kind), Target: strings.TrimSpace(req.Target)}
	if spec.Kind == store.FollowUpTime {
		spec.Kind = ""
	}
	if spec.Kind != "" && !validKind(spec.Kind) {
		return followup.Spec{}, fmt.Errorf("unknown condition %q: use one of %s", spec.Kind, strings.Join(store.FollowUpKinds, ", "))
	}
	in, at := strings.TrimSpace(req.In), strings.TrimSpace(req.At)
	switch {
	case in != "" && at != "":
		return followup.Spec{}, errors.New("give a follow-up in or at, not both")
	case in != "":
		d, err := parseSnoozeLength(in)
		if err != nil {
			return followup.Spec{}, err
		}
		spec.At = now.Add(d)
	case at != "":
		t, err := parseSnoozeMoment(at, now)
		if err != nil {
			return followup.Spec{}, err
		}
		spec.At = t
	}
	if deadline := strings.TrimSpace(req.Deadline); deadline != "" {
		from := spec.At
		if from.IsZero() {
			from = now
		}
		if d, err := parseSnoozeLength(deadline); err == nil {
			spec.Deadline = from.Add(d)
		} else if t, err := parseSnoozeMoment(deadline, now); err == nil {
			spec.Deadline = t
		} else {
			return followup.Spec{}, fmt.Errorf("deadline %q is neither a length such as 6h nor a time such as 18:00", deadline)
		}
	}
	return spec, nil
}

func validKind(kind string) bool {
	for _, k := range store.FollowUpKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// FormatFollowUp is a follow-up in one or two lines for the CLI and tools.
func FormatFollowUp(info FollowUpInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "follow-up %d for %s: %s", info.ID, info.SessionID, info.State)
	if info.Waiting != "" {
		fmt.Fprintf(&b, " (%s)", info.Waiting)
	}
	fmt.Fprintf(&b, "\nnote: %s", info.Note)
	if info.Outcome != "" {
		fmt.Fprintf(&b, "\nresult: %s", info.Outcome)
	}
	return b.String()
}
