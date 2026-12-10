package sessioncmd

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Dismissing a dialog a session is holding.
//
// answer_session keys a choice into a dialog, and a choice can approve
// something, so only the session that spawned a child may make one. That left
// no supported way past a dialog on any other session. A user who told their
// session "those two are stuck at a gate; escape it, then send the message"
// got a message queued behind each dialog for good, an answer_session refusal
// on both, and a request to press Escape by hand in two panes.
//
// Dismissing is a smaller power than answering. It sends the CLI's own cancel
// key (Escape for Claude Code), which declines a permission prompt and cancels
// a question; nothing is picked or approved. So it reaches any session but the
// caller's own, child or not, and needs no relayed approval. What keeps it
// safe:
//
//   - Keys go in only while a dialog this can read is on the screen, and only
//     when that dialog's own legend offers Escape to cancel, dismiss, reject or
//     interrupt. A pane with no dialog gets nothing: an Escape there would stop
//     a running turn, and that is send_session interrupt's job.
//   - Dialogs where Escape does more than decline are refused by kind: the
//     workspace-trust and directory-trust dialogs (Escape exits or backs out of
//     the CLI and the decision is saved), Claude Code's MCP-server dialog
//     (Escape rejects the servers and saves that to the project), update
//     prompts, and anything this cannot classify.
//   - The pane is read a second time just before the keys, and nothing is sent
//     if the dialog changed, or if somebody typed into the pane a moment ago.
//   - Every dismissal is written to the dialog_answers ledger as mode
//     "dismissed" with the session that asked for it, before the keys go in.
//
// A message given with the dismissal goes through the ordinary send queue, so
// it is typed in once the session is at rest, never onto the next dialog.

// DismissedDialog is what a dismissal did to a session's screen.
type DismissedDialog struct {
	SessionID string `json:"session_id" jsonschema:"session whose dialog was dismissed"`
	Name      string `json:"name" jsonschema:"that session's name"`
	Dialog    string `json:"dialog,omitempty" jsonschema:"kind of dialog that was showing, such as permission prompt or question dialog; empty when none was"`
	Prompt    string `json:"prompt,omitempty" jsonschema:"what the dialog asked, as its pane showed it"`
	Keys      string `json:"keys,omitempty" jsonschema:"keys sent to dismiss it; empty when nothing was sent"`
	Dismissed bool   `json:"dismissed" jsonschema:"true when the dismiss keys were sent"`
	Verified  bool   `json:"verified" jsonschema:"true when the screen was read back after the keys and the dialog was gone"`
	NowShows  string `json:"now_showing,omitempty" jsonschema:"kind of another dialog standing after this one was dismissed; a queued message waits behind it too"`
	Note      string `json:"note,omitempty" jsonschema:"why nothing was sent, or what to check next"`
	// Message is the message queued after the dismissal, when one was given.
	Message *SendResult `json:"message,omitempty" jsonschema:"the message queued after the dismissal; it is typed in once the session is at rest"`
}

// errDismissRefused marks a dialog that is not this program's to dismiss.
var errDismissRefused = errors.New("dismiss refused")

// escapeLegend is a dialog legend offering Escape as a way out that answers
// nothing: cancel, dismiss, reject, decline or interrupt. "esc back" and
// "esc skip" are not on it; those step somewhere else.
var escapeLegend = regexp.MustCompile(`(?i)\besc(?:ape)?\b(?:\s+to)?\s+(?:cancel|dismiss|reject|decline|deny|interrupt)\b`)

// dismissKeyGap separates the keys of a multi-key dismiss_keys sequence, as
// interrupt_keys are: two Escapes in one write read as alt+Escape.
const dismissKeyGap = 150 * time.Millisecond

// heldDialog is a dialog on a pane as dismissal sees it.
type heldDialog struct {
	kind   string
	prompt string
	// identity tells this dialog from the next one, with the cursor left
	// out, so the readback can see it go.
	identity string
	// refusal is why Escape is not safe on it, or "" when it is.
	refusal string
}

