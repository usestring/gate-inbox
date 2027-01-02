package app

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// readyTick is how often the warmer looks again without being woken. It
// is short enough that memory turning tight ends a ready agent within
// seconds of the board's own reading.
const readyTick = 10 * time.Second

// readyCooldown is how long a CLI whose ready agent failed to start is left
// before the warmer tries it again.
const readyCooldown = 5 * time.Minute

var (
	errNotReadyTool   = errors.New("the last launch's tool is gone or no longer one a ready agent can be kept for")
	errSettingsUnread = errors.New("the board's settings could not be read")
)

// startReadyAgents ends the ready agents a board before this one left, then
// keeps one Claude Code and one Codex agent ready while the gates allow
// (readyWarmer.tick), until the returned stop is called, which ends them.
// cfg is the configuration the board's model launches with, so both compose
// from the same value.
func startReadyAgents(dir string, cfg config.Config, st *store.Store, driver *tmux.Driver) func() {
	manager := hooks.NewManager(dir)
	if err := readyagent.Cleanup(manager, driver, time.Now()); err != nil {
		logging.Warn("could not end the ready agents an earlier board left", logging.Err(err))
	}
	w := &readyWarmer{
		cfg:         cfg,
		manager:     manager,
		panes:       driver,
		choice:      st.ReadyAgentChoice,
		overlap:     func() bool { return !st.LaunchOverlapSince().IsZero() },
		settings:    st.LaunchSettings,
		sensitivity: func() string { return hibernateSensitivity(cfg, st.Setting) },
		paneSize:    st.PaneSize,
		memory:      readMemory,
		spare:       spareCPU,
		now:         time.Now,
		cooldown:    map[string]time.Time{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.run(ctx)
	}()
	return func() {
		cancel()
		<-done
		if err := readyagent.Cleanup(manager, driver, time.Now()); err != nil {
			logging.Warn("could not end the ready agents as the board closed", logging.Err(err))
		}
	}
}

type readyWarmer struct {
	cfg      config.Config
	manager  *hooks.Manager
	panes    readyagent.Panes
	choice   func() string
	overlap  func() bool
	settings func() (map[string]string, error)
	paneSize func() (int, int, error)
	memory   func() readyagent.Memory
	spare    func() bool
	now      func() time.Time
	// start is readyagent.Start, replaced in tests.
	start func(*hooks.Manager, readyagent.Panes, readyagent.Plan, int, int) error
	// sensitivity is hibernation's effective sensitivity, which sets where
	// the sweep starts trimming and so the memory limit.
	sensitivity func() string
	cooldown    map[string]time.Time
}

func (w *readyWarmer) run(ctx context.Context) {
	ticker := time.NewTicker(readyTick)
	defer ticker.Stop()
	for {
		w.tick()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-readyagent.Woken():
		}
	}
}

// tick keeps, for each CLI, at most one ready agent, and only while every
// gate holds: ready agents are on, memory use is under the limit (and, on
// macOS, the kernel reports no pressure), the CLI was launched from the
// form within readyagent.DemandWindow, and the CPU is spare when one is
// started. A ready agent that no longer fits -- past its TTL, its pane gone,
// the spec or its files changed, or any gate closed -- is ended at once.
func (w *readyWarmer) tick() {
	now := w.now()
	configDir := w.manager.ConfigDir()
	readyagent.SweepStray(w.manager, w.panes, now)
	enabled := readyagent.Enabled(w.cfg, w.choice())
	limit := readyagent.MemoryLimit(w.cfg.ReadyAgent.MemoryLimit, sessioncmd.HibernateTrimStart(w.sensitivity()))
	memoryOK := readyagent.MemoryAllows(w.memory(), limit)
	for _, kind := range []string{readyagent.ToolClaude, readyagent.ToolCodex} {
		spec, wanted := readyagent.Demand(configDir, kind, now)
		rec, have := readyagent.Peek(configDir, kind)
		if have {
			reason := w.retireReason(rec, spec, wanted, enabled, memoryOK, now)
			if reason == "" {
				continue
			}
			if readyagent.Retire(w.manager, w.panes, rec, now) {
				logging.Info("ended a ready agent", "tool", rec.Spec.Tool, "session", rec.ID, "reason", reason)
			}
			if reason == reasonNotRunning {
				// WHY: a CLI that exits as it starts would otherwise be restarted every tick.
				w.cooldown[kind] = now.Add(readyCooldown)
			}
		}
		if !enabled || !memoryOK || !wanted || now.Before(w.cooldown[kind]) || !w.spare() {
			continue
		}
		if err := w.warm(spec, now); err != nil {
			logging.Info("could not start a ready agent; trying again later", "tool", spec.Tool, logging.Err(err))
			w.cooldown[kind] = now.Add(readyCooldown)
		}
	}
}

