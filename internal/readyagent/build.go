package readyagent

import (
	"errors"
	"os"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// LaunchTool is toolName's configuration as the new-session form launches
// it (overlap is the launch-overlap experiment's state), Prepared. The form
// builds the same value step by step; the fingerprint carries the result,
// so any drift between the two refuses the claim rather than passing.
func LaunchTool(cfg config.Config, toolName string, overlap bool) (config.Tool, bool) {
	tool, ok := cfg.Tools[toolName]
	if !ok {
		return config.Tool{}, false
	}
	tool = launch.WithLaunchOverlap(tool, overlap)
	tool = cfg.Naming.LaunchTool(tool)
	return Prepared(tool), true
}

// Contributed is the environment a launch of spec under id carries beyond
// the board's own, as the form's launch builds it: the extensions' answer
// (sessionhooks.Env) for the row the form would file, less what only the
// operator's launch carries (name, group, prompt), with the core's usage
// tracking withheld, as it is for every launch from the form. An extension
// that answers differently for those fields makes the claim's fingerprint
// differ, and that launch starts cold.
func Contributed(spec Spec, id, agentSessionID string) map[string]string {
	sess := store.Session{
		ID: id, Tool: spec.Tool, Cwd: spec.Dir, Model: spec.Model, Effort: spec.Effort,
		Account: spec.Account, SkipPermissions: spec.Skip, Status: status.Starting,
		AgentSessionID: agentSessionID,
	}
	contributed := sessionhooks.Tracking(sess)
	hooks, err := sessionhooks.Current()
	if err != nil {
		return contributed
	}
	if env, err := sessionhooks.Env(hooks, sess, extension.LaunchSpawn, "", nil); err == nil {
		contributed = env
	}
	return contributed
}

// Plan is a ready agent composed for a spec: the record it will be kept
// under, and the base command its launch and a claim both start from.
type Plan struct {
	Record      Record
	Tool        config.Tool
	BaseCommand string
	Contributed map[string]string
}

// Compose plans a ready agent for spec under a new session id, with the
// extensions' environment contributed for it (sessionhooks.Env). Nothing
// is written: Start does that.
func Compose(manager *hooks.Manager, toolName string, tool config.Tool, spec Spec, contributed map[string]string, in ContextInputs, id, agentSessionID string) (Plan, error) {
	plan, err := launch.AssembleAs(toolName, tool, "", "", false, spec.Model, spec.Account, agentSessionID)
	if err != nil {
		return Plan{}, err
	}
	composed, err := Preview(manager, toolName, tool, plan.Command, spec, id, contributed)
	if err != nil {
		return Plan{}, err
	}
	command, env := composed.Command, composed.Env
	in.CLI = composed.CLI
	in.Env = composed.ConfigEnv
	context := Context(spec, in)
	if context == Unchecked {
		return Plan{}, ErrUnchecked
	}
	return Plan{
		Record: Record{
			ID:             id,
			AgentSessionID: plan.AgentSessionID,
			Spec:           spec,
			Fingerprint:    Fingerprint(toolName, tool, spec, command, env, context),
			Context:        context,
			CLI:            in.CLI,
			ConfigEnv:      in.Env,
			CreatedAt:      in.Now,
		},
		Tool:        tool,
		BaseCommand: plan.Command,
		Contributed: contributed,
	}, nil
}

// Panes is the part of the tmux driver a ready agent's life needs.
type Panes interface {
	CreateReady(id, cwd, command string, env map[string]string, width, height int) error
	KillReady(id string) (ended bool, err error)
	ReadyExists(id string) bool
	ReadyIDs() ([]string, error)
}

// Start launches plan's agent as the form would launch it, files and all,
// under its reserved ids, and records it. The record is saved last, so no
// launch can claim an agent whose pane is not up.
func Start(manager *hooks.Manager, panes Panes, plan Plan, width, height int) error {
	spec := plan.Record.Spec
	id := plan.Record.ID
	command := launch.WithEffort(spec.Tool, plan.Tool, plan.BaseCommand, spec.Effort)
	command, err := launch.WithSkipPermissions(spec.Tool, plan.Tool, command, spec.Dir, spec.Skip)
	if err != nil {
		return err
	}
	command, env, err := launch.Environment(manager, spec.Tool, plan.Tool, command, id, spec.Model, spec.Account, "", spec.Skip, plan.Contributed)
	if err != nil {
		removeFiles(manager, id)
		return err
	}
	// The preview ran before the session's files existed, and a claim's
	// preview reads the ones just written (a compact window's own settings
	// file, for one), so the record carries the fingerprint a claim will see.
	composed, err := Preview(manager, spec.Tool, plan.Tool, plan.BaseCommand, spec, id, plan.Contributed)
	if err != nil {
		removeFiles(manager, id)
		return err
	}
	plan.Record.Fingerprint = Fingerprint(spec.Tool, plan.Tool, spec, composed.Command, composed.Env, plan.Record.Context)
	if err := panes.CreateReady(id, spec.Dir, command, env, width, height); err != nil {
		removeFiles(manager, id)
		return err
	}
	if err := Save(manager.ConfigDir(), plan.Record); err != nil {
		Discard(manager, panes, plan.Record)
		return err
	}
	return nil
}

// Retire ends the ready agent rec, which the caller read from its record
// without claiming it, and reports whether it did. It takes the record by
// the same rename a launch claims with, so an agent a launch claimed since
// the read is left to that launch, pane and session files alike.
func Retire(manager *hooks.Manager, panes Panes, rec Record, now time.Time) bool {
	won, ok := claim(manager.ConfigDir(), rec.Spec.Kind, rec.ID, now)
	if !ok {
		return false
	}
	// won is what the rename took, the agent this caller now owns, even if
	// the record was replaced since rec was read.
	Discard(manager, panes, won)
	return true
}

// Discard ends a ready agent nothing will take and removes everything it
// left: its pane, its record or claim, and its session files. The caller
// must own it: a claim it won, or a start whose record was never saved.
func Discard(manager *hooks.Manager, panes Panes, rec Record) {
	Forget(manager.ConfigDir(), rec.Spec.Kind, rec.ID)
	_, _ = panes.KillReady(rec.ID)
	removeFiles(manager, rec.ID)
	Done(rec)
}

func removeFiles(manager *hooks.Manager, id string) {
	_ = manager.RemoveSession(id)
	os.Remove(mcpshared.ClaudeConfigPath(manager.ConfigDir(), id))
}

// Cleanup ends every ready agent on the board's server and forgets every
// record: what a board does as it starts and as it closes, when none of
// them can be one it is about to hand out. Each goes only by proof it was
// never taken: its record won by a claim, or its pane ended under the ready
// name. A launch racing the close keeps what it took.
func Cleanup(manager *hooks.Manager, panes Panes, now time.Time) error {
	for _, kind := range []string{ToolClaude, ToolCodex} {
		if rec, ok := Peek(manager.ConfigDir(), kind); ok {
			Retire(manager, panes, rec, now)
		}
	}
	ids, err := panes.ReadyIDs()
	for _, id := range ids {
		endStray(manager, panes, id)
	}
	if resetErr := Reset(manager.ConfigDir()); err == nil {
		err = resetErr
	}
	return err
}

// SweepStray ends ready panes no record names and no launch is claiming,
// such as one whose record a crash lost.
func SweepStray(manager *hooks.Manager, panes Panes, now time.Time) {
	SweepClaims(manager.ConfigDir(), now)
	ids, err := panes.ReadyIDs()
	if err != nil {
		return
	}
	for _, id := range ids {
		if Recorded(manager.ConfigDir(), id) || Claiming(manager.ConfigDir(), id, now) {
			continue
		}
		endStray(manager, panes, id)
	}
}

// endStray ends the ready pane id and removes its files, but only when the
// kill found it still under the ready name. ids came from a listing that may
// be stale: a launch can have claimed, renamed and finished with the pane
// since, and its files are then a live session's.
func endStray(manager *hooks.Manager, panes Panes, id string) {
	if ended, err := panes.KillReady(id); err == nil && ended {
		removeFiles(manager, id)
	}
}

// Alive reports whether rec's agent is still running in its ready pane. The
// pane outlives the CLI: its launch script drops to a shell once the CLI
// exits, after recording the exit status (hooks.Manager.ReadExit).
func Alive(manager *hooks.Manager, panes Panes, id string) bool {
	if _, _, exited := manager.ReadExit(id); exited {
		return false
	}
	return panes.ReadyExists(id)
}

// ErrUnchecked is Compose's refusal for a launch whose start-up files are
// too many to fingerprint (Unchecked).
var ErrUnchecked = errors.New("too many start-up files to check for changes")