// countdown is a timer a dialog redraws every second: Codex's
// request_user_input "· auto-resolves in 30s". Left in, it made the same
// dialog a different one from one capture to the next, so the check before
// the keys refused it and the readback could call it gone.
var countdown = regexp.MustCompile(`(?i)\s*\x{B7}?\s*auto-resolves in \d+\s*s\b`)

// readDismissable reads the dialog raw is holding, for a session running
// tool. It reports false when the pane holds no dialog at all.
func readDismissable(tool, raw string) (heldDialog, bool) {
	held, ok := readHeldDialog(tool, raw)
	held.identity = countdown.ReplaceAllString(held.identity, "")
	return held, ok
}

func readHeldDialog(tool, raw string) (heldDialog, bool) {
	plain := ansi.Strip(raw)
	if tool == "opencode" {
		if ask, ok := dialog.ParseOpencodeAsk(plain); ok {
			held := heldDialog{
				kind:     "OpenCode question",
				prompt:   ask.Prompt,
				identity: "opencode-question\x00" + ask.Prompt + "\x00" + strings.Join(ask.Tabs, "\x00"),
			}
			if ask.Typing {
				// Escape here closes the answer field, which may hold words a
				// person is writing, rather than the question.
				held.refusal = "its free-text answer field is open, and Escape would close that, not the question"
			}
			return held, true
		}
	}
	if screen, ok := dialog.ReadScreenFor(tool, raw); ok {
		held := heldDialog{kind: string(screen.Kind), prompt: screen.Prompt(), identity: screen.Identity()}
		// The screen reader takes a question's last rows for its prompt; the
		// question reader knows which line is the question.
		inspected, inspectedOK := dialog.Inspect(plain)
		if prompt := strings.Join(strings.Fields(inspected.Prompt), " "); inspectedOK && prompt != "" {
			held.prompt = prompt
		}
		switch screen.Kind {
		case dialog.ScreenPermission, dialog.ScreenQuestion, dialog.ScreenElicitation:
			if !escapeLegend.MatchString(screen.Legend) {
				held.refusal = fmt.Sprintf("its legend (%q) offers no Escape that cancels it", screen.Legend)
			}
		case dialog.ScreenOther:
			if inspectedOK && (inspected.Kind == dialog.KindAsk || inspected.Kind == dialog.KindCodexAsk) && escapeLegend.MatchString(screen.Legend) {
				held.kind = string(inspected.Kind)
			} else {
				held.refusal = "this cannot tell what Escape does on it"
			}
		default:
			held.refusal = screenRefusal(screen.Kind)
		}
		return held, true
	}
	if inspected, ok := dialog.Inspect(plain); ok {
		held := heldDialog{
			kind:     string(inspected.Kind),
			prompt:   strings.Join(strings.Fields(inspected.Prompt), " "),
			identity: string(inspected.Kind) + "\x00" + inspected.Prompt + "\x00" + strings.Join(inspected.Options, "\x00"),
		}
		if inspected.Kind == dialog.KindCodexTrust {
			held.refusal = "Codex's first-run directory-trust prompt has no Escape to cancel; it is your user's to settle at the pane"
		}
		return held, true
	}
	if dialog.Standing(plain) {
		return heldDialog{
			kind:     "dialog",
			identity: "standing\x00" + dialog.Compact(plain),
			refusal:  "this cannot read it, so cannot tell what Escape does on it",
		}, true
	}
	return heldDialog{}, false
}

// screenRefusal is why a dialog of kind is never dismissed with Escape.
func screenRefusal(kind dialog.ScreenKind) string {
	switch kind {
	case dialog.ScreenWorkspaceTrust:
		return "Escape on a trust dialog exits or backs out of the CLI, and the choice is saved; it is your user's to settle at the pane"
	case dialog.ScreenMCPTrust:
		return "Escape on the MCP-server dialog rejects those servers and saves that to the project's settings; it is your user's to settle"
	case dialog.ScreenUpdate:
		return "Escape on an update prompt skips the update rather than declining anything the agent asked"
	}
	return "this cannot tell what Escape does on it"
}

