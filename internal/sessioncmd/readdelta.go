package sessioncmd

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/codexq"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/relayask"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// What a parent actually wants from a child, which is not a screenshot.
//
// A pane capture is the last fifty lines of a terminal. It is the right
// answer to "show me what the user would see" and the wrong answer to both
// questions a manager has: has this finished, and what has happened since I
// looked. The first is answered by a structured block rather than by reading
// prose for a verdict; the second by a cursor, so the second read of a child
// carries the gap instead of the screen again.
//
// A requested delta falls back to the pane when the transcript is
// unavailable. A digest-only read keeps its status and dialog fields
// and reports the transcript limitation.

// ReadDigest is the child's state as something to branch on.
type ReadDigest struct {
	Status string `json:"status" jsonschema:"Gate Inbox status: starting, working, waiting, delegating, background, finished, idle, errored, hibernating or dead"`
	// Question is the prompt of the dialog the session is holding, with its
	// options, or empty when nothing is being asked. A parent answers it with
	// answer_session.
	Question string `json:"question,omitempty" jsonschema:"question the session is waiting on, with its options; empty when nothing is being asked"`
	// Result is the session's most recent prose turn -- the nearest thing a
	// transcript holds to "what it concluded". Empty when the conversation
	// could not be read.
	Result string `json:"result,omitempty" jsonschema:"the session's most recent prose turn, which is the closest thing to its result"`
	// Questions is every question of the dialog the session is holding, one
	// entry each, read without a keystroke into its pane: a Claude Code
	// dialog asking several shows one at a time, and the rest come from the
	// transcript.
	Questions []dialog.Question `json:"questions,omitempty" jsonschema:"every question of the dialog the session is holding, with its header, full text, options and whether it is answered; answer them with answer_session"`
	// Next is what the caller does about a screen that is not the user's to
	// answer: the review page of a dialog whose answers are all in.
	Next string `json:"next,omitempty" jsonschema:"when set, the step to take yourself about what the session is showing, with no question for your user"`
	// RelayAsk is the input for the caller's own AskUserQuestion that relays
	// the dialog to its user word for word (relayask.go).
	RelayAsk        *RelayAsk                `json:"relay_ask,omitempty" jsonschema:"when the session is on a dialog: the exact input for your own AskUserQuestion that puts it to your user word for word, which answer_session relay: true accepts; pass it as is, then answer with the option your user picks"`
	NativeApproval  *relayask.NativeApproval `json:"native_approval,omitempty" jsonschema:"operator handoff for an exact live Codex approval whose choices exceed request_user_input's limit"`
	ApprovalOutcome *relayask.NativeOutcome  `json:"approval_outcome,omitempty" jsonschema:"result for the exact approval_ref passed to this read"`
	// AutoAllowed is the last calls a pi session's auto mode let through
	// without a dialog, each with the classifier's scores.
	AutoAllowed []string `json:"auto_allowed,omitempty" jsonschema:"a pi session's latest calls its JEV auto mode allowed without asking, each with its scores"`
}

// autoAllowedShown is how many of a session's auto-allowed calls a read
// shows.
const autoAllowedShown = 5

// withQuestions records the dialog's questions, and puts all of them in
// Question when there are several: the pane shows one, and a parent reading
// only that would not know the others were asked.
func (d *ReadDigest) withQuestions(questions []dialog.Question) {
	d.Questions = questions
	if len(questions) > 1 {
		d.Question = strings.TrimRight(dialog.RenderQuestions(questions), "\n")
	}
}

// cursorSeparator joins the conversation a cursor was taken from to the
// offset within it. The conversation id travels with the offset because an
// offset alone is a number that means something different in every file: a
// revived session resumes onto a new conversation, and a cursor handed back
// from the old one would otherwise be read as a position in the new one and
// return the wrong bytes with no sign that anything was wrong.
const cursorSeparator = "@"

func encodeCursor(conversationID string, offset int64) string {
	if conversationID == "" {
		return ""
	}
	return conversationID + cursorSeparator + strconv.FormatInt(offset, 10)
}

// decodeCursor splits a cursor, returning ok only for one that parses and
// names the conversation the caller is now reading.
func decodeCursor(cursor, conversationID string) (offset int64, ok bool) {
	at := strings.LastIndex(cursor, cursorSeparator)
	if at < 0 {
		return 0, false
	}
	if cursor[:at] != conversationID {
		return 0, false
	}
	offset, err := strconv.ParseInt(cursor[at+1:], 10, 64)
	if err != nil || offset < 0 {
		return 0, false
	}
	return offset, true
}

