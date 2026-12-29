package sessioncmd

import (
	"errors"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// The operator answering from the board.
//
// answerAll is a parent answering its child: it checks the caller owns the
// target and guards the answers a relay must carry. The operator is the
// person every one of those guards stands in for, so the board's phone ask
// card fills a dialog through the same sequence -- visit each tab, check it
// shows the question meant, key the answer, check the review page, press
// Submit -- without the parent's checks around it.

// FillAsOperator answers the question dialog paneID is holding with answers
// and submits it once every question has one. asked is the pending call out
// of the transcript, or nil. It blocks while the pane redraws between keys,
// so the board runs it off its event loop.
func FillAsOperator(driver *tmux.Driver, paneID string, asked []convo.AskQuestion, answers []QuestionAnswer) (AnsweredQuestion, error) {
	return fillAsOperator(tmuxPane{driver: driver, id: paneID}, asked, answers)
}

func fillAsOperator(pane dialogPane, asked []convo.AskQuestion, answers []QuestionAnswer) (AnsweredQuestion, error) {
	if len(answers) == 0 {
		return AnsweredQuestion{}, errors.New("no answers to fill in")
	}
	raw, err := pane.Capture()
	if err != nil {
		return AnsweredQuestion{}, err
	}
	questions := dialog.Questions(raw, asked)
	if len(questions) == 0 {
		return AnsweredQuestion{}, errors.New("the pane holds no question dialog now")
	}
	return fillDialog(pane, questions, answers, true)
}

// OperatorFillable reports whether FillAsOperator answers tool's dialogs. A
// tool with its own answer driver (Codex, OpenCode, pi) draws its questions
// in its own way and is answered through that driver, which only the parent
// path runs.
func OperatorFillable(tool string) bool {
	_, own := answerDriverFor(tool)
	return !own
}