// Dismiss sends the dismiss keys of targetID's CLI to the dialog it is
// holding, reads back that the dialog went, and then queues message, when
// one is given, through the ordinary send queue.
//
// It reaches any agent session but the caller's own: dismissing declines and
// approves nothing. See the comment at the top of this file.
func (s *Sessions) Dismiss(sessionID, targetID, message, subject string) (result DismissedDialog, err error) {
	defer start("sessioncmd.dismiss", sessionAttr(targetID)).done(&err)
	// The message is checked first, so a dismissal is never made for a
	// message that is then refused.
	if strings.TrimSpace(message) != "" {
		if message, subject, err = checkMessage(message, subject, maxMessageBytes); err != nil {
			return DismissedDialog{}, err
		}
	} else if strings.TrimSpace(subject) != "" {
		return DismissedDialog{}, errors.New("subject labels a message; give the message too, or leave both out")
	}
	result, err = s.dismissOnly(sessionID, targetID)
	if err != nil || message == "" {
		return result, err
	}
	sent, err := s.send(sessionID, result.SessionID, message, subject, false, false, 0)
	if err != nil {
		return result, fmt.Errorf("%s; the message was not queued: %w", FormatDismissal(result), err)
	}
	result.Message = &sent
	return result, nil
}

func (s *Sessions) dismissOnly(sessionID, targetID string) (DismissedDialog, error) {
	runtime, err := s.open()
	if err != nil {
		return DismissedDialog{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return DismissedDialog{}, err
	}
	target, err := runtime.dismissable(caller, targetID)
	if err != nil {
		return DismissedDialog{}, err
	}
	keys := runtime.cfg.Tools[target.Tool].DismissKeys
	if len(keys) == 0 {
		return DismissedDialog{}, fmt.Errorf("%w: session %s runs %s, which has no dismiss_keys configured, so "+
			"there is no known key that cancels its dialogs without answering them; tell your user what it is "+
			"waiting on", errDismissRefused, target.ID, target.Tool)
	}
	return runtime.dismiss(caller, target, s.pendingAsk(target), keys)
}

// pendingAsk is the tool call id of the question target's dialog is showing,
// when its transcript names one, for the ledger row.
func (s *Sessions) pendingAsk(target store.Session) string {
	if call, ok := asks.Pending(s.askTarget(target)); ok {
		return call.ID
	}
	return ""
}

// dismissable resolves a session the caller may dismiss a dialog on: any
// agent session but its own. The check is on the resolved row, so the
// caller's own conversation id, current or retired, is refused as well.
func (r *runtime) dismissable(caller store.Session, targetID string) (store.Session, error) {
	target, err := r.agent(targetID)
	if err != nil {
		return store.Session{}, err
	}
	if target.ID == caller.ID {
		return store.Session{}, fmt.Errorf("%w: that is this session; a dialog on your own screen is your "+
			"user's to answer, not yours to dismiss", errDismissRefused)
	}
	if target.ReplacedBy != "" {
		return store.Session{}, fmt.Errorf("session %s was replaced by %s; dismiss on its successor", target.ID, target.ReplacedBy)
	}
	if err := r.reach(target); err != nil {
		return store.Session{}, err
	}
	return target, nil
}

// dismiss sends keys to the dialog target's pane is holding, on caller's
// behalf, and reads back that it went. toolUseID is the pending question's
// call id, for the ledger, or "".
func (r *runtime) dismiss(caller, target store.Session, toolUseID string, keys []string) (DismissedDialog, error) {
	result := DismissedDialog{SessionID: target.ID, Name: target.Name}
	pane := tmuxPane{driver: r.driver, id: target.ID}
	raw, err := pane.Capture()
	if err != nil {
		return result, err
	}
	held, ok := readDismissable(target.Tool, raw)
	if !ok {
		result.Note = "no dialog is showing, so nothing was sent: an Escape on a session mid-turn would interrupt it, " +
			"which is " + r.words.Send + " interrupt's job"
		return result, nil
	}
	result.Dialog, result.Prompt = held.kind, held.prompt
	if held.refusal != "" {
		return result, fmt.Errorf("%w: session %s is on a %s, and %s. Nothing was sent; read_session shows the screen",
			errDismissRefused, target.ID, held.kind, held.refusal)
	}
	if at, err := r.driver.SessionInputAt(target.ID); err == nil && !at.IsZero() && time.Since(at) < status.OperatorQuiet {
		return result, fmt.Errorf("%w: someone typed into session %s a moment ago and may be answering its %s; "+
			"nothing was sent", errDismissRefused, target.ID, held.kind)
	}
	// Once more just before the keys: a dialog answered in the meantime
	// leaves a session that may already be working, and an Escape then
	// would stop its turn.
	again, err := pane.Capture()
	if err != nil {
		return result, err
	}
	if now, ok := readDismissable(target.Tool, again); !ok || now.identity != held.identity {
		result.Note = "the dialog changed before the keys went in, so nothing was sent; read_session shows the screen"
		return result, nil
	}
	spelled := strings.Join(keys, " ")
	row, err := r.store.RecordAnswer(store.DialogAnswer{
		TargetSession:   target.ID,
		TargetToolUseID: toolUseID,
		QuestionHash:    questionHash(convo.AskQuestion{Question: held.prompt}),
		Answer:          spelled,
		BySession:       caller.ID,
		Mode:            store.AnswerDismissed,
	})
	if err != nil {
		return result, err
	}
	err = sendDismissKeys(pane, keys)
	state := store.AnswerKeyed
	if err != nil {
		state = store.AnswerFailed
	}
	if markErr := r.store.MarkAnswer(row, state); markErr != nil {
		logging.Warn("could not mark a dismissal in the dialog ledger", "row", row, logging.Err(markErr))
	}
	if err != nil {
		return result, fmt.Errorf("session %s: sending %s: %w", target.ID, spelled, err)
	}
	result.Dismissed, result.Keys = true, spelled
	after, waitErr := waitFor(pane, func(raw string) bool {
		now, ok := readDismissable(target.Tool, raw)
		return !ok || now.identity != held.identity
	})
	result.Verified = waitErr == nil
	if result.Verified {
		if next, ok := readDismissable(target.Tool, after); ok {
			result.NowShows = next.kind
		}
	} else {
		result.Note = "the keys went in but the dialog is still on the screen; read_session shows it"
	}
	logging.Info("session dismissed another session's dialog", "by", caller.ID, "session", target.ID,
		"dialog", held.kind, "keys", spelled, "verified", result.Verified)
	return result, nil
}

// sendDismissKeys sends keys one per write, apart by dismissKeyGap.
func sendDismissKeys(pane dialogPane, keys []string) error {
	for i, key := range keys {
		if i > 0 {
			time.Sleep(dismissKeyGap)
		}
		if err := pane.Keys(key); err != nil {
			return err
		}
	}
	return nil
}

// FormatDismissal is one line saying what a dismissal did.
func FormatDismissal(d DismissedDialog) string {
	var line string
	switch {
	case !d.Dismissed:
		line = fmt.Sprintf("nothing dismissed on %s (%s)", d.Name, d.SessionID)
		if d.Note != "" {
			line += ": " + d.Note
		}
	case d.Verified:
		line = fmt.Sprintf("dismissed the %s on %s (%s) with %s; read back: it is gone", d.Dialog, d.Name, d.SessionID, d.Keys)
		if d.NowShows != "" {
			line += fmt.Sprintf(", but a %s is showing now", d.NowShows)
		}
	default:
		line = fmt.Sprintf("sent %s to the %s on %s (%s), but it is not verified: %s", d.Keys, d.Dialog, d.Name, d.SessionID, d.Note)
	}
	if d.Message != nil {
		line += "; then " + FormatSendResult(*d.Message, d.SessionID)
	}
	return line
}
