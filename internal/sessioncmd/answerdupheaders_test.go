package sessioncmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/store"
)

// A child that asked three approvals in one call, each headed "Approval",
// and the answers its user gave (2026-12-17). The parent relayed them by
// index; Gate Inbox refused, "question 2 was answered "Approve helm upgrade",
// but the child registered "Approve merge"", because 2.1.339's Submit page
// lists answers by header and every question was checked against the first
// "Approval:" row. The read-back then showed all three as "Approve deploy",
// the last row, and the parent's second relay was refused as already
// relayed, so the user was asked again.
var (
	threeApprovals = []convo.AskQuestion{
		{Header: "Approval", Question: "May I merge the PR once its checks are green?",
			Options: []convo.AskOption{{Label: "Approve merge"}, {Label: "Hold the merge"}}},
		{Header: "Approval", Question: "May I run the helm upgrade on the staging cluster?",
			Options: []convo.AskOption{{Label: "Approve helm upgrade"}, {Label: "Skip the upgrade"}}},
		{Header: "Approval", Question: "May I deploy the new image to production?",
			Options: []convo.AskOption{{Label: "Approve deploy"}, {Label: "Hold the deploy"}}},
	}
	approvalAnswers = []string{"Approve merge", "Approve helm upgrade", "Approve deploy"}
)

// capture339 draws the dialog as Claude Code 2.1.339 does, after the frames
// in internal/dialog/testdata/claude-2.1.339-*: under the rule, "Ask" and a
// tab per question then Submit, an answered tab's label followed by "✔" and
// the shown tab in reverse video; the Submit page lists "Header:  answer"
// for every question in order, "Not answered" for one without.
func (d *tabbedDialog) capture339() string {
	var out strings.Builder
	out.WriteString(d.rule())
	out.WriteString("  \x1b[1mAsk\x1b[0m ")
	cells := make([]string, 0, len(d.questions)+1)
	for i, q := range d.questions {
		label := q.Header
		if d.answers[i] != "" {
			label += " ✔"
		}
		cells = append(cells, label)
	}
	cells = append(cells, "Submit")
	for i, cell := range cells {
		if i == d.active {
			out.WriteString(" \x1b[1;7m " + cell + " \x1b[0m")
		} else {
			out.WriteString("  " + cell + " ")
		}
	}
	out.WriteString("\n\n")
	marker := func(n int) string {
		if n == d.cursor {
			return "❯ "
		}
		return "  "
	}
	if d.active == len(d.questions) {
		for i, q := range d.questions {
			answer := d.answers[i]
			if d.misreview {
				answer = d.answers[(i+len(d.answers)-1)%len(d.answers)]
			}
			if answer == "" {
				answer = "Not answered"
			}
			fmt.Fprintf(&out, "  \x1b[1m%s:\x1b[0m  %s\n", q.Header, answer)
		}
		out.WriteString("\n")
		for n, label := range []string{"Submit answers", "Cancel"} {
			fmt.Fprintf(&out, "  %s%d. %s\n", marker(n+1), n+1, label)
		}
		out.WriteString("\n  ↑/↓ to navigate · ←/→ to switch · Enter to select · Esc to cancel\n")
		return out.String()
	}
	q := d.questions[d.active]
	out.WriteString("  " + q.Question + "\n")
	for n, option := range q.Options {
		label := option.Label
		if d.answers[d.active] == option.Label {
			label += " ✔"
		}
		fmt.Fprintf(&out, "  %s%d. %s\n", marker(n+1), n+1, label)
	}
	free := "Type something else"
	if d.typing != "" {
		free = d.typing
	}
	fmt.Fprintf(&out, "  %s%d. %s\n", marker(d.freeText()), d.freeText(), free)
	out.WriteString("\n  ↑/↓ to navigate · ←/→ to switch · Enter to select · Esc to cancel\n")
	return out.String()
}

func newApprovalDialog() *tabbedDialog {
	sim := newTabbedDialog(threeApprovals)
	sim.v339 = true
	return sim
}

func byIndex(answers []string) []QuestionAnswer {
	out := make([]QuestionAnswer, len(answers))
	for i, answer := range answers {
		out[i] = QuestionAnswer{Question: fmt.Sprint(i + 1), Answer: answer}
	}
	return out
}

