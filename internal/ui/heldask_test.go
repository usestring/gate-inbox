package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// approvalAsk is the shape of the duplicates the operator met: a child asking
// for their go under an Approval header, and its parent relaying the same
// question word for word a few seconds later.
var approvalAsk = convo.AskQuestion{
	Header:   "Approval",
	Question: "Approval: send this exact browser message?\n\n{\"channel\": \"connection invitation\", \"recipient\": \"Sample Person\"}",
	Options:  []convo.AskOption{{Label: "Send"}, {Label: "Don't send"}},
}

// heldBoard is childModel with its parent p1 and child c2 both stopped on a
// dialog, p1's pane live, and a poller whose hooks directory holds each
// session's pending AskUserQuestion call.
func heldBoard(t *testing.T, parentAsk, childAsk []convo.AskQuestion) (*Model, *poller) {
	t.Helper()
	m := childModel(t)
	m.sessions[0].Status = status.Waiting
	m.sessions[0].LastStatusAt = time.Now().Add(-10 * time.Second)
	m.triageLiveness = triageLivenessFromScan(time.Now(), m.sessions, map[string]int{"p1": 1, "c2": 1})
	m.triage = true
	p := &poller{hooks: hooks.NewManager(t.TempDir())}
	writeAsk(t, p, "p1", parentAsk)
	writeAsk(t, p, "c2", childAsk)
	return m, p
}