// readDelta assembles the transcript half of a read: the cursor to hand
// back, the conversation added since the caller's last one, and the turns
// the digest reads a result out of.
//
// ok false means there was no transcript to read at all and note says which
// of the several reasons it was. ok true with a note is a delta that was
// served but not exactly as asked -- a cursor that no longer fits, or a gap
// too large for one read -- and the note travels with it rather than
// throwing the delta away.
func (s *Sessions) readDelta(target store.Session, since string, tools map[string]config.Tool) (cursor string, delta convo.Delta, note string, ok bool) {
	tool := tools[target.Tool]
	piStore, pi := convo.PiStoreFor(target.Tool, tool.SessionStore)
	codex := migrate.Format(target.Tool, tool) == search.ToolCodex
	if target.Tool != "claude" && !codex && !pi {
		return "", convo.Delta{}, "the " + target.Tool + " tool has no readable transcript", false
	}
	if target.AgentSessionID == "" {
		return "", convo.Delta{}, "no conversation id has been captured for this session yet, so there is no transcript to read", false
	}
	read := convo.Since
	cursorID := target.AgentSessionID
	var path string
	switch {
	case codex:
		path = codexq.RolloutPath(s.roots.CodexRoot, target.AgentSessionID)
		if path == "" {
			return "", convo.Delta{}, "no Codex rollout on disk for conversation " + target.AgentSessionID, false
		}
		read = search.ReadCodexSince
		// A resume can give the same thread a new rollout. Its byte offsets
		// belong to that file even though the thread ID stays the same.
		cursorID += "/" + textfmt.Fingerprint(path)
	case pi:
		read = convo.SincePi
		path = piStore.TranscriptFor(target.AgentSessionID, target.Cwd)
		if path == "" {
			// pi writes the file on its first message, not at launch.
			return "", convo.Delta{}, "no session file on disk for conversation " + target.AgentSessionID + " yet; " + piStore.Tool + " writes it with the first message", false
		}
	default:
		path = convo.TranscriptFor(s.claudeHome, target.AgentSessionID, target.Cwd)
		if path == "" {
			return "", convo.Delta{}, "no transcript on disk for conversation " + target.AgentSessionID + ", so transcript saving is off for this session", false
		}
	}
	offset, resumable := decodeCursor(since, cursorID)
	if since != "" && !resumable {
		// Not an error: a cursor from before a revive names a conversation
		// this session no longer holds, which is stale rather than malformed.
		// The caller gets a first read and a cursor that does fit.
		note = "cursor was taken from a different conversation, so this read starts from the end of the current one"
		if codex {
			note = "cursor was taken from a different Codex rollout, so this read starts from the end of the current one"
		}
	}
	delta, err := read(path, offset)
	if err != nil {
		return "", convo.Delta{}, "transcript could not be read: " + err.Error(), false
	}
	if delta.Rewound && note == "" {
		note = "more was added than one read returns, so this window begins later than the cursor asked"
	}
	return encodeCursor(cursorID, delta.Next), delta, note, true
}

// renderDelta is the conversation's new text as a reader wants it. It is
// bounded to 8KiB, and from the end,
// because a turn's conclusion is the part a parent came for.
func renderDelta(delta convo.Delta) string {
	out := make([]string, 0, len(delta.Prompts)+len(delta.Turns))
	for _, prompt := range delta.Prompts {
		out = append(out, "> "+prompt)
	}
	out = append(out, delta.Turns...)
	return textfmt.Tail(strings.Join(out, "\n\n"), dialog.MaxTurnBytes)
}

// digest is the structured block: the status the pane reads as now, the
// question it is holding, and the last thing the session said.
func (r *runtime) digest(target store.Session, pane string, running bool, delta convo.Delta) ReadDigest {
	block := ReadDigest{Status: target.Status}
	// Only a live pane, never a stored snapshot. A dead session's snapshot is
	// the screen it died on, so running the rules over it reports whatever it
	// was doing at the time -- a question it can no longer be asked, or
	// "working" for a session that stopped an hour ago.
	if running && pane != "" {
		if engine, err := status.NewEngine(r.cfg); err == nil {
			// The row's status is only as fresh as the last poll, and a
			// manager that is not running never polls. The pane is in hand
			// either way, so read it the way park does.
			if state, ok := engine.Match(target.Tool, pane); ok {
				block.Status = state
				// Settled the way the poller settles it: a turn working on a
				// background tail alone is not work.
				if state == status.Working {
					if settled, tail := status.SettleBackground(engine, target.Tool, pane, func() (time.Duration, bool) {
						return agentsession.ClaudeTranscriptAge(target.Cwd, target.AgentSessionID, time.Now())
					}); tail {
						block.Status = settled
					}
				}
			}
		}
		if held, ok := dialog.Parse(pane); ok {
			block.Question = formatQuestion(held)
		}
	}
	block.Status = r.restingStatus(target.ID, block.Status)
	block.Result = textfmt.Tail(delta.LastTurn(), dialog.MaxTurnBytes)
	return block
}

// formatQuestion is a dialog as one block of text: what was asked, then the
// choices, so a parent can pass one straight to answer_session.
func formatQuestion(held dialog.Dialog) string {
	parts := []string{strings.TrimSpace(held.Prompt)}
	for _, option := range held.Options {
		parts = append(parts, "- "+option)
	}
	if standing := held.Standing(); standing > 1 {
		parts = append(parts, fmt.Sprintf("(%d questions standing)", standing))
	}
	return strings.Join(parts, "\n")
}
