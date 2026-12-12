// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/resumecheck"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// ParkResult is what one park pass did to the board.
type ParkResult struct {
	// DryRun means Parked is the plan: nothing was stopped or recorded.
	DryRun bool      `json:"dry_run" jsonschema:"whether this was a rehearsal that changed nothing"`
	Parked []Session `json:"parked" jsonschema:"sessions stopped and recorded for unpark"`
	// Hibernated is the sessions that already met every condition hibernate
	// itself sets, stopped as a hibernation rather than parked: they stay on
	// the board with their mail and claims, and wake on their next message
	// instead of all coming back at the unpark. Only with hibernate_after set.
	Hibernated []Session `json:"hibernated,omitempty" jsonschema:"sessions idle at least hibernate_after and otherwise eligible for hibernation, hibernated instead of parked: unpark leaves them, and each wakes on its next message"`
	// HibernateAfter is the rest period the Hibernated entries were held to.
	HibernateAfter string `json:"hibernate_after,omitempty" jsonschema:"the hibernate_after rest period the hibernated sessions met, empty when hibernation is off"`
	// Promoted and Recovered are the Parked entries that were not managed
	// rows going in: an adopted pane turned into an owned row, and a gi_
	// session with no row given one. Both come back as managed sessions.
	Promoted  int `json:"promoted" jsonschema:"adopted panes stopped and turned into owned rows, so unpark restarts them as managed sessions"`
	Recovered int `json:"recovered" jsonschema:"gi_ sessions that had no board row and were given one before being stopped"`
	Terminals int `json:"terminals" jsonschema:"live terminals left running: a shell has no conversation to resume"`
	// Working names the parked sessions that were mid-turn when stopped:
	// working, starting up, or resting on a background shell or monitor
	// that would have woken them. The turn in progress, or the shell, is lost
	// either way; recording it is what lets unpark tell those agents to
	// carry on, without which a revived fan-out sits idle at its prompt.
	Working []string `json:"working,omitempty" jsonschema:"sessions stopped mid-turn, starting or on a background shell; unpark tells them to continue"`
	// Dormant names the parked sessions that had nothing in flight: at
	// rest themselves, and with no session under them still working. Unpark
	// brings them back after everything in flight, with nothing sent to
	// them; see hotSessions.
	Dormant []string `json:"dormant,omitempty" jsonschema:"parked sessions with nothing in flight, which unpark brings back last and sends nothing to"`
	// OwedDormant is how many of Owed are dormant, counting an earlier
	// park's dormant sessions too, not only this pass's.
	OwedDormant int  `json:"owed_dormant" jsonschema:"of the sessions unpark owes, how many come back last with nothing sent"`
	Self        bool `json:"self" jsonschema:"whether the calling session was left running"`
	// Orphans are gi_* sessions whose agent could not be identified, so no
	// row can say what to relaunch; they are left running and named.
	Orphans []string `json:"orphans,omitempty" jsonschema:"gi_ tmux sessions with no board row and no recognisable agent, left running"`
	// Warnings name a parked session unpark will not bring back as it was:
	// no conversation id was captured, its tool left the config, or its
	// directory is gone. Park stops it anyway, since the reboot would.
	Warnings []string `json:"warnings,omitempty" jsonschema:"parked sessions unpark cannot resume exactly, with the reason"`
	Errors   []string `json:"errors,omitempty" jsonschema:"sessions that could not be stopped, with the reason"`
	// Owed counts an earlier park's ids too, not only this pass's.
	Owed int `json:"owed" jsonschema:"sessions unpark will revive"`
}

// parkPass is the board as one park sees it, read once and shared by the
// managed, adopted and orphan branches.
type parkPass struct {
	runtime     *runtime
	scan        tmux.PaneScan
	procs       *adopt.ProcTable
	claude      []convo.ClaudeSession
	engine      *status.Engine
	result      ParkResult
	parked      []string
	interrupted []string
	dormant     []string
	// hibernate is the managed rows hibernate itself would take, by id,
	// decided before anything is stopped (see Park); hibernated is the ones
	// this pass stopped, or would stop, that way.
	hibernate  map[string]bool
	hibernated []string
	dryRun     bool
	// panes is each live row's screen, read once before anything is
	// stopped: the classification needs every row's state at the same
	// moment, and a parent stopped first would otherwise read its child's
	// screen after the child had gone too.
	panes map[string]string
	// states is each live row's state as read from panes, read once and
	// used for both the hot set and the nudge, so the two cannot disagree.
	states map[string]string
	// hot is the rows with work in flight, by id; see hotSessions.
	hot map[string]bool
}

