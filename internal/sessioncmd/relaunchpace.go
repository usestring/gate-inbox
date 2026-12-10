package sessioncmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// pace takes target's turn in the relaunch queue every relaunch goes
// through (see launchpace), before anything is ended: a session waiting its
// turn keeps running where it is. wait blocks until the turn comes; without
// it a busy queue is refused with launchpace.ErrBusy, for a sweep that will
// look again on its next pass.
func (s *Sessions) pace(runtime *runtime, id string, wait bool) (launchpace.Slot, error) {
	return s.paceAs(runtime, id, pacing{wait: wait})
}

// pacing is how a relaunch takes its turn: wait blocks for it, and ahead,
// for one that does not wait, goes ahead of routine relaunches.
type pacing struct {
	wait, ahead bool
}

func (s *Sessions) paceAs(runtime *runtime, id string, how pacing) (launchpace.Slot, error) {
	p := s.pacer(runtime)
	if how.wait {
		return p.Wait(context.Background(), id)
	}
	try := p.Try
	if how.ahead {
		try = p.TryAhead
	}
	slot, after, err := try(id)
	if err != nil {
		return launchpace.Slot{}, fmt.Errorf("%w (next look in %s)", err, after.Round(time.Second))
	}
	return slot, nil
}

func (s *Sessions) pacer(runtime *runtime) *launchpace.Pacer {
	if s.newPacer != nil {
		return s.newPacer(runtime)
	}
	return launchpace.FromConfig(s.configDir, runtime.cfg.Relaunch, runtime.relaunchRested, runtime.memoryGuardOn())
}

// memoryGuardOn reads the Experimental toggle on every relaunch, so turning
// it off takes effect without restarting the MCP server.
func (r *runtime) memoryGuardOn() bool {
	value, err := r.store.Setting(store.MemoryGuardSetting)
	return err == nil && value == "on"
}

// relaunchRested is RelaunchRested on the runtime's store, tmux and config.
func (r *runtime) relaunchRested(id string, since time.Time) bool {
	return RelaunchRested(r.store, r.driver, r.cfg)(id, since)
}

// RelaunchRested says whether the session launched at since has come to
// rest at its prompt, read off its live pane. The row cannot say: a
// relaunch writes the tool's resting status before the CLI has drawn
// anything, and only the board's poll moves it after that. A row that is
// gone, dead or filed away, or a pane that has gone, has nothing left to
// wait for. The board asks it too, so every process reading the shared
// queue lets a launch go at the same moment.
func RelaunchRested(st *store.Store, driver *tmux.Driver, cfg config.Config) launchpace.Settled {
	return func(id string, since time.Time) bool {
		sess, err := st.Get(id)
		if err != nil || sess.Archived || sess.Status == status.Dead {
			return true
		}
		if sess.AgentLaunchedAt.Before(since) {
			return false
		}
		if !driver.Exists(id) {
			return true
		}
		pane, err := driver.CapturePane(id)
		clean := ansi.Strip(pane)
		if err != nil || strings.TrimSpace(clean) == "" {
			return false
		}
		engine, err := status.NewEngine(cfg)
		if err != nil {
			return false
		}
		if cfg.Tools[sess.Tool].ActivityCutoff != "" {
			if _, drawn := engine.ActivityRegion(sess.Tool, clean); !drawn {
				return false
			}
		}
		state, _ := engine.Match(sess.Tool, clean)
		return state != status.Working && state != status.Starting
	}
}
