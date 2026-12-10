// Package relayask builds the input a parent passes to its own AskUserQuestion
// to relay a child's dialog to its user word for word.
//
// A relayed answer is admitted only when the parent's own dialog asks the
// child's question with its options word for word (sessioncmd's relay.go).
// Parents were left to copy that by hand, and a third of their answer_session
// calls came back refused: a reworded question, a dropped option, a header put
// to the user as its own question. Input is the copy made for them, from the
// same record the check reads, so passing it as is is the one input the check
// accepts.
package relayask

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/logging"
)

// Input is AskUserQuestion's input: questions in the shape that tool takes,
// each the child's own text.
type Input struct {
	Questions []Question `json:"questions" jsonschema:"pass this object as is to your own AskUserQuestion; each question is the child's, word for word, with its header, options and multiSelect"`
}

// Question is one question of Input: convo.AskQuestion without the fields of
// Claude Code 2.1.339's text and number questions. A relay never passes those
// (askInput), and Input is in read_session's and wait_for_session's output
// schema, which every parent loads with its tools, so listing them there would
// make every session pay for fields no relay uses.
type Question struct {
	ID          string            `json:"id,omitempty"`
	Header      string            `json:"header"`
	Question    string            `json:"question"`
	MultiSelect bool              `json:"multiSelect"`
	Options     []convo.AskOption `json:"options"`
}

// JSON is the input as one line, ready to pass.
func (in *Input) JSON() string {
	raw, err := json.Marshal(in)
	if err != nil {
		return ""
	}
	return string(raw)
}

// OptionLimit is how many options AskUserQuestion takes.
const OptionLimit = 4

// For is the Input for the questions of a dialog still standing: each from the
// child's own call where it has one, which is what the relay check reads, and
// from the screen where it does not. Nil when no question is left to ask.
func For(asked []convo.AskQuestion, shown []dialog.Question) *Input {
	out := &Input{}
	for i, q := range shown {
		if q.Answered {
			continue
		}
		if i < len(asked) && (q.Question == "" || dialog.SameQuestion(asked[i].Question, q.Question)) {
			out.Questions = append(out.Questions, askInput(asked[i]))
			continue
		}
		if q.Question == "" || len(q.Options) == 0 {
			continue
		}
		built := convo.AskQuestion{Header: q.Header, Question: q.Question, MultiSelect: q.MultiSelect}
		for _, option := range q.Options {
			built.Options = append(built.Options, convo.AskOption{Label: option.Label, Description: option.Description})
		}
		out.Questions = append(out.Questions, askInput(built))
	}
	if len(out.Questions) == 0 {
		return nil
	}
	return out
}

// askInput is q as AskUserQuestion takes it: the id and previews the child's
// call carried are not part of the match and are left out, and an option with
// no description is described by its label, because the tool requires one.
//
// A text or number question (Claude Code 2.1.339's extended questions) goes
// as the choice question convo.AsChoice makes of it, never with its kind: the
// parent may run a host on the older schema, which strips kind and refuses a
// question with fewer than two options, while an extended host refuses
// options beside a kind but takes a kind-less choice. That form is the one
// both accept, and the relay check (sessioncmd's sameAsk) matches it.
func askInput(q convo.AskQuestion) Question {
	if choice, ok := q.AsChoice(); ok {
		q = choice
	}
	out := Question{Header: q.Header, Question: q.Question, MultiSelect: q.MultiSelect}
	if strings.TrimSpace(out.Header) == "" {
		out.Header = "Question"
	}
	for _, option := range q.Options {
		description := option.Description
		if strings.TrimSpace(description) == "" {
			description = option.Label
		}
		out.Options = append(out.Options, convo.AskOption{Label: option.Label, Description: description})
	}
	return out
}

// Screen is what is known about a child's screen dialog beyond what it
// draws: who is asking, and the description its pending call gives itself.
type Screen struct {
	Child       string
	Description string
	ParentTool  string
}

// ForScreen is the Input for a permission, trust or other choices dialog,
// credentials scrubbed as the relay shows them, which is what the screen
// relay check reads. A permission prompt about a command is put as a
// decision (permission below); any other dialog has its text as the
// question. Its choices are the options; a dialog with more choices than the
// tool takes offers the first four, which that check accepts. Nil for a
// question dialog, which For reads, and for a screen with fewer than two
// choices.
func ForScreen(screen dialog.Screen, about Screen) *Input {
	labels := screen.Labels()
	if screen.Kind == dialog.ScreenQuestion || len(labels) < 2 {
		return nil
	}
	// Codex's interactive question tool has no option previews, so its
	// question must quote the screen including the command itself.
	if about.ParentTool != "codex" {
		if in := permission(screen, about, labels); in != nil {
			return in
		}
	}
	q := Question{Header: dialog.ApprovalHeader, Question: logging.ScrubWrapped(screen.Prompt())}
	for i, label := range labels {
		if i == OptionLimit {
			break
		}
		q.Options = append(q.Options, convo.AskOption{Label: logging.ScrubWrapped(label),
			Description: "Pick this on the child's " + string(screen.Kind)})
	}
	return &Input{Questions: []Question{q}}
}