func writeAsk(t *testing.T, p *poller, id string, questions []convo.AskQuestion) {
	t.Helper()
	if len(questions) == 0 {
		return
	}
	raw, err := json.Marshal(convo.AskCall{ToolUseID: "toolu_" + id, Questions: questions, AskedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	path := p.hooks.PendingAskFile(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func passStatuses(sessions []store.Session) map[string]string {
	out := make(map[string]string, len(sessions))
	for _, sess := range sessions {
		out[sess.ID] = sess.Status
	}
	return out
}

func pollHeld(m *Model, p *poller, now time.Time) {
	m.noteHeldAsks(p.heldChildAsks(m.sessions, passStatuses(m.sessions)), now)
	m.rebuildRows()
}

// The reported bug: a parent relaying its child's Approval question put the
// same question on the operator's queue twice, once on each row. Held, only
// the parent's row asks it, with dialog relays on or off.
func TestAParentsRelayedQuestionIsShownOnce(t *testing.T) {
	for _, relays := range []bool{true, false} {
		m, p := heldBoard(t, []convo.AskQuestion{approvalAsk}, []convo.AskQuestion{approvalAsk})
		m.cfg.Delivery.ChildDialogs = &relays

		m.rebuildRows()
		if rows := rowIDs(m); !slices.Contains(rows, "p1") || !slices.Contains(rows, "c2") {
			t.Fatalf("relays %v: before the pass matched them, rows %v should show the question twice, as reported", relays, rows)
		}

		pollHeld(m, p, time.Now())
		rows := rowIDs(m)
		if !slices.Contains(rows, "p1") {
			t.Errorf("relays %v: the parent's copy left the queue, rows %v", relays, rows)
		}
		if slices.Contains(rows, "c2") {
			t.Errorf("relays %v: the operator still meets the question on both rows: %v", relays, rows)
		}
		if m.triageHandable(treeRow{sess: m.sessions[2]}, "", map[string]bool{}) {
			t.Errorf("relays %v: the drain would hand over the child's copy too", relays)
		}
	}
}

// Whatever cannot be answered through the parent stays with the operator on
// the child's row, so no question is hidden from the only person who can
// answer it.
func TestAChildsQuestionIsNotHeldWithoutALiveCopy(t *testing.T) {
	other := approvalAsk
	other.Question = "Approval: delete the sample cache?"
	same := []convo.AskQuestion{approvalAsk}
	cases := []struct {
		name      string
		parentAsk []convo.AskQuestion
		childAsk  []convo.AskQuestion
		change    func(*Model)
	}{
		{name: "the parent asks something else", parentAsk: []convo.AskQuestion{other}, childAsk: same},
		// A permission prompt has no AskUserQuestion behind it.
		{name: "a permission prompt", parentAsk: same},
		{name: "a dead parent", parentAsk: same, childAsk: same,
			change: func(m *Model) { m.sessions[0].Status = status.Dead }},
		{name: "an archived parent", parentAsk: same, childAsk: same,
			change: func(m *Model) { m.sessions[0].Archived = true }},
		{name: "a parent whose pane the scan did not see", parentAsk: same, childAsk: same,
			change: func(m *Model) { m.triageLiveness = triageLiveness{at: time.Now()} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, p := heldBoard(t, tc.parentAsk, tc.childAsk)
			pollHeld(m, p, time.Now())
			if tc.change != nil {
				tc.change(m)
				m.rebuildRows()
			}
			if !slices.Contains(rowIDs(m), "c2") {
				t.Fatalf("the child's question left the queue with nobody holding it: %v", rowIDs(m))
			}
		})
	}
}

// Once the parent's copy is answered, the child stays folded while the relay
// lands, and comes back if it never does or if the child stops on something
// new.
func TestAHoldOutlivesTheParentsAnswerOnlyBriefly(t *testing.T) {
	m, p := heldBoard(t, []convo.AskQuestion{approvalAsk}, []convo.AskQuestion{approvalAsk})
	start := time.Now()
	pollHeld(m, p, start)
	if !m.parentHolds(m.sessions[2], start) {
		t.Fatal("the pass did not match the parent's copy to the child's question")
	}

	// The operator answers the parent's copy: its pending call is gone.
	if err := os.Remove(p.hooks.PendingAskFile("p1")); err != nil {
		t.Fatal(err)
	}
	m.sessions[0].Status = status.Working
	soon := start.Add(heldRelayGrace / 2)
	m.triageLiveness = triageLivenessFromScan(soon, m.sessions, map[string]int{"p1": 1, "c2": 1})
	m.noteHeldAsks(p.heldChildAsks(m.sessions, passStatuses(m.sessions)), soon)
	if !m.parentHolds(m.sessions[2], soon) {
		t.Error("the child came back while its parent's relay was still on the way")
	}

	late := start.Add(heldRelayGrace + time.Second)
	m.triageLiveness = triageLivenessFromScan(late, m.sessions, map[string]int{"p1": 1, "c2": 1})
	m.noteHeldAsks(nil, late)
	if m.parentHolds(m.sessions[2], late) {
		t.Error("a relay that never landed left the child's question hidden")
	}

	m.triageLiveness = triageLivenessFromScan(start, m.sessions, map[string]int{"p1": 1, "c2": 1})
	m.noteHeldAsks(map[string]string{"c2": "p1"}, start)
	m.sessions[2].LastStatusAt = start.Add(time.Second)
	if m.parentHolds(m.sessions[2], start.Add(2*time.Second)) {
		t.Error("a child that stopped again after the hold is still folded behind its parent")
	}
}

func TestRelaysQuestionsMatchesWordForWordCopies(t *testing.T) {
	rewrapped := approvalAsk
	rewrapped.Question = "Approval: send this exact browser\nmessage?  {\"channel\": \"connection invitation\", \"recipient\": \"Sample Person\"}"
	reworded := approvalAsk
	reworded.Question = "Approval: may I send the invitation to Sample Person?"
	scope := convo.AskQuestion{Header: "Scope", Question: "Which repository?"}
	cases := []struct {
		name          string
		parent, child []convo.AskQuestion
		want          bool
	}{
		{"an exact copy", []convo.AskQuestion{approvalAsk}, []convo.AskQuestion{approvalAsk}, true},
		{"a copy wrapped differently", []convo.AskQuestion{rewrapped}, []convo.AskQuestion{approvalAsk}, true},
		{"a copy asked beside another question", []convo.AskQuestion{scope, approvalAsk}, []convo.AskQuestion{approvalAsk}, true},
		{"only part of the child's dialog", []convo.AskQuestion{approvalAsk}, []convo.AskQuestion{approvalAsk, scope}, false},
		{"a reworded question", []convo.AskQuestion{reworded}, []convo.AskQuestion{approvalAsk}, false},
		{"no pending parent call", nil, []convo.AskQuestion{approvalAsk}, false},
		{"an empty child question", []convo.AskQuestion{approvalAsk}, []convo.AskQuestion{{Header: "Approval"}}, false},
	}
	for _, tc := range cases {
		if got := relaysQuestions(tc.parent, tc.child); got != tc.want {
			t.Errorf("%s: relaysQuestions = %v, want %v", tc.name, got, tc.want)
		}
	}
}
