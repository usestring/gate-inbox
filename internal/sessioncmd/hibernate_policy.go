package sessioncmd

import (
	"cmp"
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

func NormalizeHibernateSensitivity(value string) string {
	switch value {
	case "low", "high", "off":
		return value
	default:
		return "balanced"
	}
}

func hibernateMemoryPolicy(sensitivity string) (bytesPerSession uint64, pressureAt float64) {
	switch sensitivity {
	case "low":
		return 1 << 29, 90
	case "high":
		return 2 << 30, 70
	default:
		return 1 << 30, 80
	}
}

// hibernateWarmCeiling is the memory use at which a speculative start stops,
// whatever the sensitivity. It is low's pressure threshold: past it even the
// most tolerant sweep is reclaiming.
const hibernateWarmCeiling = 90

// HibernateWarmAllowed is whether a speculative start may go ahead. The
// sensitivity's pressure threshold does not bound it: the sweep holds the
// handoffs a warm fills and stops other resting sessions in their place, so
// a warm above the threshold trades an idle agent for the one the operator
// reaches next. A Mac on high sits near 72% in normal use, and gating on
// high's 70% left the drain waiting on every cold start (2026-12-10). The
// caller bounds how many it starts, the relaunch queue paces them, and on
// macOS refuses them while the kernel reports memory pressure.
func HibernateWarmAllowed(sensitivity string, memory sysstat.Snapshot) bool {
	if sensitivity == "off" || !memory.MemOK || memory.MemTotal == 0 {
		return true
	}
	return memory.MemPercent < hibernateWarmCeiling
}

// hibernateApproachBand is how many points of memory use below the
// sensitivity's pressure threshold the session-count budget starts to apply.
const hibernateApproachBand = 10

// HibernateTrimStart is the memory use, in percent, from which the sweep
// for sensitivity may start stopping resting sessions to fit its budget. A
// board that never hibernates ("off") trims at no level; it answers low's,
// the most tolerant sweep's, so what keys off it stays clear of pressure.
func HibernateTrimStart(sensitivity string) float64 {
	if sensitivity == "off" {
		sensitivity = "low"
	}
	_, pressureAt := hibernateMemoryPolicy(NormalizeHibernateSensitivity(sensitivity))
	return pressureAt - hibernateApproachBand
}

func hibernateBudget(sensitivity string, memory sysstat.Snapshot, active int) int {
	if sensitivity == "off" || !memory.MemOK || memory.MemTotal == 0 {
		return active
	}
	perSession, pressureAt := hibernateMemoryPolicy(sensitivity)
	// The count only estimates demand, and real agents use far less than the
	// per-session allowance, so with memory well clear of the threshold the
	// count alone would stop every resting agent five minutes after it went
	// quiet while freeing memory nothing needs.
	if memory.MemPercent < pressureAt-hibernateApproachBand {
		return active
	}
	// Reserve half the machine for the OS and other applications; session count estimates demand.
	budget := max(1, int(memory.MemTotal/2/perSession))
	if memory.MemPercent >= pressureAt {
		budget = min(budget, max(0, active-max(1, active/4)))
	}
	return budget
}

// HibernateNeeded evaluates the cached board metrics without inspecting session processes.
func HibernateNeeded(sensitivity string, memory sysstat.Snapshot, active int) bool {
	return active > hibernateBudget(sensitivity, memory, active)
}

// HibernateSweepMax is the most sessions one adaptive sweep stops. Each stop
// ends an agent with its MCP servers and hooks, and ending a whole excess at
// once loads the host as hard as the pressure the sweep answers. The board
// sweeps again soon after a full batch while the pressure holds.
const HibernateSweepMax = 8

// HibernateHold is the sessions the board needs an adaptive sweep to leave
// running however long they have rested.
type HibernateHold struct {
	// Focused is the session the operator is in. Reading a pane gives the
	// agent no turn, so its status time stands still while they read, and
	// past the grace period the sweep would stop it under them.
	Focused string
	// Triage is the board's next triage handoffs. Triage starts each of them
	// ahead of the operator, so without the hold a pause longer than the
	// grace period would stop them again and leave the operator to reach
	// them cold, or have the warm pass start them over.
	Triage []string
}

const (
	focusHoldReason  = "the operator is in it"
	triageHoldReason = "it is among the operator's next triage handoffs"
)

// reason is why the hold keeps id running, or "" when it does not.
func (h HibernateHold) reason(id string) string {
	switch {
	case h.Focused != "" && id == h.Focused:
		return focusHoldReason
	case slices.Contains(h.Triage, id):
		return triageHoldReason
	}
	return ""
}

// HibernateAdaptive stops the sessions resting longest until the live count
// is back within the memory budget, at most a batch at a time. A session on
// hold does not count toward the excess, so the sweep stops the next one in
// its place.
func (s *Sessions) HibernateAdaptive(sensitivity string, memory sysstat.Snapshot, hold HibernateHold, dryRun bool) (result HibernateResult, err error) {
	defer start("sessioncmd.hibernate_adaptive").done(&err)
	result.DryRun = dryRun
	if NormalizeHibernateSensitivity(sensitivity) == "off" || !memory.MemOK {
		return result, nil
	}
	runtime, err := s.open()
	if err != nil {
		return result, err
	}
	defer runtime.store.Close()
	rows, err := runtime.store.ListSessions(false)
	if err != nil {
		return result, err
	}
	var live []store.Session
	for _, sess := range rows {
		if !sess.Archived && !runtime.cfg.Tools[sess.Tool].Shell && runtime.driver.Exists(sess.ID) {
			live = append(live, sess)
		}
	}
	remaining := min(len(live)-hibernateBudget(sensitivity, memory, len(live)), HibernateSweepMax)
	slices.SortFunc(live, func(a, b store.Session) int {
		return cmp.Or(a.LastStatusAt.Compare(b.LastStatusAt), cmp.Compare(a.ID, b.ID))
	})
	now := time.Now()
	procs := agentsession.NewProcs()
	for _, sess := range live {
		if remaining <= 0 {
			break
		}
		if reason := hold.reason(sess.ID); reason != "" {
			result.Held = append(result.Held, sess.ID+": "+reason)
			continue
		}
		// A short grace period prevents a newly idle or just-woken session from churning.
		if reason := s.hibernateBlocker(runtime, sess, rows, 5*time.Minute, now, procs); reason != "" {
			result.Held = append(result.Held, sess.ID+": "+reason)
			continue
		}
		before := len(result.Hibernated)
		s.hibernateOne(runtime, sess, &result)
		if len(result.Hibernated) > before {
			remaining--
		}
	}
	return result, nil
}