// hibernateSensitivity is the sensitivity the board's hibernation sweep
// uses: the stored Settings choice, else the config's. An unreadable
// choice is taken as the strictest, so ready agents go before the sweep
// could trim a real session.
func hibernateSensitivity(cfg config.Config, setting func(string) (string, error)) string {
	value, err := setting(hibernateSensitivitySetting)
	if err != nil {
		return "high"
	}
	if value == "" {
		value = cfg.HibernateSensitivity
	}
	return sessioncmd.NormalizeHibernateSensitivity(value)
}

// hibernateSensitivitySetting is the Settings key the sweep reads.
const hibernateSensitivitySetting = "hibernate_sensitivity"

// reasonNotRunning is why a ready agent whose CLI exited is retired.
const reasonNotRunning = "its agent is not running"

func (w *readyWarmer) retireReason(rec readyagent.Record, spec readyagent.Spec, wanted, enabled, memoryOK bool, now time.Time) string {
	switch {
	case !enabled:
		return "turned off"
	case !memoryOK:
		return "memory is not spare"
	case !wanted:
		return "not launched recently"
	case !rec.Fresh(now):
		return "unclaimed past its life"
	case spec != rec.Spec:
		return "the last launch asked for another"
	case !readyagent.Alive(w.manager, w.panes, rec.ID):
		return reasonNotRunning
	}
	in, ok := w.contextInputs(now)
	if !ok {
		return errSettingsUnread.Error()
	}
	in.CLI = rec.CLI
	in.Env = rec.ConfigEnv
	if in.Env == nil {
		in.Env = map[string]string{}
	}
	if readyagent.Context(rec.Spec, in) != rec.Context {
		return "what it started from changed"
	}
	return ""
}

// warm starts a ready agent for spec under ids reserved for it.
func (w *readyWarmer) warm(spec readyagent.Spec, now time.Time) error {
	tool, ok := readyagent.LaunchTool(w.cfg, spec.Tool, w.overlap())
	if !ok || readyagent.ToolKind(tool) != spec.Kind {
		return errNotReadyTool
	}
	in, ok := w.contextInputs(now)
	if !ok {
		return errSettingsUnread
	}
	id := readyagent.NewID()
	agentSessionID := ""
	if tool.SessionIDFlag != "" {
		agentSessionID = uuid.NewString()
	}
	plan, err := readyagent.Compose(w.manager, spec.Tool, tool, spec, readyagent.Contributed(spec, id, agentSessionID), in, id, agentSessionID)
	if err != nil {
		return err
	}
	width, height, err := w.paneSize()
	if err != nil {
		width, height = 0, 0
	}
	start := w.start
	if start == nil {
		start = readyagent.Start
	}
	if err := start(w.manager, w.panes, plan, width, height); err != nil {
		return err
	}
	logging.Info("started a ready agent", "tool", spec.Tool, "session", id)
	return nil
}

func (w *readyWarmer) contextInputs(now time.Time) (readyagent.ContextInputs, bool) {
	settings, err := w.settings()
	if err != nil {
		return readyagent.ContextInputs{}, false
	}
	home, _ := os.UserHomeDir()
	return readyagent.ContextInputs{
		Config: w.cfg, ConfigDir: w.manager.ConfigDir(), Settings: settings, Home: home, Now: now,
	}, true
}

// readMemory is the board's memory reading, as hibernation reads it, with
// the kernel's pressure signal on macOS.
func readMemory() readyagent.Memory {
	snap := sysstat.SampleMemory()
	return readyagent.Memory{
		Percent:  snap.MemPercent,
		OK:       snap.MemOK && snap.MemTotal > 0,
		Pressure: launchpace.MemoryPressure(),
	}
}
