// Package resumecheck decides whether a dead row's conversation can still be
// resumed by id before anything is launched for it.
package resumecheck

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

// TranscriptGoneError is a Claude row whose conversation transcript was
// deleted: resuming it by id would launch a CLI that only says "No
// conversation found with session ID" and exits.
type TranscriptGoneError struct {
	SessionID string
	Path      string
	// Handoff is the newest auto-handoff note written for the row, the
	// record of its work that outlives the transcript; empty when none was.
	Handoff string
}

func (e *TranscriptGoneError) Error() string {
	msg := fmt.Sprintf("session %s cannot be resumed: its conversation transcript was deleted (%s no longer exists)", e.SessionID, e.Path)
	if e.Handoff != "" {
		return msg + "; its auto-handoff note is " + e.Handoff
	}
	return msg + "; no auto-handoff note was written for it"
}

// ResumesClaudeTranscript reports whether sess comes back by resuming a
// Claude Code conversation by id, the only revive whose transcript this
// package can find on disk.
func ResumesClaudeTranscript(toolName string, tool config.Tool, sess store.Session) bool {
	if sess.AgentSessionID == "" || tool.ResumeByIDCommand == "" || tool.Shell {
		return false
	}
	format := tool.SessionStore
	if format == "" {
		format = toolName
	}
	return format == search.ToolClaude
}

// CheckTranscript is the check every revive by id makes first: a Claude
// row's transcript must still exist for `claude --resume` to reopen it. One
// the transcript vault still holds is linked back and passes; one gone from
// both is a *TranscriptGoneError naming the row's handoff note.
func CheckTranscript(toolName string, tool config.Tool, sess store.Session) error {
	if !ResumesClaudeTranscript(toolName, tool, sess) {
		return nil
	}
	path, state := convo.ClaudeTranscriptState(sess.Cwd, sess.AgentSessionID)
	switch state {
	case convo.TranscriptInVault:
		if _, err := convo.RestoreClaudeTranscript(sess.Cwd, sess.AgentSessionID); err != nil {
			return fmt.Errorf("session %s's conversation transcript was deleted and could not be restored from the transcript vault: %w", sess.ID, err)
		}
		logging.Info("restored a deleted Claude transcript from the vault before resuming", "session", sess.ID, "path", path)
		return nil
	case convo.TranscriptGone:
		return &TranscriptGoneError{SessionID: sess.ID, Path: path, Handoff: HandoffNote(sess.ID)}
	}
	return nil
}

// MissingTranscript is CheckTranscript without the relink, for a caller
// that only asks whether sess could be resumed: nil when it could, a vault
// copy included, and the *TranscriptGoneError CheckTranscript would return
// otherwise.
func MissingTranscript(toolName string, tool config.Tool, sess store.Session) error {
	if !ResumesClaudeTranscript(toolName, tool, sess) {
		return nil
	}
	if path, state := convo.ClaudeTranscriptState(sess.Cwd, sess.AgentSessionID); state == convo.TranscriptGone {
		return &TranscriptGoneError{SessionID: sess.ID, Path: path, Handoff: HandoffNote(sess.ID)}
	}
	return nil
}

// handoffDir is where the auto-handoff extension files its notes, one per
// handoff, named <timestamp>-<row id>-handoff.md.
func handoffDir() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "extensions", "auto-handoff", "handoffs"), nil
}

// HandoffNote is the newest auto-handoff note for row id, or "" when there
// is none. The timestamp prefix sorts the newest last.
func HandoffNote(id string) string {
	if id == "" {
		return ""
	}
	dir, err := handoffDir()
	if err != nil {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*-"+globEscape(id)+"-handoff.md"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	slices.Sort(matches)
	return matches[len(matches)-1]
}

// globEscape quotes the pattern characters filepath.Match reads, so a row id
// is matched as itself.
func globEscape(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '*', '?', '[', ']', '\\':
			out = append(out, '\\')
		}
		out = append(out, r)
	}
	return string(out)
}
