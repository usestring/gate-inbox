package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// approvalCall is the call behind the recorded Claude Code Approval dialog
// at width.
func approvalCall(width int) asks.Call {
	return asks.Call{
		Tool:    "claude",
		ID:      "toolu_approval",
		AskedAt: time.Now().Add(-4 * time.Minute),
		Questions: []convo.AskQuestion{{Header: "Approval",
			Question: fmt.Sprintf("May I delete the directory /tmp/sample-9000/gie/work/cache-w%d?", width),
			Options:  []convo.AskOption{{Label: "Approve", Description: "Delete it"}, {Label: "Deny", Description: "Keep it"}}}},
	}
}

// whyNoApproval says what loadApprovals saw for sessID, so a failure names
// the step that dropped the question instead of only printing an empty list.
func whyNoApproval(m *Model, sessID string) string {
	for _, sess := range m.sessions {
		if sess.ID != sessID {
			continue
		}
		raw, err := m.tmux.CapturePane(sess.ID)
		target := childAskTarget(sess)
		target.PendingAskFile = pendingAskFileOf(m.hooks, sess)
		call, found := asks.Pending(target)
		reading, read := dialog.ReadQuestions(sess.Tool, raw, call.Questions)
		return fmt.Sprintf("status %q, archived %t, shell %t; capture error %v; pending call %q (found %t); read %t: %+v\npane:\n%s",
			sess.Status, sess.Archived, m.isShell(sess.Tool), err, call.ID, found, read, reading.Questions, ansi.Strip(raw))
	}
	return "the session is not in m.sessions"
}

func approvalFixture(t *testing.T, width int, name string) string {
	t.Helper()
	return readDialogFixture(t, fmt.Sprintf("claude-2.1.284-w%d-%s.txt", width, name))
}

func TestApprovalOnReadsAnOpenApprovalQuestion(t *testing.T) {
	sess := store.Session{ID: "child001", Name: "cleanup", Tool: "claude"}
	for _, width := range []int{40, 50} {
		call := approvalCall(width)
		item, ok := approvalOn(sess, approvalFixture(t, width, "approval-asked"), call)
		if !ok {
			t.Fatalf("w%d: the open Approval question is not listed", width)
		}
		if item.question != call.Questions[0].Question || item.callID != call.ID || !item.since.Equal(call.AskedAt) {
			t.Errorf("w%d: item = %+v", width, item)
		}
		if strings.Join(item.options, ",") != "Approve,Deny" || item.approve() != "Approve" || item.kind != "other" {
			t.Errorf("w%d: options %v, approve %q, kind %q", width, item.options, item.approve(), item.kind)
		}
		if _, ok := approvalOn(sess, approvalFixture(t, width, "approval-answered"), call); ok {
			t.Errorf("w%d: an answered Approval question is listed", width)
		}
		scope := call
		scope.Questions = []convo.AskQuestion{{Header: "Scope", Question: call.Questions[0].Question, Options: call.Questions[0].Options}}
		if _, ok := approvalOn(sess, approvalFixture(t, width, "approval-asked"), scope); ok {
			t.Errorf("w%d: a question headed Scope is listed", width)
		}
		if _, ok := approvalOn(sess, approvalFixture(t, width, "permission-touch"), asks.Call{}); ok {
			t.Errorf("w%d: a permission prompt is listed", width)
		}
	}
}

// The typed email go-ahead is the session's own to take: nothing in this
// view may stand in for it, so a question that mentions it is never listed,
// wherever it mentions it.
func TestApprovalOnLeavesOutEmailGoAheads(t *testing.T) {
	sess := store.Session{ID: "child001", Name: "mailer", Tool: "claude"}
	pane := approvalFixture(t, 50, "approval-asked")
	for name, edit := range map[string]func(*convo.AskQuestion){
		"question": func(q *convo.AskQuestion) { q.Question += " Reply ysend to send." },
		"option":   func(q *convo.AskQuestion) { q.Options[0].Label = "ysend" },
		"detail":   func(q *convo.AskQuestion) { q.Options[0].Description = "Same as typing YSEND" },
	} {
		call := approvalCall(50)
		q := call.Questions[0]
		q.Options = append([]convo.AskOption(nil), q.Options...)
		edit(&q)
		call.Questions = []convo.AskQuestion{q}
		if _, ok := approvalOn(sess, pane, call); ok {
			t.Errorf("%s: a question mentioning the email go-ahead is listed", name)
		}
	}
}