func TestRepeatedHeadersAreEachAnsweredAndSubmitted(t *testing.T) {
	fastSettle(t)
	for name, answers := range map[string][]QuestionAnswer{
		"by index": byIndex(approvalAnswers),
		"by question text": {
			{Question: "May I merge", Answer: approvalAnswers[0]},
			{Question: "helm upgrade on the staging", Answer: approvalAnswers[1]},
			{Question: "deploy the new image", Answer: approvalAnswers[2]},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sim := newApprovalDialog()
			answered, err := fillDialog(sim, questionsOf(t, sim, threeApprovals), answers, true)
			if err != nil {
				t.Fatalf("fillDialog: %v (keys %v)", err, sim.keys)
			}
			if !answered.Submitted || !answered.Verified || !sim.closed {
				t.Fatalf("submitted=%v verified=%v closed=%v", answered.Submitted, answered.Verified, sim.closed)
			}
			if !slices.Equal(sim.answers, approvalAnswers) {
				t.Fatalf("child took %q, want %q", sim.answers, approvalAnswers)
			}
		})
	}
}

// The read-back of a Submit page with repeated headers gives each question
// its own row, not the last row to name the header.
func TestRepeatedHeadersReadBackRowByRow(t *testing.T) {
	sim := newApprovalDialog()
	copy(sim.answers, approvalAnswers)
	sim.active = len(sim.questions)
	for _, asked := range [][]convo.AskQuestion{threeApprovals, nil} {
		questions := questionsOf(t, sim, asked)
		for i, q := range questions {
			if !q.Answered || q.Answer != approvalAnswers[i] {
				t.Errorf("transcript=%v: question %d read back %q (answered %v), want %q",
					asked != nil, i+1, q.Answer, q.Answered, approvalAnswers[i])
			}
		}
	}
}

// The check still catches a Submit page that lists the wrong answer under a
// repeated header.
func TestRepeatedHeadersStillCatchAMisreadSubmitPage(t *testing.T) {
	fastSettle(t)
	sim := newApprovalDialog()
	sim.misreview = true
	_, err := fillDialog(sim, questionsOf(t, sim, threeApprovals), byIndex(approvalAnswers), true)
	if !errors.Is(err, errWrongAnswer) || !strings.Contains(err.Error(), "nothing was submitted") {
		t.Fatalf("err = %v, want a wrong-answer refusal before Submit", err)
	}
	if sim.closed {
		t.Fatal("submitted a dialog whose review page was wrong")
	}
}

// A relay refused at the Submit page has handed the child nothing -- the
// dialog sends its answers only on Submit -- so the user's answers stay
// unspent and the parent's next relay of them is admitted.
func TestARelayRefusedBeforeSubmitLeavesTheUsersAnswersToPassOn(t *testing.T) {
	fastSettle(t)
	f := newRelayFixture(t, threeApprovals...)
	given := map[string]string{}
	for i, q := range threeApprovals {
		given[q.Question] = approvalAnswers[i]
	}
	f.parentSays(t, (&transcript{}).
		ask("toolu_parent", relayStart.Add(time.Minute), threeApprovals...).
		answer("toolu_parent", relayStart.Add(2*time.Minute), given))
	sim := newApprovalDialog()
	sim.misreview = true

	plan := func() []plannedAnswer {
		out := make([]plannedAnswer, len(approvalAnswers))
		for i, answer := range approvalAnswers {
			out[i] = plannedAnswer{i, answer}
		}
		return out
	}
	questions := questionsOf(t, sim, threeApprovals)
	g := f.guard(true)
	if err := g.admit(plan(), questions); err != nil {
		t.Fatalf("admit: %v", err)
	}
	if _, err := fillGuarded(sim, questions, byIndex(approvalAnswers), true, g); err == nil {
		t.Fatal("a wrong review page was submitted")
	}
	if len(sim.keys) == 0 || sim.closed {
		t.Fatalf("keys %v closed %v: this should key the tabs and stop before Submit", sim.keys, sim.closed)
	}
	for _, row := range f.rows(t) {
		if row.State != store.AnswerReleased || row.EvidenceToolUseID != "" {
			t.Fatalf("ledger = %+v, want every row released, citing nothing", f.rows(t))
		}
	}

	// The parent relays the same answers again, and with the page fixed they
	// land.
	sim.misreview = false
	questions = questionsOf(t, sim, threeApprovals)
	g = f.guard(true)
	if err := g.admit(plan(), questions); err != nil {
		t.Fatalf("the second relay of the same answers was refused: %v", err)
	}
	if _, err := fillGuarded(sim, questions, byIndex(approvalAnswers), true, g); err != nil {
		t.Fatalf("second relay: %v", err)
	}
	if !sim.closed || !slices.Equal(sim.answers, approvalAnswers) {
		t.Fatalf("closed %v, child took %q", sim.closed, sim.answers)
	}
}