// Park stops every live agent session on the board and records the set,
// so a machine can be rebooted and Unpark can bring exactly those sessions
// back. A managed session is stopped as Kill does. An adopted pane is
// stopped too, and its row promoted to a managed one: the conversation is
// read off the agent's own process, so Unpark restarts it as a gi_
// session on that conversation rather than in the window it borrowed. An
// gi_ session with no row is given one first, when its agent can be told
// from its process tree. Terminals, the calling session and rows already
// dead are left as they are and counted. Unlike the other commands it
// needs no calling session: the reboot is run from a plain shell, and a
// session that is parking the board is itself about to go.
//
// A dry run walks the same board and reports the same plan without
// stopping anything or touching the set, which is how the plan is checked
// against a live board that must stay up.
func (s *Sessions) Park(sessionID string, dryRun bool) (result ParkResult, err error) {
	// One pass over the whole board, ending every session on it. A person
	// runs this before a reboot and watches it, so what it costs per board is
	// worth having as a number rather than as an impression.
	op := start("sessioncmd.park", tracing.Attr{Key: "dry_run", Value: dryRun})
	defer func() { op.done(&err, tracing.Attr{Key: "parked", Value: len(result.Parked)}) }()
	runtime, err := s.open()
	if err != nil {
		return ParkResult{}, err
	}
	defer runtime.store.Close()
	sessions, err := runtime.store.ListSessions(false)
	if err != nil {
		return ParkResult{}, err
	}
	// The scan can only say whether an adopted pane is up once reach has
	// told the driver where it is.
	for _, sess := range sessions {
		if err := runtime.reach(sess); err != nil {
			return ParkResult{}, err
		}
	}
	scan, err := runtime.driver.ScanPanes()
	if err != nil {
		return ParkResult{}, err
	}
	engine, err := status.NewEngine(runtime.cfg)
	if err != nil {
		return ParkResult{}, err
	}
	pass := &parkPass{
		runtime: runtime,
		scan:    scan,
		procs:   adopt.NewProcTable(),
		claude:  convo.LiveClaudeSessions(s.claudeHome),
		engine:  engine,
		result:  ParkResult{DryRun: dryRun},
		dryRun:  dryRun,
		panes:   make(map[string]string, len(scan.PIDs)),
	}
	pending, err := runtime.store.PendingChildReports()
	if err != nil {
		return ParkResult{}, err
	}
	pass.states = make(map[string]string, len(sessions))
	for _, sess := range sessions {
		if scan.PIDs[sess.ID] == 0 {
			continue
		}
		pane, _ := runtime.driver.CapturePane(sess.ID)
		pass.panes[sess.ID] = pane
		pass.states[sess.ID] = pass.liveState(sess, pane)
	}
	pass.hibernate = s.parkHibernates(runtime, sessions, pass.states, sessionID)
	if after := runtime.cfg.HibernateAfter.Duration; after > 0 {
		pass.result.HibernateAfter = after.String()
	}
	pass.hot = hotSessions(sessions, pass.states, pending)
	rows := make(map[string]bool, len(sessions))
	for _, sess := range sessions {
		rows[sess.ID] = true
		if scan.PIDs[sess.ID] == 0 {
			continue
		}
		switch {
		case sess.TmuxPaneID != "":
			s.parkAdopted(pass, sess)
		case runtime.cfg.Tools[sess.Tool].Shell:
			pass.result.Terminals++
		case sess.ID == sessionID:
			pass.result.Self = true
		default:
			s.parkManaged(pass, sess)
		}
	}
	orphans := make([]string, 0)
	for id := range scan.PIDs {
		if !rows[id] {
			orphans = append(orphans, id)
		}
	}
	sort.Strings(orphans)
	for _, id := range orphans {
		s.parkOrphan(pass, id)
	}
	owed, err := runtime.store.Parked()
	if err != nil {
		return ParkResult{}, err
	}
	dormant, err := runtime.store.Dormant()
	if err != nil {
		return ParkResult{}, err
	}
	pass.result.Dormant = pass.dormant
	// A row an earlier park recorded and that was revived by hand since may
	// be one this pass hibernated; unpark no longer owes it.
	hibernated := func(id string) bool { return slices.Contains(pass.hibernated, id) }
	if dryRun {
		owed = slices.DeleteFunc(owed, hibernated)
		for _, id := range pass.parked {
			if !slices.Contains(owed, id) {
				owed = append(owed, id)
			}
		}
		// What the writes below would leave: this pass's verdict wins for
		// the rows it stopped, an earlier one's stands for the rest.
		dormant = slices.DeleteFunc(dormant, func(id string) bool { return slices.Contains(pass.parked, id) })
		dormant = append(dormant, pass.dormant...)
	} else {
		if err := runtime.store.RemoveParked(pass.hibernated); err != nil {
			return ParkResult{}, err
		}
		if err := runtime.store.RemoveInterrupted(pass.hibernated); err != nil {
			return ParkResult{}, err
		}
		if err := runtime.store.RemoveDormant(pass.hibernated); err != nil {
			return ParkResult{}, err
		}
		if len(pass.parked) > 0 {
			if err := runtime.store.SetParkedAt(time.Now()); err != nil {
				return ParkResult{}, err
			}
		}
		if err := runtime.store.AddParked(pass.parked); err != nil {
			return ParkResult{}, err
		}
		if err := runtime.store.AddInterrupted(pass.interrupted); err != nil {
			return ParkResult{}, err
		}
		// A row this pass found in flight may have been dormant in an
		// earlier park and revived by hand since; it is owed a revive now.
		hot := slices.DeleteFunc(slices.Clone(pass.parked), func(id string) bool { return slices.Contains(pass.dormant, id) })
		if err := runtime.store.RemoveDormant(hot); err != nil {
			return ParkResult{}, err
		}
		if err := runtime.store.AddDormant(pass.dormant); err != nil {
			return ParkResult{}, err
		}
		if owed, err = runtime.store.Parked(); err != nil {
			return ParkResult{}, err
		}
		if dormant, err = runtime.store.Dormant(); err != nil {
			return ParkResult{}, err
		}
	}
	pass.result.Owed = len(owed)
	for _, id := range dormant {
		if slices.Contains(owed, id) {
			pass.result.OwedDormant++
		}
	}
	return pass.result, nil
}

func (p *parkPass) fail(sess store.Session, err error) {
	p.result.Errors = append(p.result.Errors, fmt.Sprintf("%s (id %s): %v", sess.Name, sess.ID, err))
}

// record puts a stopped, or about-to-be-stopped, row on the result. The
// warning and the mid-turn check both read state the kill destroys: which
// conversation the pane held, and what its screen was showing.
func (p *parkPass) record(sess store.Session, pane string) {
	if warning := reviveWarning(p.runtime, sess); warning != "" {
		p.result.Warnings = append(p.result.Warnings, fmt.Sprintf("%s (id %s): %s", sess.Name, sess.ID, warning))
	}
	if inFlight[p.state(sess, pane)] {
		p.result.Working = append(p.result.Working, sess.ID)
		p.interrupted = append(p.interrupted, sess.ID)
	}
	if !p.hot[sess.ID] {
		p.dormant = append(p.dormant, sess.ID)
	}
	if !p.dryRun {
		sess.Status = status.Dead
	}
	p.result.Parked = append(p.result.Parked, p.runtime.sessionInfo(sess, p.dryRun, false))
	p.parked = append(p.parked, sess.ID)
}

