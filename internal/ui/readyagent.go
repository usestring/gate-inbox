package ui

import (
	"errors"
	"os"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// errReadyRefused is a launch through a ready agent turned back before it
// filed anything: the agent is not the one this launch would start, or its
// pane could not be taken. The caller ends the agent and launches cold.
var errReadyRefused = errors.New("the ready agent does not fit this launch")

// claimReadyAgent claims the ready agent for tool's CLI, when ready agents
// are on and one is waiting. The caller owns it from here: it either takes
// it (launchReady) or ends it.
func (m *Model) claimReadyAgent(tool config.Tool) (readyagent.Record, bool) {
	kind := readyagent.ToolKind(tool)
	if kind == "" || m.hooks == nil || m.tmux == nil || !readyagent.Enabled(m.cfg, m.store.ReadyAgentChoice()) {
		return readyagent.Record{}, false
	}
	return readyagent.Claim(m.hooks.ConfigDir(), kind, time.Now())
}

// readyLaunch is what spawnSessionWith hands launchReady beyond the claim.
type readyLaunch struct {
	toolName, model, account, provider, prompt string
	autoNamed                                  bool
	form                                       map[string]string
	// row is the session row for a plan, as a cold launch files it.
	row func(plan launch.Plan) store.Session
}

// launchReady launches the session through rec's pane when it is exactly the
// agent this launch would start, and reports whether it did. Otherwise, or
// when anything on the way fails, rec's agent is ended and false comes back
// with no error, for the caller to launch cold. An error is one a cold launch
// would meet too, such as an extension refusing the spawn.
func (m *Model) launchReady(rec readyagent.Record, tool config.Tool, in readyLaunch) (bool, error) {
	taken := false
	defer func() {
		if !taken {
			readyagent.Discard(m.hooks, m.tmux, rec)
		}
		readyagent.Done(rec)
	}()
	if in.provider != "" || !rec.Fresh(time.Now()) || rec.Spec.Tool != in.toolName {
		return false, nil
	}
	tool = readyagent.Prepared(tool)
	plan, err := launch.AssembleAs(in.toolName, tool, in.prompt, "", in.autoNamed, in.model, in.account, rec.AgentSessionID)
	if err != nil {
		return false, nil
	}
	sess := in.row(plan)
	sess.ID = rec.ID
	// The agent started with the ready pane, before this row: capture and
	// revive look for its conversation from then (Session.LaunchTime).
	sess.AgentLaunchedAt = rec.CreatedAt
	err = m.launchSession(sess, tool, plan.Command, in.form, &rec)
	switch {
	// A launch can fail after the pane became the session, as on its label:
	// the session is then live and its files are its own.
	case err == nil || m.tmux.Exists(rec.ID):
		taken = true
		return true, err
	case errors.Is(err, errReadyRefused):
		logging.Info("ready agent not taken; launching cold", "session", rec.ID, "reason", err.Error())
		return false, nil
	default:
		return false, err
	}
}

// readyMatches reports whether launching sess would start exactly rec's
// agent: the plan composed for it now, through the same steps the warmer
// took, fingerprints the same, and its pane is still up.
func (m *Model) readyMatches(rec readyagent.Record, sess store.Session, tool config.Tool, baseCommand string, contributed map[string]string) bool {
	return readyMatch(m.cfg, m.hooks, m.store, m.tmux, rec, sess, tool, baseCommand, contributed)
}

// readyMatch is readyMatches on the board's shared pieces, for a launch run
// off the event loop (instantSpawnRun).
func readyMatch(cfg config.Config, manager *hooks.Manager, st *store.Store, driver *tmux.Driver, rec readyagent.Record, sess store.Session, tool config.Tool, baseCommand string, contributed map[string]string) bool {
	spec := readyagent.Spec{
		Kind:    rec.Spec.Kind,
		Tool:    sess.Tool,
		Dir:     sess.Cwd,
		Model:   sess.Model,
		Effort:  sess.Effort,
		Account: sess.Account,
		Skip:    sess.SkipPermissions,
	}
	if spec != rec.Spec || sess.ID != rec.ID || sess.MigrationID != "" {
		return false
	}
	command, env, err := readyagent.Preview(manager, sess.Tool, tool, baseCommand, spec, sess.ID, contributed)
	if err != nil {
		return false
	}
	settings, err := st.LaunchSettings()
	if err != nil {
		return false
	}
	home, _ := os.UserHomeDir()
	context := readyagent.Context(spec, readyagent.ContextInputs{
		Config: cfg, ConfigDir: manager.ConfigDir(), Settings: settings,
		CLI: readyagent.CLIOf(command), Home: home, Now: time.Now(),
		Env: readyagent.ConfigEnv(command, env),
	})
	if readyagent.Fingerprint(sess.Tool, tool, spec, command, env, context) != rec.Fingerprint {
		return false
	}
	return readyagent.Alive(manager, driver, rec.ID)
}

// touchReadyDemand records a launch from the New Session card of a CLI a ready agent can
// be kept for, so the next one is started for the same spec, and wakes the
// warmer to start it.
func (m *Model) touchReadyDemand(tool config.Tool, sess store.Session) {
	kind := readyagent.ToolKind(tool)
	if kind == "" || sess.Provider != "" || m.hooks == nil {
		return
	}
	spec := readyagent.Spec{
		Kind: kind, Tool: sess.Tool, Dir: sess.Cwd, Model: sess.Model,
		Effort: sess.Effort, Account: sess.Account, Skip: sess.SkipPermissions,
	}
	if err := readyagent.TouchDemand(m.hooks.ConfigDir(), spec); err != nil {
		logging.Warn("could not record demand for a ready agent", logging.Err(err))
		return
	}
	readyagent.Poke()
}
