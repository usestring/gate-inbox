package sessioncmd

import (
	"path/filepath"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/store"
)

// RenameAsked reports whether the user asked for the self-rename sess's agent
// is making, on a board that otherwise names sessions from conversation
// titles: the user's own latest message in the conversation asks for it.
//
// [naming] ask off keeps agents from renaming themselves unasked, which is
// what an old naming prompt left in a pane leads them to do. A rename the
// user asked for, by /rename or in so many words, is the user naming the row
// through the agent, and the transcript is what shows the difference. Only
// Claude Code's transcript is read so far; another CLI's rename stays refused,
// and its user renames the row on the board.
func RenameAsked(tools map[string]config.Tool, sess store.Session) bool {
	if tools[sess.Tool].StatusSource != hooks.StatusSourceClaude || sess.AgentSessionID == "" {
		return false
	}
	path := convo.TranscriptFor(convo.ClaudeHome(), sess.AgentSessionID, sess.Cwd)
	return path != "" && convo.ClaudeRenameAsked(path)
}

// renameAskedFor is RenameAsked for the session sessionID names in the board's
// state under configDir, read without taking a write handle on the live
// database. A board with no row for the session has nothing to show.
func renameAskedFor(configDir string, cfg config.Config, sessionID string) bool {
	st, err := store.OpenReadOnly(filepath.Join(configDir, "state.db"))
	if err != nil {
		return false
	}
	defer st.Close()
	sess, err := st.Get(sessionID)
	if err != nil {
		return false
	}
	return RenameAsked(cfg.Tools, sess)
}