// state is a row's state as the up-front read found it, or a fresh read
// for a row it did not cover: an orphan, which has no row to read then.
func (p *parkPass) state(sess store.Session, pane string) string {
	if state, ok := p.states[sess.ID]; ok {
		return state
	}
	return p.liveState(sess, pane)
}

// liveState reads the screen the way the poller does, so a row whose stored
// status is stale because no manager was polling still gets the right
// answer; only a screen the rules cannot read falls back to the row.
func (p *parkPass) liveState(sess store.Session, pane string) string {
	if pane != "" {
		if state, ok := p.engine.Match(sess.Tool, ansi.Strip(pane)); ok {
			return state
		}
	}
	return sess.Status
}

// screen is the pane read before the pass stopped anything, or a fresh
// read for a pane the up-front read did not cover.
func (p *parkPass) screen(id string) string {
	if pane, ok := p.panes[id]; ok {
		return pane
	}
	pane, _ := p.runtime.driver.CapturePane(id)
	return pane
}

// inFlight is what a row can be in when park stops it and still have a turn
// going that the stop interrupted: working, starting up, or resting on a
// shell or monitor that would have woken it.
var inFlight = map[string]bool{
	status.Working:    true,
	status.Starting:   true,
	status.Background: true,
}

// hotSessions is the rows unpark brings back first: every row in flight,
// every row a child's report is still waiting to be typed into, and every
// session that tracks one of those, up to the root. A tracker goes in this
// first wave even when it was at rest, since the report its child sends up
// has to land in a live session for the fan-out to go on.
//
// Everything else at rest -- idle, finished, asking a person, stopped on a
// limit -- with nothing in flight under it is dormant, and comes back after.
// On 2026-11-07 a box carrying 233 agent sessions was parked for a reboot
// with 21 of them in flight: in the order the board grew those 21 were
// spread among the rest, and behind a one-at-a-time relaunch queue the last
// of them would have waited the best part of an hour.
//
// states is each live row's state as park read it; pending is
// PendingChildReports.
func hotSessions(sessions []store.Session, states map[string]string, pending map[string]bool) map[string]bool {
	byID := make(map[string]store.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	hot := make(map[string]bool)
	mark := func(id string) {
		// Stopping at a row already marked ends a tracking loop too.
		for id != "" && !hot[id] {
			hot[id] = true
			sess, ok := byID[id]
			if !ok {
				return
			}
			id = store.TrackerOf(sess)
		}
	}
	for _, sess := range sessions {
		if inFlight[states[sess.ID]] || pending[sess.ID] {
			mark(sess.ID)
		}
	}
	return hot
}

// parkHibernates is the live rows hibernate itself would take, by id: the
// ones park stops as a hibernation rather than parks, since unpark would
// bring them back only to sit idle until the next sweep, and a hibernated
// row wakes when a message arrives anyway. Hibernation is opt-in, so with
// hibernate_after unset it is none.
//
// It is decided for every row before any is stopped: hibernateBlocker asks
// whether the pane is up and reads the children's rows, and a parent asked
// after its children went would misread. Each row is judged by the stricter
// of its stored status and park's read of its screen, since no board may
// have been polling to move a stale row, and a stop loses whatever a
// misread hid.
func (s *Sessions) parkHibernates(runtime *runtime, sessions []store.Session, states map[string]string, callerID string) map[string]bool {
	eligible := make(map[string]bool)
	after := runtime.cfg.HibernateAfter.Duration
	if after <= 0 {
		return eligible
	}
	judged := slices.Clone(sessions)
	for i, sess := range judged {
		if state, ok := states[sess.ID]; ok && !atRest(state) && (atRest(sess.Status) || sess.Status == status.Dead) {
			judged[i].Status = state
		}
	}
	now := time.Now()
	procs := agentsession.NewProcs()
	for _, sess := range judged {
		if _, live := states[sess.ID]; !live || sess.ID == callerID {
			continue
		}
		if s.hibernateBlocker(runtime, sess, judged, after, now, procs) == "" {
			eligible[sess.ID] = true
		}
	}
	return eligible
}

func atRest(state string) bool {
	return state == status.Idle || state == status.Finished
}

func (s *Sessions) parkManaged(p *parkPass, sess store.Session) {
	pane := p.screen(sess.ID)
	if p.hibernate[sess.ID] && s.parkHibernate(p, sess, pane) {
		return
	}
	if !p.dryRun {
		if err := s.endSessionWith(p.runtime, sess, pane, store.EndParked); err != nil {
			p.fail(sess, err)
			return
		}
	}
	p.record(sess, pane)
}

// parkHibernate stops a row as hibernate would, with the screen park read
// up front, and keeps it out of every park set so unpark leaves it for its
// next message to wake. It reports false when the hibernation failed, and
// the caller parks the row instead: one that is neither would be lost to
// the reboot.
func (s *Sessions) parkHibernate(p *parkPass, sess store.Session, pane string) bool {
	if !p.dryRun {
		if err := s.hibernateStop(p.runtime, sess, pane); err != nil {
			p.result.Warnings = append(p.result.Warnings, fmt.Sprintf("%s (id %s): could not be hibernated, parked instead: %v", sess.Name, sess.ID, err))
			return false
		}
		sess.Status = status.Dead
	}
	p.result.Hibernated = append(p.result.Hibernated, p.runtime.sessionInfo(sess, p.dryRun, false))
	p.hibernated = append(p.hibernated, sess.ID)
	return true
}

// parkAdopted stops a pane the manager never started and keeps its row as
// a managed one. The pane is somebody else's, and ending it is what a
// reboot would do anyway; what the reboot would not do is remember the
// conversation, which is read here off the agent's own process while it
// is still running.
func (s *Sessions) parkAdopted(p *parkPass, sess store.Session) {
	pid := p.scan.PIDs[sess.ID]
	convID, cwd := s.conversationInPane(p, sess.Tool, pid, sess.Cwd)
	if convID != "" {
		sess.AgentSessionID = convID
	}
	sess.Cwd = cwd
	promoted := sess
	promoted.TmuxSocket, promoted.TmuxPaneID = "", ""
	pane := p.screen(sess.ID)
	if !p.dryRun {
		if pane != "" {
			if err := p.runtime.store.SetSnapshot(sess.ID, pane); err != nil {
				p.fail(sess, err)
				return
			}
		}
		// Recorded before the kill, as stopPane does.
		if err := p.runtime.store.RecordEnd(sess, store.EndParked); err != nil {
			p.fail(sess, err)
			return
		}
		if err := p.runtime.driver.KillAdopted(sess.ID); err != nil {
			p.fail(sess, errors.Join(err, p.runtime.store.ClearEnd(sess.ID)))
			return
		}
		p.runtime.driver.Release(sess.ID)
		if err := p.runtime.store.PromoteAdopted(sess.ID, cwd, convID); err != nil {
			p.fail(sess, err)
			return
		}
		if err := p.runtime.store.UpdateStatus(sess.ID, status.Dead); err != nil {
			p.fail(sess, err)
			return
		}
	}
	p.result.Promoted++
	p.record(promoted, pane)
}

// parkOrphan gives a gi_ session with no row one, when its process tree
// names a configured tool, and then stops it like any managed session. A
// pane whose agent cannot be told is left running and named: a row that
// relaunches the wrong program is worse than no row.
func (s *Sessions) parkOrphan(p *parkPass, id string) {
	pid := p.scan.PIDs[id]
	tool, ok := identifyTool(p.runtime.cfg.Tools, p.procs.Cmdlines(int32(pid)))
	if !ok {
		p.result.Orphans = append(p.result.Orphans, id)
		return
	}
	fallback, err := p.runtime.driver.PaneCurrentPath(id)
	if err != nil {
		fallback = ""
	}
	convID, cwd := s.conversationInPane(p, tool, pid, fallback)
	if cwd == "" {
		p.result.Orphans = append(p.result.Orphans, id)
		return
	}
	sess := store.Session{
		ID:             id,
		Name:           filepath.Base(cwd),
		NameSource:     store.SourceDerived,
		Tool:           tool,
		Cwd:            cwd,
		Status:         status.Idle,
		AgentSessionID: convID,
	}
	pane := p.screen(id)
	// No row tracks an orphan or is tracked by it, so only its own screen
	// can make it hot.
	if inFlight[p.state(sess, pane)] {
		p.hot[id] = true
	}
	if !p.dryRun {
		if err := p.runtime.store.CreateSession(sess); err != nil {
			p.fail(sess, err)
			return
		}
		if err := s.endSessionWith(p.runtime, sess, pane, store.EndParked); err != nil {
			p.fail(sess, err)
			return
		}
	}
	p.result.Recovered++
	p.record(sess, pane)
}

// conversationInPane reads the conversation the agent in a pane holds, and
// the directory it holds it in, off the agent's own process. Claude Code
// writes a per-process session file naming both; a process match is an
// identity. For pi and omp it is the newest session the CLI keeps for the
// pane's directory (convo.PiStore.ConversationInPane says why the process
// cannot tell).
// Other tools fall back to the pane's directory and no id, which
// reviveWarning then reports.
func (s *Sessions) conversationInPane(p *parkPass, tool string, pid int, fallbackCwd string) (convID, cwd string) {
	cwd = fallbackCwd
	if store, ok := convo.PiStoreFor(tool, p.runtime.cfg.Tools[tool].SessionStore); pid != 0 && ok {
		if id, convCwd, ok := store.ConversationInPane(fallbackCwd); ok {
			return id, convCwd
		}
		return "", cwd
	}
	if tool != "claude" || pid == 0 {
		return "", cwd
	}
	session, ok := convo.ClaudeSessionInTree(p.claude, p.procs.PIDs(int32(pid)))
	if !ok {
		return "", cwd
	}
	if session.Cwd != "" {
		cwd = session.Cwd
	}
	return session.SessionID, cwd
}

// identifyTool names the configured tool whose program runs in a process
// tree, by the program name alone: the pane may have been launched with
// any flags, and a shell block is never a candidate, since a shell is what
// every pane runs.
func identifyTool(tools map[string]config.Tool, cmdlines []string) (string, bool) {
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tool := tools[name]
		if tool.Shell || strings.TrimSpace(tool.Command) == "" {
			continue
		}
		program := filepath.Base(strings.Fields(tool.Command)[0])
		for _, line := range cmdlines {
			fields := strings.Fields(line)
			if len(fields) > 0 && filepath.Base(fields[0]) == program {
				return name, true
			}
		}
	}
	return "", false
}

