package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// ownedBoard is one live parent with one child stopped on a question, which
// is the shape the triage rule is about.
func ownedBoard(t *testing.T, parent, child store.Session) *Model {
	t.Helper()
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	m := &Model{store: st, poller: &poller{store: st}}
	m.sessions = []store.Session{parent, child}
	m.triageLiveness = triageLivenessFromScan(time.Now(), m.sessions, map[string]int{parent.ID: 1})
	// The shape the rule is about is a child on a dialog its parent can
	// answer; the pass marks that, and a board built without it is the
	// unanswerable case each test names for itself.
	m.answerableWait = map[string]bool{child.ID: true}
	return m
}

func liveParent() store.Session {
	return store.Session{ID: "parent01", Name: "site-graph-endpoint", Tool: "claude", Status: status.Working}
}

func stoppedChild(waitingFor time.Duration) store.Session {
	return store.Session{
		ID: "child001", Name: "sampleapp-reach-census", Tool: "claude",
		Status: status.Waiting, ParentID: "parent01",
		LastStatusAt: time.Now().Add(-waitingFor),
	}
}

func TestParentOwnsAChildItsLiveParentCanAnswer(t *testing.T) {
	m := ownedBoard(t, liveParent(), stoppedChild(time.Minute))
	if !m.parentOwns(m.sessions[1], time.Now()) {
		t.Error("a live parent's child reads as unowned, so triage would queue it for a person")
	}
}

func TestParentOwnsNothingWhenNobodyIsComing(t *testing.T) {
	cases := []struct {
		name   string
		parent store.Session
		child  store.Session
	}{
		{
			name:   "a dead parent",
			parent: store.Session{ID: "parent01", Tool: "claude", Status: status.Dead},
			child:  stoppedChild(time.Minute),
		},
		{
			name:   "an archived parent",
			parent: store.Session{ID: "parent01", Tool: "claude", Status: status.Idle, Archived: true},
			child:  stoppedChild(time.Minute),
		},
		{
			// A parent standing on its own question is in the queue, not
			// working through it.
			name:   "a parent waiting on a person itself",
			parent: store.Session{ID: "parent01", Tool: "claude", Status: status.Waiting},
			child:  stoppedChild(time.Minute),
		},
		{
			name:   "a question left standing past the grace period",
			parent: liveParent(),
			child:  stoppedChild(ownedGrace + time.Minute),
		},
		{
			name:   "a top-level session, which has no parent to own it",
			parent: liveParent(),
			child:  store.Session{ID: "child001", Tool: "claude", Status: status.Waiting, LastStatusAt: time.Now()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := ownedBoard(t, tc.parent, tc.child)
			if m.parentOwns(tc.child, time.Now()) {
				t.Error("read as owned, so triage would hide a question nobody is going to answer")
			}
		})
	}
}

// A parent's last status can still look live after its pane is gone.
func TestParentOwnershipRequiresCurrentPaneEvidence(t *testing.T) {
	m := ownedBoard(t, liveParent(), stoppedChild(time.Minute))
	now := m.triageLiveness.at
	for _, tc := range []struct {
		name   string
		change func(*Model)
	}{
		{"missing", func(m *Model) { m.triageLiveness = triageLiveness{at: now} }},
		{"expired", func(m *Model) { m.triageLiveness.at = now.Add(-tmux.ScanTimeout) }},
		{"rebound", func(m *Model) {
			m.sessions[0].TmuxSocket, m.sessions[0].TmuxPaneID = "borrowed", "%7"
		}},
		{"relaunched", func(m *Model) { m.sessions[0].AgentLaunchedAt = now }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := *m
			model.sessions = append([]store.Session(nil), m.sessions...)
			tc.change(&model)
			if model.parentOwns(model.sessions[1], now) {
				t.Fatal("triage hid the child's question without current evidence of a live parent")
			}
		})
	}
}

func TestTriageShowsTheChildWhenThePaneScanFails(t *testing.T) {
	m := childModel(t)
	now := time.Now()
	m.sessions[2].LastStatusAt = now.Add(-time.Minute)
	m.answerableWait = map[string]bool{"c2": true}
	m.triageLiveness = triageLivenessFromScan(now, m.sessions, map[string]int{"p1": 1})
	m.triage = true
	m.rebuildRows()
	if slices.Contains(rowIDs(m), "c2") {
		t.Fatal("child with a live parent is already on the rail")
	}
	m.Update(errMsg{pollScanError{error: tmux.ErrTimeout, at: now.Add(-time.Second)}})
	if slices.Contains(rowIDs(m), "c2") {
		t.Fatal("an older scan failure displaced newer pane evidence")
	}
	m.Update(errMsg{pollScanError{error: tmux.ErrTimeout, at: now.Add(time.Millisecond)}})
	if !slices.Contains(rowIDs(m), "c2") {
		t.Fatal("triage kept the child hidden after losing evidence that its parent was live")
	}
}

