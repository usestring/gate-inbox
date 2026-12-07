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

// HibernateWakeSlots estimates how many speculative starts fit below the
// memory threshold. The sweep's live-session estimate cannot tell how much
// memory the agents already running are actually using.
func HibernateWakeSlots(sensitivity string, memory sysstat.Snapshot, limit int) int {
	if sensitivity == "off" || !memory.MemOK || memory.MemTotal == 0 {
		return limit
	}
	perSession, pressureAt := hibernateMemoryPolicy(sensitivity)
	available := float64(memory.MemTotal) * max(0, pressureAt-memory.MemPercent) / 100
	return min(limit, int(available/float64(perSession)))
}

// hibernateApproachBand is how many points of memory use below the
// sensitivity's pressure threshold the session-count budget starts to apply.
const hibernateApproachBand = 10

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

func (s *Sessions) HibernateAdaptive(sensitivity string, memory sysstat.Snapshot, dryRun bool) (result HibernateResult, err error) {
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