// UnparkResult is what one unpark pass did to the board.
type UnparkResult struct {
	Revived []Session `json:"revived" jsonschema:"sessions relaunched on their old rows"`
	// Continued counts revives that had no conversation id and fell back to
	// the tool's revive command, which resumes the directory's most recent
	// conversation rather than the one the session held.
	Continued      int      `json:"continued" jsonschema:"revives that used the tool's continue command because no conversation id was captured"`
	Nudged         []string `json:"nudged,omitempty" jsonschema:"sessions that were mid-turn when parked and were told to continue on relaunch"`
	AlreadyRunning int      `json:"already_running" jsonschema:"parked sessions found running and dropped from the set"`
	Gone           int      `json:"gone" jsonschema:"parked sessions whose row was deleted or archived since, dropped from the set"`
	Errors         []string `json:"errors,omitempty" jsonschema:"sessions that could not be revived, kept in the set for a retry"`
	Warnings       []string `json:"warnings,omitempty" jsonschema:"sessions revived on the CLI's own login because their account's secret could not be read and no other account was available, and why"`
	Owed           int      `json:"owed" jsonschema:"sessions still in the parked set after this pass"`
}

// ParkedAt is when the last park that stopped anything ran; zero when none
// is recorded. A starting board compares it with the host's boot time.
func (s *Sessions) ParkedAt() (time.Time, error) {
	runtime, err := s.open()
	if err != nil {
		return time.Time{}, err
	}
	defer runtime.store.Close()
	return runtime.store.ParkedAt()
}