// A child blocked on its parent must not lift the parent up the queue.
func TestTriageDoesNotLiftAParentForAQuestionItOwns(t *testing.T) {
	parent := liveParent()
	owned := stoppedChild(time.Minute)
	m := ownedBoard(t, parent, owned)
	other := store.Session{ID: "other001", Name: "unowned", Tool: "claude",
		Status: status.Waiting, LastStatusAt: time.Now().Add(-2 * time.Minute)}
	m.sessions = append(m.sessions, other)

	sessions := []store.Session{parent, other}
	m.sortTriageWithChildren(sessions, map[string][]store.Session{parent.ID: {owned}})
	if sessions[0].ID != other.ID {
		t.Errorf("queue leads with %s, want the session actually blocked on a person", sessions[0].ID)
	}
}

func TestTriageStillLiftsAParentForAQuestionNobodyOwns(t *testing.T) {
	parent := liveParent()
	orphaned := stoppedChild(ownedGrace + time.Minute)
	m := ownedBoard(t, parent, orphaned)
	working := store.Session{ID: "other001", Name: "busy", Tool: "claude",
		Status: status.Working, LastStatusAt: time.Now()}
	m.sessions = append(m.sessions, working)

	sessions := []store.Session{working, parent}
	m.sortTriageWithChildren(sessions, map[string][]store.Session{parent.ID: {orphaned}})
	if sessions[0].ID != parent.ID {
		t.Errorf("queue leads with %s, want the parent lifted for its stranded child", sessions[0].ID)
	}
}

// A permission prompt is not the parent's to answer -- answer_session has no
// keys for it -- so folding it away hides it from the one person who can.
func TestParentOwnsNothingItCannotAnswer(t *testing.T) {
	m := ownedBoard(t, liveParent(), stoppedChild(time.Minute))
	m.answerableWait = map[string]bool{}
	if m.parentOwns(m.sessions[1], time.Now()) {
		t.Error("a permission-blocked child reads as its parent's, so triage would hide it from the operator")
	}
}

// A child asking for the operator's own go is the operator's to answer, so the
// pass never marks it as a wait its parent could take, live parent or not.
// Recorded from Claude Code 2.1.284 holding an AskUserQuestion headed Approval,
// before and after it was answered.
func TestAnApprovalQuestionIsTheOperatorsNotTheParents(t *testing.T) {
	for _, width := range []int{40, 50} {
		read := func(name string) string {
			raw, err := os.ReadFile(filepath.Join("..", "dialog", "testdata", fmt.Sprintf("claude-2.1.284-w%d-%s.txt", width, name)))
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		asked := []convo.AskQuestion{{Header: "Approval",
			Question: fmt.Sprintf("May I delete the directory /tmp/sample-9000/gie/work/cache-w%d?", width),
			Options:  []convo.AskOption{{Label: "Approve", Description: "Delete it"}, {Label: "Deny", Description: "Keep it"}}}}
		if !asksForApproval("claude", read("approval-asked"), asked) {
			t.Errorf("w%d: an open Approval question reads as one the parent could answer", width)
		}
		if asksForApproval("claude", read("approval-answered"), asked) {
			t.Errorf("w%d: an answered Approval question still reads as waiting on the operator", width)
		}
		other := []convo.AskQuestion{{Header: "Scope", Question: asked[0].Question, Options: asked[0].Options}}
		if asksForApproval("claude", read("approval-asked"), other) {
			t.Errorf("w%d: a question headed Scope reads as an Approval", width)
		}
		if asksForApproval("claude", read("permission-touch"), nil) {
			t.Errorf("w%d: a permission prompt reads as an Approval question", width)
		}
	}
}

// A tmux server that has stopped answering must not stall the UI thread: the
// triage rebuild reads the liveness the poller scanned off-thread and never
// forks a tmux of its own. The fake tmux sleeps through any call, which is
// what a paused server looks like to a client that has connected.
func TestTriageRebuildDoesNotWaitOnAPausedTmux(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	driver, err := tmux.NewWithSocket("paused-tmux-test")
	if err != nil {
		t.Fatalf("NewWithSocket: %v", err)
	}

	m := childModel(t)
	now := time.Now()
	m.sessions[2].LastStatusAt = now.Add(-time.Minute)
	m.answerableWait = map[string]bool{"c2": true}
	m.triageLiveness = triageLivenessFromScan(now, m.sessions, map[string]int{"p1": 1})
	m.tmux = driver
	m.triage = true

	start := time.Now()
	m.rebuildRows()
	if elapsed := time.Since(start); elapsed > tmux.ScanTimeout/2 {
		t.Fatalf("rebuildRows took %s against a paused tmux; the UI thread waited on it", elapsed.Round(time.Millisecond))
	}
	if slices.Contains(rowIDs(m), "c2") {
		t.Fatal("a child with a freshly scanned live parent reached the rail")
	}
}