func TestApproveOptionNeedsExactlyOne(t *testing.T) {
	for _, tt := range []struct {
		options []string
		want    string
	}{
		{[]string{"Approve", "Deny"}, "Approve"},
		{[]string{"Deny", "Approve (Recommended)"}, "Approve (Recommended)"},
		{[]string{"Yes, merge it", "No"}, "Yes, merge it"},
		{[]string{"Allow", "Reject"}, "Allow"},
		{[]string{"Approve", "Yes"}, ""},
		{[]string{"Merge now", "Wait"}, ""},
		{[]string{"Approver list", "Deny"}, ""},
		{nil, ""},
	} {
		if got := approveOption(tt.options); got != tt.want {
			t.Errorf("approveOption(%q) = %q, want %q", tt.options, got, tt.want)
		}
	}
}

func TestApprovalKindReadsTheQuestion(t *testing.T) {
	for question, want := range map[string]string{
		"May I squash-merge the pull request 'Add a flag' with --admin?": "merge",
		"May I merge and then deploy the API?":                           "deploy",
		"May I fast-forward the deploy branch?":                          "deploy",
		"May I delete the cache directory?":                              "other",
		"May I add the merger notes to the doc?":                         "other",
	} {
		if got := approvalKind(question); got != want {
			t.Errorf("approvalKind(%q) = %q, want %q", question, got, want)
		}
	}
}