// Unpark relaunches every session Park recorded, each on the conversation
// it held: the ones with work in flight first, then the dormant ones, and
// within each the order the board grew in, so a session comes back before
// anything it spawned. Only a session stopped mid-turn is told to continue;
// the rest come back at their prompt with nothing sent, so a reboot spends
// no tokens on sessions that were doing nothing.
//
// Every relaunch waits its turn in the shared queue (see launchpace), which
// starts one at a time and widens the gap as the host's load rises, so a
// reboot's worth of CLIs never starts at once. With a couple of hundred
// sessions that takes the best part of an hour, so each one is dropped from
// the set as it comes back, and a pass that is stopped part way, or a send
// that brings one back sooner, leaves the set telling the truth.
//
// A session that could not be relaunched stays in the set so the next
// Unpark tries it again; one that is already running, deleted or archived
// is dropped, since there is nothing left to owe it.
func (s *Sessions) Unpark(sessionID string) (unparked UnparkResult, err error) {
	// The other half, and the more expensive one: every parked session is a
	// CLI relaunched and a conversation resumed.
	op := start("sessioncmd.unpark")
	defer func() { op.done(&err, tracing.Attr{Key: "revived", Value: len(unparked.Revived)}) }()
	runtime, err := s.open()
	if err != nil {
		return UnparkResult{}, err
	}
	defer runtime.store.Close()
	ids, err := runtime.store.Parked()
	if err != nil {
		return UnparkResult{}, err
	}
	interrupted, err := runtime.store.Interrupted()
	if err != nil {
		return UnparkResult{}, err
	}
	dormantIDs, err := runtime.store.Dormant()
	if err != nil {
		return UnparkResult{}, err
	}
	dormant := make(map[string]bool, len(dormantIDs))
	for _, id := range dormantIDs {
		dormant[id] = true
	}
	var result UnparkResult
	// drop takes one session out of every park set the moment it is settled,
	// so a pass the length of a reboot's trickle can stop at any point and
	// leave the set owing exactly what has not come back.
	drop := func(id string) error {
		one := []string{id}
		if err := runtime.store.RemoveParked(one); err != nil {
			return fmt.Errorf("drop %s from the parked set: %w", id, err)
		}
		if err := runtime.store.RemoveInterrupted(one); err != nil {
			return fmt.Errorf("drop %s from the interrupted set: %w", id, err)
		}
		if err := runtime.store.RemoveDormant(one); err != nil {
			return fmt.Errorf("drop %s from the dormant set: %w", id, err)
		}
		return nil
	}
	var rows []store.Session
	for _, id := range ids {
		sess, err := runtime.store.Get(id)
		if errors.Is(err, sql.ErrNoRows) {
			result.Gone++
			if err := drop(id); err != nil {
				return UnparkResult{}, err
			}
			continue
		}
		if err != nil {
			return UnparkResult{}, err
		}
		if sess.Archived {
			result.Gone++
			if err := drop(id); err != nil {
				return UnparkResult{}, err
			}
			continue
		}
		rows = append(rows, sess)
	}
	// The order the board grew in, which puts a session before anything it
	// spawned, rather than the order park happened to stop them in.
	sort.SliceStable(rows, func(a, b int) bool {
		return rows[a].CreatedAt.Before(rows[b].CreatedAt)
	})
	// Work in flight first, then the rest.
	sort.SliceStable(rows, func(a, b int) bool {
		return !dormant[rows[a].ID] && dormant[rows[b].ID]
	})
	for _, sess := range rows {
		if runtime.driver.Exists(sess.ID) {
			result.AlreadyRunning++
			if err := drop(sess.ID); err != nil {
				return result, err
			}
			continue
		}
		prompt := ""
		if slices.Contains(interrupted, sess.ID) {
			prompt = continuePrompt
		}
		slot, err := s.pace(runtime, sess.ID, true)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s (id %s): %v", sess.Name, sess.ID, err))
			continue
		}
		// The wait for a turn can be minutes on a busy box, and a send or a
		// second unpark may have brought the session back meanwhile; a
		// second launch would put two agents on one conversation.
		if runtime.driver.Exists(sess.ID) {
			slot.Cancel()
			result.AlreadyRunning++
			if err := drop(sess.ID); err != nil {
				return result, err
			}
			continue
		}
		var notes relaunchNotes
		tool, err := s.relaunchWarning(runtime, sess, prompt, slot, notes.add)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s (id %s): %v", sess.Name, sess.ID, err))
			continue
		}
		sess = notes.where(runtime, sess)
		warning := notes.String()
		if warning != "" {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s (id %s): %s", sess.Name, sess.ID, warning))
		}
		if prompt != "" {
			result.Nudged = append(result.Nudged, sess.ID)
		}
		if sess.AgentSessionID == "" && tool.ResumeByIDCommand != "" {
			result.Continued++
		}
		sess.Status = tool.DefaultStatus
		info := runtime.sessionInfo(sess, true, sess.ID == sessionID)
		info.AccountNote = warning
		result.Revived = append(result.Revived, info)
		if err := drop(sess.ID); err != nil {
			return result, err
		}
	}
	// Read back rather than counted: a send can bring a session back while
	// this pass waits for a slot.
	owed, err := runtime.store.Parked()
	if err != nil {
		return result, err
	}
	result.Owed = len(owed)
	return result, nil
}

// reviveWarning is what relaunch will refuse or degrade for a row, read
// before the pane goes so a park can say which sessions will not come back
// as they were.
func reviveWarning(runtime *runtime, sess store.Session) string {
	tool, known := runtime.cfg.Tools[sess.Tool]
	if !known {
		return "tool " + sess.Tool + " is no longer configured, so unpark cannot relaunch it"
	}
	if _, err := resolveTerminalDirectory(sess.Cwd); err != nil {
		return "working directory no longer exists: " + sess.Cwd
	}
	if sess.AgentSessionID == "" && tool.ResumeByIDCommand != "" {
		return "no conversation id captured, so unpark will use the tool's continue command"
	}
	if err := resumecheck.MissingTranscript(sess.Tool, tool, sess); err != nil {
		return err.Error()
	}
	return ""
}

