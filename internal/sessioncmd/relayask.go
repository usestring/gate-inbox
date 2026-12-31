package sessioncmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/relayask"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Relaying a child's dialog without retyping it: read_session's
// digest.relay_ask, and refusals that carry the call that settles them. The
// input itself is built by package relayask.

// RelayAsk is the input for the caller's own AskUserQuestion that relays a
// child's dialog word for word.
type RelayAsk = relayask.Input

// relayAskOn reads the dialog target's pane is holding into the RelayAsk that
// relays it, or nil when the pane holds no dialog to relay.
func (s *Sessions) relayAskOn(target store.Session, parentTool, raw string) *RelayAsk {
	if _, native := relayask.NativeScreen(target.Tool, raw); native && parentTool == "codex" {
		return nil
	}
	if _, done := s.submitPageNext(target, raw); done {
		// Its answers are in; nothing on the page is the user's to decide. A
		// page still missing an answer falls through and relays that question.
		return nil
	}
	asked := s.asked(target)
	if reading, ok := dialog.ReadQuestions(target.Tool, raw, asked); ok && len(reading.Questions) > 0 {
		return relayask.For(asked, reading.Questions)
	}
	screen, ok := dialog.ReadScreenFor(target.Tool, raw)
	if !ok || screen.Kind == dialog.ScreenQuestion {
		return nil
	}
	about := relayask.Screen{Child: target.Name, ParentTool: parentTool}
	screen = screen.WithExact(s.pendingToolStrings(target)...)
	if path := s.transcriptOf(target); path != "" {
		about.Description = convo.PendingToolDescription(path)
	}
	return relayask.ForScreen(screen, about)
}

// operatorAnswers reports whether target's dialog is one caller's user already
// has in front of them on the board. With child dialog relays off the board
// queues a child's dialog for the user itself, so a parent that relayed it too
// would ask them the same question twice.
func operatorAnswers(d config.Delivery, caller, target store.Session) bool {
	return !d.RelaysChildDialogs() && caller.ID != "" && target.ParentID == caller.ID
}

// operatorAnswersNext is what a parent does about such a dialog.
func operatorAnswersNext(targetID string) string {
	return "Your user has this dialog on the board and answers it there. Do not ask them the same question. " +
		"If it is not an Approval question, permission prompt or trust dialog and your brief settles it, answer it " +
		"with answer_session. Otherwise leave it and go on with other work; to wait for the child's result, call " +
		"wait_for_session on " + targetID + " with until finished, idle, errored, hibernating and dead."
}

// Answer picks or types reply into the question dialog targetID is holding;
// see answerOne. A refusal comes back carrying the call that settles it.
func (s *Sessions) Answer(sessionID, targetID, reply string, relay bool) (AnsweredQuestion, error) {
	answered, err := s.answerOne(sessionID, targetID, reply, relay)
	return answered, s.nextCall(sessionID, targetID, err)
}

// AnswerAll answers several questions of the dialog targetID is holding; see
// answerAll. A refusal comes back carrying the call that settles it.
func (s *Sessions) AnswerAll(sessionID, targetID string, answers []QuestionAnswer, submit, relay bool) (AnsweredQuestion, error) {
	answered, err := s.answerAll(sessionID, targetID, answers, submit, relay)
	return answered, s.nextCall(sessionID, targetID, err)
}

// nextCall turns a refusal of a parent's answer into the call that settles
// it: a relay refusal carries the RelayAsk to put to the user, and an answer
// to a session on no dialog says what the session is doing and what to wait
// for. Any other error is returned as it is.
func (s *Sessions) nextCall(sessionID, targetID string, err error) error {
	if err == nil || !(errors.Is(err, errRelayRefused) || errors.Is(err, errApprovalNeedsRelay) ||
		errors.Is(err, errScreenNeedsRelay) || noDialogUp(err)) {
		return err
	}
	r, openErr := s.open()
	if openErr != nil {
		return err
	}
	defer r.store.Close()
	caller, callerErr := r.caller(sessionID)
	if callerErr != nil {
		return err
	}
	target, childErr := r.child(caller, targetID)
	if childErr != nil {
		return err
	}
	captureAt := time.Now()
	raw, captureErr := r.driver.CapturePane(target.ID)
	if captureErr != nil {
		raw = ""
	}
	if _, native := relayask.NativeScreen(target.Tool, raw); native && caller.Tool == "codex" && !target.Archived {
		if engine, engineErr := status.NewEngine(r.cfg); engineErr == nil {
			if approval, observeErr := relayask.ObserveNative(r.store, target, engine, raw, captureAt); observeErr == nil && approval != nil {
				return wrapped(err, err.Error()+"\n\n"+approval.Instruction())
			}
		}
		return wrapped(err, err.Error()+"\n\nUse read_session to check whether the native approval is live.")
	}
	return s.explainRefusal(r, caller, target, raw, err)
}