// Every waiting session's pane is read; one that cannot be captured is left
// out rather than failing the rest, and the items come grouped by kind,
// oldest first in each.
func TestReadApprovalsGroupsAndOrders(t *testing.T) {
	now := time.Now()
	question := func(text string, age time.Duration) []byte {
		raw, err := json.Marshal(convo.AskCall{ToolUseID: "toolu_" + text[:6], AskedAt: now.Add(-age),
			Questions: []convo.AskQuestion{{Header: "Approval", Question: text,
				Options: []convo.AskOption{{Label: "Approve"}, {Label: "Deny"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	dir := t.TempDir()
	recorded := ansi.Strip(approvalFixture(t, 50, "approval-asked"))
	shown := "May I delete the directory \n/tmp/sample-9000/gie/work/cache-w50?"
	if !strings.Contains(recorded, shown) {
		t.Fatalf("the recorded dialog no longer reads %q", shown)
	}
	panes := map[string]string{}
	var snaps []approvalSnapshot
	for i, q := range []struct {
		text string
		age  time.Duration
	}{
		{"Shall I delete the cache?", time.Minute},
		{"Shall I merge the pull request?", 2 * time.Minute},
		{"Shall I deploy the API?", time.Minute},
		{"Shall I merge the other pull request?", 9 * time.Minute},
		{"Unreadable one", time.Minute},
	} {
		file := filepath.Join(dir, fmt.Sprintf("ask-%d.json", i))
		if err := os.WriteFile(file, question(q.text, q.age), 0o600); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("sess%04d", i)
		panes[id] = strings.Replace(recorded, shown, q.text, 1)
		snaps = append(snaps, approvalSnapshot{sess: store.Session{ID: id, Name: q.text, Tool: "claude", Cwd: dir}, name: q.text, pendingFile: file})
	}
	capture := func(id string) (string, error) {
		if id == "sess0004" {
			return "", errors.New("gone")
		}
		return panes[id], nil
	}
	items := readApprovals(snaps, capture, now)
	var got []string
	for _, item := range items {
		got = append(got, item.kind+":"+item.name)
	}
	want := []string{
		"deploy:Shall I deploy the API?",
		"merge:Shall I merge the other pull request?",
		"merge:Shall I merge the pull request?",
		"other:Shall I delete the cache?",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("items = %v, want %v", got, want)
	}
}

// One press of the approve key only asks; the confirming press answers, and
// any other key answers nothing. An item with no single approve option is
// refused before anything is asked.
func TestApprovalsApproveAsksBeforeAnswering(t *testing.T) {
	m := buildModel(t)
	m.mode = modeApprovals
	m.approvals = approvalsState{selected: map[string]bool{}, items: []approvalItem{
		{sessionID: "gone0001", name: "first", question: "May I merge it?", options: []string{"Approve", "Deny"}, kind: "merge"},
		{sessionID: "gone0002", name: "second", question: "Which branch?", options: []string{"main", "dev"}, kind: "other"},
	}}
	m.handleApprovalsKey(key("y"))
	if len(m.approvals.armed) != 1 || !strings.Contains(m.errBar.text, "approve first?") {
		t.Fatalf("armed %v, err %q", m.approvals.armed, m.errBar.text)
	}
	m.handleApprovalsKey(key("n"))
	if m.approvals.armed != nil || m.errBar.text != "nothing approved" {
		t.Fatalf("a stray key did not cancel: armed %v, err %q", m.approvals.armed, m.errBar.text)
	}
	m.handleApprovalsKey(key("y"))
	m.handleApprovalsKey(key("y"))
	if !strings.Contains(m.errBar.text, "not answered: first is gone") {
		t.Fatalf("err = %q, want the missing session refused", m.errBar.text)
	}

	m.handleApprovalsKey(key("down"))
	m.handleApprovalsKey(key("y"))
	if m.approvals.armed != nil || !strings.Contains(m.errBar.text, "no single approve option") {
		t.Fatalf("armed %v, err %q", m.approvals.armed, m.errBar.text)
	}

	m.handleApprovalsKey(key("space"))
	m.handleApprovalsKey(key("up"))
	m.handleApprovalsKey(key("space"))
	m.handleApprovalsKey(key("y"))
	if m.approvals.armed != nil {
		t.Fatal("a selection holding an item with no approve option was armed")
	}

	m.handleApprovalsKey(key("x"))
	if len(m.approvals.items) != 1 || m.approvals.items[0].name != "second" || len(m.approvals.skipped) != 1 {
		t.Fatalf("skip left %+v", m.approvals.items)
	}
	m.handleApprovalsKey(key("esc"))
	if m.mode != modeList || len(m.approvals.skipped) != 1 {
		t.Fatalf("close: mode %v, skipped %v", m.mode, m.approvals.skipped)
	}
}

// End to end on a live pane: the view lists the session's Approval
// question, refuses to key an answer for a question that is not the one on
// the pane, and keys one for the one that is.
func TestApprovalsAnswerOnlyTheQuestionOnThePane(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"asker": status.Waiting})
	for i := range m.sessions {
		m.sessions[i].Tool = "claude-hooked"
	}
	m.rebuildRows()
	sess := sessionNamed(t, m, "asker")
	if err := m.tmux.SendText(sess.ID, "exec cat"); err != nil {
		t.Fatalf("start cat: %v", err)
	}
	call := approvalCall(50)
	raw, err := json.Marshal(convo.AskCall{ToolUseID: call.ID, AskedAt: call.AskedAt, Questions: call.Questions})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(m.hooks.PendingAskFile(sess.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.hooks.PendingAskFile(sess.ID), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the dialog: the recorded pane's prompt above it would be echoed
	// through cat with its own ❯ marker.
	recorded := ansi.Strip(approvalFixture(t, 50, "approval-asked"))
	chip := strings.LastIndex(recorded, "Approval")
	if chip < 0 {
		t.Fatal("the recorded dialog has no Approval chip")
	}
	start := strings.LastIndex(recorded[:chip], "\n") + 1
	if err := m.tmux.SendText(sess.ID, strings.TrimRight(recorded[start:], "\n ")); err != nil {
		t.Fatalf("paint the dialog: %v", err)
	}
	waitForHeldDialog(t, m, sess.ID)

	msg := m.loadApprovals()()
	m.mode = modeApprovals
	m.applyApprovals(msg.(approvalsLoadedMsg))
	if len(m.approvals.items) != 1 || m.approvals.items[0].question != call.Questions[0].Question {
		t.Fatalf("items = %+v\n%s", m.approvals.items, whyNoApproval(m, sess.ID))
	}
	item := m.approvals.items[0]

	other := item
	other.question = "May I delete something else?"
	if err := m.answerApproval(other, "Approve"); err == nil || !strings.Contains(err.Error(), "asking something else") {
		t.Fatalf("a different question was answered: %v", err)
	}
	stale := item
	stale.callID = "toolu_earlier"
	if err := m.answerApproval(stale, "Approve"); err == nil {
		t.Fatal("an earlier call's question was answered")
	}
	if err := m.answerApproval(item, "Maybe"); err == nil {
		t.Fatal("an option the dialog does not have was keyed")
	}
	if err := m.answerApproval(item, "Deny"); err != nil {
		t.Fatalf("answer: %v", err)
	}
}

func TestApprovalKeysForTheRecordedDialog(t *testing.T) {
	held, ok := dialog.Inspect(ansi.Strip(approvalFixture(t, 50, "approval-asked")))
	if !ok {
		t.Fatal("the recorded dialog does not read")
	}
	for option, want := range map[string]string{"Approve": "Enter", "Deny": "Down Enter"} {
		keys, err := dialog.AnswerKeys(held, option)
		if err != nil || strings.Join(keys, " ") != want {
			t.Errorf("%s: keys %v, %v; want %s", option, keys, err, want)
		}
	}
}