// ownLoginNote is the note on a session relaunched on the CLI's own login
// because its account could not be used.
func ownLoginNote(why string) string {
	return why + "; relaunched on the CLI's own login, and its row keeps the account for the next relaunch"
}

// relaunchNote is one line on where a relaunch put a session other than
// where its row had it. ownLogin marks the launch running on the CLI's own
// login while the row keeps its account for the next relaunch to check.
type relaunchNote struct {
	text     string
	ownLogin bool
}

// relaunchNotes collects a relaunch's notes, in order.
type relaunchNotes []relaunchNote

func (n *relaunchNotes) add(note relaunchNote) { *n = append(*n, note) }

func (n relaunchNotes) String() string {
	texts := make([]string, 0, len(n))
	for _, note := range n {
		texts = append(texts, note.text)
	}
	return strings.Join(texts, "; ")
}

// where is sess as it now runs: the row as the relaunch saved it, any move
// off its provider or account included, with no account when the launch
// ran on the own login while the row kept one.
func (n relaunchNotes) where(runtime *runtime, sess store.Session) store.Session {
	if row, err := runtime.store.Get(sess.ID); err == nil {
		sess.Provider, sess.Account, sess.Model = row.Provider, row.Account, row.Model
	}
	if slices.ContainsFunc(n, func(note relaunchNote) bool { return note.ownLogin }) {
		sess.Account = ""
	}
	return sess
}

// continuePrompt is what an agent stopped mid-turn is told on relaunch.
// The conversation has the interrupted turn's context; the one word is
// what asks the agent to pick it back up.
const continuePrompt = "continue"

// endSession is the stop Kill and Park share: freeze the screen, end the
// pane, and leave the row dead with the conversation id revive needs.
func (s *Sessions) endSession(runtime *runtime, target store.Session, reason string) error {
	pane, _ := runtime.driver.CapturePane(target.ID)
	return s.endSessionWith(runtime, target, pane, reason)
}

// endSessionWith is endSession for a caller that already read the screen.
// reason is recorded against the agent it ends, so the next start can tell
// this end from a loss nobody chose.
func (s *Sessions) endSessionWith(runtime *runtime, target store.Session, pane, reason string) error {
	return s.endSessionBy(runtime, target, pane, reason, killFor(runtime, target.ID))
}

// killFor is how a session named by id dies.
func killFor(runtime *runtime, id string) func(string) error {
	if _, adopted := runtime.driver.AdoptedTarget(id); adopted {
		// Registered only by a command that named this session and
		// called reach, so a pane the manager did not start dies here
		// only when it was asked for by id.
		return runtime.driver.KillAdopted
	}
	return runtime.driver.Kill
}

// endSessionBy is endSessionWith for a caller that chooses the kill.
func (s *Sessions) endSessionBy(runtime *runtime, target store.Session, pane, reason string, kill func(string) error) error {
	if err := s.stopPane(runtime, target, pane, reason, kill); err != nil {
		return err
	}
	return runtime.store.UpdateStatus(target.ID, status.Dead)
}

// killSessionBy is endSessionBy for a kill, which also hands back the task
// claims the session held (see store.MarkKilled), and reports how many. A
// restart or a migration ends its pane with EndKilled too, but through
// endSessionBy: the work carries on, so its claims stay.
func (s *Sessions) killSessionBy(runtime *runtime, target store.Session, pane string, kill func(string) error) (int, error) {
	if err := s.stopPane(runtime, target, pane, store.EndKilled, kill); err != nil {
		return 0, err
	}
	return runtime.store.MarkKilled(target.ID)
}

// stopPane is what every end shares short of the status it leaves: the
// screen kept, the pane ended, the hook status file cleared and the end
// recorded.
func (s *Sessions) stopPane(runtime *runtime, target store.Session, pane, reason string, kill func(string) error) error {
	// Recorded before the kill: the board polls on its own, and a pass that
	// finds the pane gone before the mark tells the parent its child "is
	// gone" moments after the parent ended it (see the board's childRest).
	if err := runtime.store.RecordEnd(target, reason); err != nil {
		return err
	}
	if runtime.driver.Exists(target.ID) {
		if pane != "" {
			if err := runtime.store.SetSnapshot(target.ID, pane); err != nil {
				return errors.Join(err, runtime.store.ClearEnd(target.ID))
			}
		}
		if err := kill(target.ID); err != nil {
			return errors.Join(err, runtime.store.ClearEnd(target.ID))
		}
	}
	// The agent dies without running its session-end hook, so a leftover
	// status file would otherwise decide what a revived session reads as.
	return hooks.NewManager(s.configDir).Remove(target.ID)
}

func (s *Sessions) restart(runtime *runtime, target store.Session, slot launchpace.Slot) (config.Tool, error) {
	return s.restartWithAccount(runtime, target, slot, nil)
}

// restartWithAccount ends a running session and relaunches its conversation
// with fresh settings or on an explicitly requested account.
//
// The launch is stamped before the kill. Between the two the row reads dead
// with no pane, which is exactly what the child sweep files away: a child
// whose report reached its spawner since its last launch is archived on
// sight, and the relaunch then came up under an archived row that nothing
// polled (2026-10-09, a grant restart filed two seconds after it began).
// Stamping first makes the reports from the life being ended predate this
// launch, so the sweep sees a child that has not reported and leaves it be.
//
// slot is the relaunch queue's turn, taken (see pace) before anything was
// changed, so a session waiting for it went on running as it was.
func (s *Sessions) restartWithAccount(runtime *runtime, target store.Session, slot launchpace.Slot, account *string) (config.Tool, error) {
	now := time.Now()
	if err := runtime.store.SetAgentLaunchedAt(target.ID, now); err != nil {
		slot.Cancel()
		return config.Tool{}, err
	}
	reason := store.EndKilled
	if account != nil {
		reason = store.EndAccountSwitch
		target.AgentLaunchedAt = now
	}
	if err := s.endSession(runtime, target, reason); err != nil {
		slot.Cancel()
		return config.Tool{}, err
	}
	return s.relaunchOnAccount(runtime, target, "", slot, nil, account)
}