// Permission prompts, as a decision.
//
// The question used to be the prompt's whole text, command and all, and a
// 600-character shell loop inside a question is not something anyone reads
// before answering. Now the question is who wants to run what, in the call's
// own one-line description, and what the command visibly does (Effects).
// The command goes in every option's preview, drawn whole beside the option
// the cursor is on. The question cites the prompt's PromptToken, so the
// relay check can still tell it asks about that prompt and no other, and
// the check reads the command back out of the previews: the person picked
// an option with the exact command in front of them.

func permission(screen dialog.Screen, about Screen, labels []string) *Input {
	command := screen.Command()
	if screen.Kind != dialog.ScreenPermission || command == "" {
		return nil
	}
	description := strings.TrimRight(strings.TrimSpace(about.Description), ".")
	if description == "" {
		description = strings.TrimRight(screen.Description(), ".")
	}
	who := strings.TrimSpace(about.Child)
	if who == "" {
		who = "The child"
	}
	what := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(screen.Title()), "command"))
	if what == "" {
		what = "tool"
	}
	kind := what + " command"
	// Running outside the sandbox is what the prompt asks about, so the
	// relayed question says so rather than reading like any other command.
	// Compared compacted, because a narrow pane breaks the phrase mid-word.
	if strings.Contains(dialog.Compact(strings.Join(screen.Lines, "")), dialog.Compact("outside the sandbox")) {
		kind += " outside the sandbox"
	}
	var question strings.Builder
	if description != "" {
		fmt.Fprintf(&question, "%s wants to run a %s: %q. ", who, kind, logging.ScrubWrapped(description))
	} else {
		fmt.Fprintf(&question, "%s wants to run a %s. ", who, kind)
	}
	if strings.EqualFold(what, "bash") {
		question.WriteString(Read(command).Summary() + " ")
	}
	fmt.Fprintf(&question, "The full command is in each option's preview %s. Allow it?", screen.PromptToken())
	preview := "```sh\n" + logging.ScrubWrapped(command) + "\n```"
	q := Question{Header: dialog.ApprovalHeader, Question: question.String()}
	for i, label := range labels {
		if i == OptionLimit {
			break
		}
		q.Options = append(q.Options, convo.AskOption{Label: logging.ScrubWrapped(label),
			Description: choiceDescription(label), Preview: preview})
	}
	return &Input{Questions: []Question{q}}
}

// choiceDescription says what picking a permission prompt's choice does.
func choiceDescription(label string) string {
	lower := strings.ToLower(strings.TrimSpace(label))
	switch {
	case lower == "yes":
		return "Run this command once, exactly as in the preview"
	case strings.HasPrefix(lower, "no"):
		return "Refuse it; the child is told it was refused"
	}
	return "Pick this on the child's permission prompt"
}

// Line is the sentence a relay message ends on: the input to pass, or "" when
// there is none.
func Line(in *Input, sessionID, parentTool string) string {
	if in == nil {
		return ""
	}
	return "\n\nTo put it to your user, " + ToolInstruction(parentTool) + ", then call answer_session on session " +
		sessionID + " with relay: true and the option they pick:\n" + in.JSON()
}

// SubmitPage is what to do about a child standing on the review page a
// several-question dialog ends on ("Ready to submit your answers?", Submit
// answers / Cancel) with every question answered. Those answers were already
// given -- by the parent, or by its user and relayed -- so there is nothing
// to put to the user, and asking them which key to press was the failure
// this replaces. A page still missing an answer is not this: that question
// takes the ordinary relay, word for word.
func SubmitPage(sessionID string) string {
	return "Session " + sessionID + " is on the review page of a dialog asking several questions " +
		"(\"Ready to submit your answers?\"), and every question already has its answer: there is nothing " +
		"left to ask your user, so do not ask them which key to press. Submit it yourself: answer_session on " +
		"session " + sessionID + " with answer \"Submit answers\" (relay is not needed; it keys no new answer). " +
		"It checks the page, presses Submit and reads the answers back."
}

// ToolInstruction tells a parent how to hand an Input to its question tool.
func ToolInstruction(parentTool string) string {
	if parentTool == "codex" {
		return "call interactive request_user_input with the input below and wait for the user's selection. Add an id to each question and omit multiSelect and preview"
	}
	return "call your own AskUserQuestion with exactly the input below"
}