// noDialogUp is the refusal of an answer to a session showing no dialog at
// all. A Codex or OpenCode question that expired or was dismissed is
// ErrNoDialog too, but waiting will not bring it back, so its own words stand.
func noDialogUp(err error) bool {
	return errors.Is(err, dialog.ErrNoDialog) && strings.Contains(err.Error(), "is not on a dialog this can read")
}

// explainRefusal is nextCall's rewrite of err, given the child's pane as it
// stands now.
func (s *Sessions) explainRefusal(r *runtime, caller, target store.Session, raw string, err error) error {
	parentTool := caller.Tool
	if next, onReview := s.submitPageNext(target, raw); onReview {
		return wrapped(err, fmt.Sprintf("%v\n\n%s", err, next))
	}
	var ask *RelayAsk
	if strings.TrimSpace(ansi.Strip(raw)) != "" {
		ask = s.relayAskOn(target, parentTool, raw)
	}
	switch {
	case ask != nil && !errors.Is(err, errRelayRefused) && operatorAnswers(r.cfg.Delivery, caller, target):
		// A refused relay: true is left out: that parent is relaying on
		// purpose, and still gets the input that does it.
		return wrapped(err, fmt.Sprintf("session %s is on a dialog this did not answer. %s", target.ID, operatorAnswersNext(target.ID)))
	case errors.Is(err, errRelayRefused) && strings.Contains(err.Error(), "your user answered \""):
		// The user was asked and chose something else: the answer to key is
		// theirs, not a new question.
		return err
	case errors.Is(err, errRelayRefused), errors.Is(err, errApprovalNeedsRelay), errors.Is(err, errScreenNeedsRelay):
		if ask == nil {
			return err
		}
		return wrapped(err, fmt.Sprintf("%v\n\nNext: %s, "+
			"then call answer_session on session %s with relay: true and answer set to the option your user picks "+
			"(for several questions, answers with one entry each):\n%s", err, relayask.ToolInstruction(parentTool), target.ID, ask.JSON()))
	case noDialogUp(err):
		if ask != nil {
			// A dialog came up between the answer's capture and this one.
			return wrapped(err, fmt.Sprintf("%v\n\nA dialog is up now. Next: %s, "+
				"then call answer_session on session %s with relay: true:\n%s", err, relayask.ToolInstruction(parentTool), target.ID, ask.JSON()))
		}
		state := target.Status
		if row, getErr := r.store.Get(target.ID); getErr == nil {
			state = row.Status
		}
		return wrapped(err, fmt.Sprintf("no dialog up: session %s's status is %s. Next: wait_for_session on it "+
			"until it is waiting, then read_session, whose digest.relay_ask is the input to put to your user. (%v)",
			target.ID, r.restingStatus(target.ID, state), err))
	}
	return err
}

// submitPageNext is what to do about target standing on the review page of a
// several-question dialog with every answer in -- Submit, not a question for
// the user (relayask.SubmitPage) -- and whether it is. A page still missing
// an answer is not one: that question may be an Approval the user must be
// asked word for word, so it takes the ordinary question relay.
func (s *Sessions) submitPageNext(target store.Session, raw string) (string, bool) {
	review, ok := dialog.OnReview(raw)
	if !ok || !review.Done(dialog.Questions(raw, s.asked(target))) {
		return "", false
	}
	return relayask.SubmitPage(target.ID), true
}