// errDirectoryGone is why a session whose working directory has been
// removed cannot be relaunched.
var errDirectoryGone = errors.New("working directory no longer exists")

// relaunchable refuses a restart that relaunch would refuse after the pane
// was already ended. relaunch checks the working directory, but a restart
// ends the pane first, so a session whose directory had been removed was
// left dead instead of restarted. Checking before anything is ended leaves
// it running as it was.
//
// Only a restart made for the session's own sake asks it: an account switch
// or a stale-sandbox restart. restart itself does not, because a revoked or
// expired grant is removed only by ending the process that holds it, and a
// session whose directory is gone must still lose the permission.
func relaunchable(target store.Session) error {
	if _, err := resolveTerminalDirectory(target.Cwd); err != nil {
		return fmt.Errorf("%w: %s; the session was left running as it was", errDirectoryGone, target.Cwd)
	}
	return nil
}

// restartAdopted is restart for a session adopted from outside the board.
// Its pane is gone once it ends, so it comes back as a board session on its
// own conversation, launched with its settings file -- which is the resume a
// sandbox or domain grant needed.
func (s *Sessions) restartAdopted(runtime *runtime, target store.Session, slot launchpace.Slot) (config.Tool, error) {
	if err := runtime.store.SetAgentLaunchedAt(target.ID, time.Now()); err != nil {
		slot.Cancel()
		return config.Tool{}, err
	}
	if err := s.endSession(runtime, target, store.EndKilled); err != nil {
		slot.Cancel()
		return config.Tool{}, err
	}
	runtime.driver.Release(target.ID)
	if err := runtime.store.PromoteAdopted(target.ID, target.Cwd, target.AgentSessionID); err != nil {
		slot.Cancel()
		return config.Tool{}, err
	}
	target.TmuxSocket, target.TmuxPaneID = "", ""
	return s.relaunch(runtime, target, "", slot)
}

// promoteDeadAdopted makes an adopted row whose pane is gone a managed one
// before relaunch puts it on gi_<id>. Left adopted, the create is refused;
// relaunched without the registry knowing, as the board once did, the row
// keeps pointing at the dead pane and stop reads it as having no process.
func promoteDeadAdopted(runtime *runtime, target store.Session) (store.Session, error) {
	if target.TmuxPaneID == "" {
		return target, nil
	}
	if err := runtime.reach(target); err != nil {
		return target, err
	}
	if runtime.driver.Exists(target.ID) {
		return target, fmt.Errorf("session %s is still running in its adopted pane %s", target.ID, target.TmuxPaneID)
	}
	runtime.driver.Release(target.ID)
	if err := runtime.store.PromoteAdopted(target.ID, target.Cwd, target.AgentSessionID); err != nil {
		return target, err
	}
	target.TmuxSocket, target.TmuxPaneID = "", ""
	return target, nil
}

// relaunch is the relaunch Revive and Unpark share: the dead row's tool,
// directory and conversation id decide the command, and the row comes back
// in the tool's default status with its finished alert re-armed. A prompt
// rides the command line the way a spawn's does, or is queued for the
// poller to type when the tool takes its prompt as input.
//
// slot is the relaunch queue's turn the caller took (see pace); a launch
// that fails gives it back.
func (s *Sessions) relaunch(runtime *runtime, target store.Session, prompt string, slot launchpace.Slot) (config.Tool, error) {
	return s.relaunchWarning(runtime, target, prompt, slot, nil)
}

// offUnusableAccount is target relaunching off an account Relaunch could not
// use (why, or failed, says why): on the default provider when one takes it,
// saved to the row, else on the CLI's own login for this launch only.
// failed, Relaunch's error, stands only when no provider takes the session.
func (s *Sessions) offUnusableAccount(runtime *runtime, tool config.Tool, target store.Session, why string, failed error, warn func(relaunchNote)) (store.Session, error) {
	from := accounts.Normalize(target.Account)
	moved, onProvider, err := accounts.OntoDefaultProvider(runtime.store, runtime.cfg, tool, target, extension.LaunchRelaunch)
	if err != nil {
		return target, err
	}
	if why == "" && failed != nil {
		why = failed.Error()
	}
	if onProvider {
		logging.Warn("relaunched off an unusable account onto the default provider", "session", target.ID, "account", from, "provider", moved.Provider, "why", why)
		if warn != nil {
			warn(relaunchNote{text: fmt.Sprintf("%s; relaunched on provider %s", why, moved.Provider)})
		}
		return moved, nil
	}
	if failed != nil {
		return target, failed
	}
	if warn != nil {
		warn(relaunchNote{text: ownLoginNote(why), ownLogin: true})
	}
	target.Account = ""
	return target, nil
}

// relaunchWarning is relaunch telling warn, when set, in one line each time
// the session came back somewhere other than its row had it: off a provider
// that no longer keeps it, or off an account whose credential cannot be had,
// onto the default provider or the CLI's own login.
func (s *Sessions) relaunchWarning(runtime *runtime, target store.Session, prompt string, slot launchpace.Slot, warn func(relaunchNote)) (config.Tool, error) {
	return s.relaunchOnAccount(runtime, target, prompt, slot, warn, nil)
}

