package sessioncmd

import (
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

// RemoteSpawn is what placing a create_session on a worker needs from this
// board: the calling session, the CLI its child would run, how busy this
// machine is, and whether anything keeps the child here regardless.
type RemoteSpawn struct {
	CallerName string
	// CallerDirectory is where the caller works now, the directory a child
	// with none named would start in here.
	CallerDirectory string
	Tool            string
	// Provider and Model are the caller's, which a spawn naming no
	// provider, model or account would inherit here (inheritedLaunch): a
	// provider profile, never None, and its bare model. A worker that
	// offers the provider for Tool is sent both, so the child runs there
	// where it would have run here.
	Provider, Model string
	// Local, when set, is why the child must start on this board.
	Local      string
	LiveAgents int
	// LiveKnown is false when this board's sessions could not all be
	// counted, so LiveAgents may be low.
	LiveKnown  bool
	CPUPercent float64
	CPUKnown   bool
}

// PlanRemoteSpawn reads what a worker launch for callerID's spawn would
// need. It launches nothing and records nothing.
func (s *Sessions) PlanRemoteSpawn(callerID string, opts CreateSessionOptions) (RemoteSpawn, error) {
	runtime, err := s.open()
	if err != nil {
		return RemoteSpawn{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(callerID)
	if err != nil {
		return RemoteSpawn{}, err
	}
	plan := RemoteSpawn{
		CallerName:      caller.Name,
		CallerDirectory: runtime.sessionInfo(caller, runtime.driver.Exists(caller.ID), true).Directory,
		Tool:            strings.TrimSpace(opts.Tool),
	}
	if plan.Tool == "" {
		plan.Tool = caller.Tool
	}
	switch {
	case runtime.cfg.Tools[caller.Tool].Shell:
		plan.Local = "a terminal's spawn"
	case runtime.cfg.Tools[plan.Tool].Shell:
		plan.Local = "a terminal"
	case opts.TrackUsageAs == nil && caller.TrackUsageAs != "":
		// A worker's launch request carries no workload, and a worker on an
		// older build would not know one, so a child that inherits this
		// session's stays here rather than run untracked there.
		plan.Local = "its usage is tracked"
	}
	if tool, ok := runtime.cfg.Tools[plan.Tool]; ok && strings.TrimSpace(opts.Provider) == "" &&
		strings.TrimSpace(opts.Model) == "" && strings.TrimSpace(opts.Account) == "" {
		// The new session has no id yet, so a keeper is asked as for a
		// preview.
		if provider, model := inheritedLaunch(runtime.cfg, caller, plan.Tool, tool, ""); provider != providers.None {
			plan.Provider, plan.Model = provider, model
		}
	}
	// A launch this board's gate asks about is still placed: the caller
	// confirms it here with ConfirmRemoteLaunch before the worker starts it.
	plan.LiveAgents, plan.LiveKnown = runtime.liveAgents()
	plan.CPUPercent, plan.CPUKnown = cpuPercent()
	return plan, nil
}

// ConfirmRemoteLaunch puts callerID's launch to this board's launch gate,
// the way a spawn here would be, before a worker starts it. The worker asks
// nothing, so this is the only question the user gets. release hands back
// what the confirmation spent, for a launch the worker then refused.
func (s *Sessions) ConfirmRemoteLaunch(callerID string, opts CreateSessionOptions) (release func(), err error) {
	none := func() {}
	runtime, err := s.open()
	if err != nil {
		return none, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(callerID)
	if err != nil {
		return none, err
	}
	id, err := s.spendLaunch(runtime, caller, opts, time.Now())
	if err != nil || id == 0 {
		return none, err
	}
	return func() {
		runtime, err := s.open()
		if err != nil {
			logging.Warn("launch approval not released", "answer", id, logging.Err(err))
			return
		}
		defer runtime.store.Close()
		s.releaseAnswer(runtime, id)()
	}, nil
}

// liveAgents counts this board's sessions with a running pane. ok is false
// when the list was cut short and the count would be low.
func (r *runtime) liveAgents() (live int, ok bool) {
	list, err := r.list("", ListOptions{Limit: MaxSessionLimit})
	if err != nil || list.Truncated {
		return 0, false
	}
	for _, session := range list.Sessions {
		if session.Running {
			live++
		}
	}
	return live, true
}

// cpuPercent is this machine's CPU load. A fresh process needs two readings
// to measure current load, so this takes a quarter of a second.
func cpuPercent() (float64, bool) {
	percents, err := cpu.Percent(250*time.Millisecond, false)
	if err != nil || len(percents) == 0 {
		return 0, false
	}
	return percents[0], true
}

// RecordRemoteChild files a session a worker launched for callerID, so its
// later reads, messages and waits go to that worker.
func (s *Sessions) RecordRemoteChild(child store.RemoteChild) error {
	runtime, err := s.open()
	if err != nil {
		return err
	}
	defer runtime.store.Close()
	return runtime.store.RecordRemoteChild(child)
}

// SettleRemoteChild notes when child was first seen finished or dead, or
// clears that for a child that moved again (at zero).
func (s *Sessions) SettleRemoteChild(child store.RemoteChild, at time.Time) error {
	runtime, err := s.open()
	if err != nil {
		return err
	}
	defer runtime.store.Close()
	return runtime.store.SettleRemoteChild(child, at)
}

// RemoteChildren is every session a worker launched for callerID, oldest
// first.
func (s *Sessions) RemoteChildren(callerID string) ([]store.RemoteChild, error) {
	runtime, err := s.open()
	if err != nil {
		return nil, err
	}
	defer runtime.store.Close()
	return runtime.store.RemoteChildrenOf(callerID)
}

// WaitStates is wait_for_session's until, checked and defaulted the way a
// wait on this board's sessions reads it.
func WaitStates(until []string) ([]string, error) { return normalizeWaitStates(until) }

// WaitTimeout is wait_for_session's timeout, checked and defaulted.
func WaitTimeout(timeout time.Duration) (time.Duration, error) { return normalizeWaitTimeout(timeout) }
