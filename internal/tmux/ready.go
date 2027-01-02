package tmux

import (
	"fmt"
	"os"
	"strings"
)

// readyPrefix names the pane of an agent started ahead of demand
// (package readyagent). It is not prefix, so nothing that lists the
// board's sessions sees it: the poller, the counts and SessionOfProcess all
// read managed names only, and the adopt scan skips it (ReadyName).
const readyPrefix = "gi-ready-"

func readyName(id string) string {
	return readyPrefix + id
}

// ReadyName reports whether a tmux session name is a ready agent's pane.
func ReadyName(name string) bool {
	return strings.HasPrefix(name, readyPrefix)
}

// CreateReady opens a ready agent's pane: what Create opens for id, under a
// name no board listing reads, and without the managed session's status bar
// and home window record, which ClaimReady adds once a launch takes it.
func (d *Driver) CreateReady(id, cwd, command string, env map[string]string, width, height int) error {
	if d.Exists(id) {
		return fmt.Errorf("session %s already exists", id)
	}
	return d.create(id, readyName(id), cwd, command, env, width, height)
}

// ClaimReady turns id's ready pane into the managed session gi_<id>, as if
// Create had just opened it. tmux renames a session in one step, so the
// pane is never under both names or neither.
func (d *Driver) ClaimReady(id string) error {
	if d.Exists(id) {
		return fmt.Errorf("session %s already exists", id)
	}
	d.forgetPin(id)
	if _, err := d.run("rename-session", "-t", "="+readyName(id), sessionName(id)); err != nil {
		return err
	}
	if err := d.installSessionUX(id); err != nil {
		_ = d.Kill(id)
		return err
	}
	return nil
}

// KillReady ends id's ready pane, if it is still there, and its launch
// script, and reports whether it ended one. An id a launch already claimed
// is a managed session and is left alone. tmux renames and kills a session
// by name in one step each, so ended proves no launch took the pane: only
// then is what it left the caller's to remove.
func (d *Driver) KillReady(id string) (ended bool, err error) {
	if _, err := d.run("kill-session", "-t", "="+readyName(id)); err != nil {
		if d.ReadyExists(id) {
			return false, err
		}
		if !d.Exists(id) {
			os.Remove(d.launchScriptPath(id))
		}
		return false, nil
	}
	os.Remove(d.launchScriptPath(id))
	return true, nil
}

// ReadyExists reports whether id's ready pane is running.
func (d *Driver) ReadyExists(id string) bool {
	_, err := d.run("has-session", "-t", "="+readyName(id))
	return err == nil
}

// ReadyIDs lists the ids of every ready pane on the board's server, so a
// board starting after a crash can end the ones nothing will claim.
func (d *Driver) ReadyIDs() ([]string, error) {
	out, err := d.combined(d.args("list-sessions", "-F", "#{session_name}"))
	if err != nil {
		if noServer(string(out)) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmux list-sessions: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var ids []string
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if ReadyName(name) && len(name) > len(readyPrefix) {
			ids = append(ids, strings.TrimPrefix(name, readyPrefix))
		}
	}
	return ids, nil
}