func (s *Sessions) relaunchOnAccount(runtime *runtime, target store.Session, prompt string, slot launchpace.Slot, warn func(relaunchNote), requested *string) (tool config.Tool, err error) {
	defer func() {
		if err != nil {
			slot.Cancel()
		}
	}()
	tool, known := runtime.cfg.Tools[target.Tool]
	if !known {
		return config.Tool{}, fmt.Errorf("tool %s is no longer configured", target.Tool)
	}
	if _, err := resolveTerminalDirectory(target.Cwd); err != nil {
		return config.Tool{}, fmt.Errorf("working directory no longer exists: %s", target.Cwd)
	}
	// Before anything is launched or rewritten: a conversation whose
	// transcript was deleted cannot be resumed on any account or provider.
	if err := resumecheck.CheckTranscript(target.Tool, tool, target); err != nil {
		return config.Tool{}, err
	}
	if target, err = promoteDeadAdopted(runtime, target); err != nil {
		return config.Tool{}, err
	}
	// A session an earlier relaunch took off its provider goes back on it
	// once the provider keeps it again. An account switch is the operator
	// choosing where it runs, so it does not.
	if requested == nil {
		var back bool
		if target, back, err = accounts.BackOnProvider(runtime.store, runtime.cfg, tool, target, extension.LaunchRelaunch); err != nil {
			return config.Tool{}, err
		}
		if back {
			logging.Info("relaunched back on the provider it fell off", "session", target.ID, "provider", target.Provider)
		}
	}
	// A session whose provider no longer keeps it (the build's routing off,
	// its key unreadable, its endpoint down) comes back on an account
	// rather than failing every relaunch.
	if provider := target.Provider; provider != "" {
		if target, err = accounts.OffProvider(runtime.store, runtime.cfg, tool, target, extension.LaunchRelaunch); err != nil {
			return config.Tool{}, err
		}
		if target.Provider == "" && warn != nil {
			warn(relaunchNote{text: fmt.Sprintf("provider %s cannot take it now; relaunched on the account path", provider)})
		}
	}
	if requested == nil {
		// An account its CLI can no longer take (the config dropped its
		// account settings) gives way to where a new launch would go.
		if target, err = accounts.OffStaleAccount(runtime.store, runtime.cfg, tool, target, extension.LaunchRelaunch); err != nil {
			return config.Tool{}, err
		}
	}
	if requested != nil && target.Provider != "" {
		// An account switch takes the session off its provider.
		if target, err = accounts.OnAccount(runtime.store, runtime.cfg, tool, target, *requested); err != nil {
			return config.Tool{}, err
		}
	} else if requested != nil {
		target.Account = *requested
	} else {
		// An account whose credential can no longer be had is replaced by
		// the chooser's pick, so the session comes back rather than failing
		// every relaunch with the same error. A pick is written to the row.
		// With no pick it goes where a new launch would, the default
		// provider, written to the row too; with no provider either, to the
		// CLI's own login, which is not written: the row keeps its account,
		// so the next relaunch checks it again.
		why := ""
		account, err := accounts.Relaunch(tool, target.Account, accounts.Request{SessionID: target.ID, ToolName: target.Tool, Reason: extension.LaunchRelaunch, Warn: func(w string) { why = w }})
		if err != nil || (account == "" && accounts.Normalize(target.Account) != "") {
			if target, err = s.offUnusableAccount(runtime, tool, target, why, err, warn); err != nil {
				return config.Tool{}, err
			}
		} else if account != accounts.Normalize(target.Account) {
			if err := runtime.store.SetAccount(target.ID, account); err != nil {
				return config.Tool{}, err
			}
			target.Account = account
		}
	}
	revive, err := launch.ReviveCommand(target.Tool, tool, target.AgentSessionID, target.Model)
	if err != nil {
		return config.Tool{}, err
	}
	revive = launch.WithEffort(target.Tool, tool, revive, target.Effort)
	revive, err = launch.WithSkipPermissions(target.Tool, tool, revive, target.Cwd, target.SkipPermissions)
	if err != nil {
		return config.Tool{}, err
	}
	base := launch.WithPrompt(tool, revive, prompt)
	sessionHooks, err := sessionhooks.Current()
	if err != nil {
		return config.Tool{}, err
	}
	contributed, err := sessionhooks.Env(sessionHooks, target, extension.LaunchRelaunch, "", nil)
	if err != nil {
		return config.Tool{}, err
	}
	command, env, err := launch.EnvironmentWithProfile(hooks.NewManager(s.configDir), target.Tool, tool, base, target.ID, target.Model, target.Account, target.Provider, target.SkipPermissions, contributed, mcpProfile(target))
	if err != nil {
		return config.Tool{}, err
	}
	if err := runtime.createPane(target.ID, target.Cwd, command, env); err != nil {
		return config.Tool{}, err
	}
	_ = runtime.driver.SetLabel(target.ID, sessionLabel(target.Group, target.Name))
	if err := restoreRelaunched(runtime.store, target); err != nil {
		return config.Tool{}, err
	}
	// Keep an incomplete account switch's end marker current until its
	// replacement launch has succeeded.
	if requested == nil {
		if err := runtime.store.SetAgentLaunchedAt(target.ID, time.Now()); err != nil {
			return config.Tool{}, err
		}
	}
	if err := runtime.store.UpdateStatus(target.ID, tool.DefaultStatus); err != nil {
		return config.Tool{}, err
	}
	if err := runtime.store.SetAcked(target.ID, false); err != nil {
		return config.Tool{}, err
	}
	// Every way back from hibernation comes through here, so this is where
	// the row stops being one.
	if err := runtime.store.RemoveHibernated([]string{target.ID}); err != nil {
		return config.Tool{}, err
	}
	if prompt != "" && launch.TypesPrompt(tool, prompt) {
		if err := runtime.store.QueuePendingInput(target.ID, prompt); err != nil {
			return config.Tool{}, err
		}
	}
	now := time.Now()
	if requested != nil {
		if !runtime.driver.Exists(target.ID) {
			return config.Tool{}, fmt.Errorf("session %s did not stay running on the requested account", target.ID)
		}
		// The lease gate reads this account. Publish it with the completed
		// launch so a failed switch cannot look ready on the next pass.
		if err := runtime.store.SetAccountLaunch(target.ID, target.Account, now); err != nil {
			return config.Tool{}, err
		}
	}
	accounts.RecordLaunch(target.ID, target.Tool, target.Account)
	return tool, nil
}

// restoreRelaunched puts a relaunched row back on the active list. An
// archived row is one every sweep passes over, so an agent relaunched under
// it runs unseen: on 2026-10-12 six archived rows held live agents, two of
// them relaunched in the same second they were archived, one for six days.
func restoreRelaunched(st *store.Store, target store.Session) error {
	if !target.Archived {
		return nil
	}
	return st.SetArchived(target.ID, false)
}
