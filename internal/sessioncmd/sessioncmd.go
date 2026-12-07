// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

// Package sessioncmd implements the session-scoped commands an agent uses
// to talk to its running manager: naming the session and operating managed
// terminals. The CLI subcommands and the MCP server share this layer so
// validation and behavior stay identical.
package sessioncmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/priority"
)

var sessionIDPattern = regexp.MustCompile(`^[0-9a-f]+$`)

func validSession(sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("not inside a Gate Inbox session (%s is unset)", hooks.EnvSessionID)
	}
	if !sessionIDPattern.MatchString(sessionID) {
		return fmt.Errorf("invalid session id %q", sessionID)
	}
	return nil
}

func writeMailbox(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return cmdline.StateWriteError(err)
	}
	return cmdline.StateWriteError(os.WriteFile(path, []byte(content), 0o644))
}

// ErrAgentRenameDisabled refuses a self-rename on a board that names sessions
// from conversation titles when the user did not ask for one. It says what to
// do instead because the agent reading it may be answering a naming prompt the
// board typed before naming moved onto the board: retrying cannot help, and
// the user is the one who can rename the row.
var ErrAgentRenameDisabled = errors.New("rename refused: this Gate Inbox board names sessions from their conversation titles ([naming] ask is off) and takes a self-rename only when the user's latest message asks for one. Do not retry; carry on with your work. If the user wants a new name, they can type /rename here or rename the row on the board")

// Rename records a session's self-chosen name for the running manager to
// apply on its next poll. It only writes the name file; the manager owns
// the database and the tmux label.
func Rename(configDir, sessionID, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("name is empty")
	}
	if err := validSession(sessionID); err != nil {
		return "", err
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return "", err
	}
	if !cfg.Naming.Asks() && !renameAskedFor(configDir, cfg, sessionID) {
		return "", ErrAgentRenameDisabled
	}
	if err := writeMailbox(hooks.NewManager(configDir).NameFile(sessionID), name); err != nil {
		return "", err
	}
	return "session renamed to " + name, nil
}

// Priority records the tier a session declares for its own work, for the
// running manager to apply on its next poll.
//
// A session declares rather than the operator marking because the session
// is often the only thing that knows: a goal tick launches with a scoped
// prompt naming no ticket, and a fan-out child launches with a bare
// instruction, so nothing the manager can read from outside says whether
// this pane is the release or a side experiment.
//
// It sets the session's own tier, which is not necessarily the one it will
// triage at: a group above it may state a higher one, and the higher wins.
func Priority(configDir, sessionID, tier string) (string, error) {
	parsed, ok := priority.Parse(tier)
	if !ok {
		return "", fmt.Errorf("unknown priority %q (want one of: urgent, high, medium, low, lower, lowest, none, or -3..3)", tier)
	}
	if err := validSession(sessionID); err != nil {
		return "", err
	}
	if err := writeMailbox(hooks.NewManager(configDir).PriorityFile(sessionID), string(parsed)); err != nil {
		return "", err
	}
	if parsed == priority.Unset {
		return "session priority cleared", nil
	}
	return "session priority set to " + parsed.Label(), nil
}
