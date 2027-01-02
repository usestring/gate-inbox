package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestCloseoutTier(t *testing.T) {
	done := []suggestMessage{{Role: "user", Text: "Fix the flaky test"}, {Role: "assistant", Text: "Fixed and merged."}}
	nudged := []suggestMessage{{Role: "user", Text: closeoutPrompt}, {Role: "assistant", Text: "All work is complete."}}
	pasted := []suggestMessage{{Role: "user", Text: "<pasted_content id=\"595d\">\n" + closeoutPrompt + "\n</pasted_content id=\"595d\">"}, {Role: "assistant", Text: "All work is complete."}}
	checkedIn := []suggestMessage{{Role: "user", Text: closeoutAskPrompt}, {Role: "assistant", Text: "Which region should the export use?"}}
	apiError := []suggestMessage{{Role: "assistant", Text: "API Error: Your computer went to sleep mid-response."}}
	for _, tc := range []struct {
		name     string
		verdict  jevFinishVerdict
		messages []suggestMessage
		report   *search.StatusReport
		want     closeoutTier
	}{
		{"waits on nobody, finished", jevFinishVerdict{NeedsUser: 0.05, Finished: 0.6}, done, nil, closeoutComplete},
		{"waits on nobody, unfinished", jevFinishVerdict{NeedsUser: 0.05, Finished: 0.1}, done, nil, closeoutNudge},
		{"probably waits on nobody", jevFinishVerdict{NeedsUser: 0.25, Finished: 0.9}, done, nil, closeoutNudge},
		{"waits on the user", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.9}, done, nil, closeoutAsk},
		{"waits on the user after a check-in", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.9}, checkedIn, nil, closeoutLeave},
		{"waits on the user after a close-out", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.9}, nudged, nil, closeoutLeave},
		{"already nudged", jevFinishVerdict{NeedsUser: 0.25, Finished: 0.1}, nudged, nil, closeoutLeave},
		{"already nudged by a pasted prompt", jevFinishVerdict{NeedsUser: 0.25, Finished: 0.1}, pasted, nil, closeoutLeave},
		{"nudged and now complete", jevFinishVerdict{NeedsUser: 0.05, Finished: 0.9}, nudged, nil, closeoutComplete},
		{"API error", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, apiError, nil, closeoutLeave},
		{"API error waiting on the user", jevFinishVerdict{NeedsUser: 0.9, Finished: 0.1}, apiError, nil, closeoutLeave},
		{"reported waiting", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, done, &search.StatusReport{State: "waiting"}, closeoutLeave},
		{"reported blocked", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, done, &search.StatusReport{State: "blocked"}, closeoutLeave},
		{"reported waiting on the user", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.1}, done, &search.StatusReport{State: "waiting"}, closeoutAsk},
		{"reported blocked on the user", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.1}, done, &search.StatusReport{State: "blocked"}, closeoutAsk},
		{"reported waiting after a check-in", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.1}, checkedIn, &search.StatusReport{State: "waiting"}, closeoutLeave},
		{"no messages", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, nil, nil, closeoutLeave},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := jevFinishInput{InitialRequest: "Fix the flaky test", Messages: tc.messages, StatusReport: tc.report}
			if got := tc.verdict.closeoutTier(input); got != tc.want {
				t.Fatalf("tier = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCloseoutCoversCodexOnlyWhenOn(t *testing.T) {
	for _, on := range []bool{false, true} {
		m := &Model{cfg: config.Config{Tools: map[string]config.Tool{"codex": {Command: "codex"}},
			FinishCheck: config.FinishCheck{Closeout: new(on)}},
			sessions: []store.Session{{ID: "finished", Tool: "codex", Status: status.Finished}}}
		if _, _, got := m.jevFinishCandidate(); got != on {
			t.Fatalf("closeout=%v: Codex candidate = %v", on, got)
		}
	}
}

func TestCloseoutActsOnTier(t *testing.T) {
	for _, tc := range []struct {
		name        string
		collectOnly bool
		verdict     jevFinishVerdict
		wantSend    bool
		wantNotice  string
		wantPending bool
	}{
		{"complete", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.9, NeedsUser: 0.02}, false, "looks complete", false},
		{"nudge", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.2}, true, "sending “close-out”", false},
		{"ask waits out its delay", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.9, NeedsUser: 0.8}, false, "", true},
		{"collect only", true, jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.2}, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "closeout", t.TempDir(), "")
			m.jevFinishCheck = true
			m.cfg.FinishCheck.Closeout = new(true)
			m.cfg.FinishCheck.CollectOnly = tc.collectOnly
			m.sessions[0].Status = status.Finished
			m.sessions[0].LastStatusAt = time.Now()
			sess := m.sessions[0]
			input := jevFinishInput{InitialRequest: "Fix the flaky test",
				Messages: []suggestMessage{{Role: "assistant", Text: "Fixed it."}}}
			cmd := m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: jevFinishIdentity(sess), ok: true,
				input: input, verdict: tc.verdict})
			if (cmd != nil) != tc.wantSend {
				t.Fatalf("sent = %v, want %v", cmd != nil, tc.wantSend)
			}
			if tc.wantNotice == "" && m.errBar.text != "" || !strings.Contains(m.errBar.text, tc.wantNotice) {
				t.Fatalf("status bar = %q, want %q", m.errBar.text, tc.wantNotice)
			}
			if _, pending := m.jevFinish.pendingAsk[sess.ID]; pending != tc.wantPending {
				t.Fatalf("check-in pending = %v, want %v", pending, tc.wantPending)
			}
		})
	}
}

func TestCloseoutCheckInWaitsForIdleRest(t *testing.T) {
	waiting := jevFinishVerdict{SameGoal: 0.9, Finished: 0.2, NeedsUser: 0.8}
	for _, tc := range []struct {
		name     string
		after    time.Duration
		disturb  func(m *Model)
		wantSend bool
	}{
		{"before the delay", closeoutAskDelay - time.Second, nil, false},
		{"after the delay", closeoutAskDelay, nil, true},
		{"row worked again", closeoutAskDelay, func(m *Model) { m.sessions[0].LastStatusAt = m.sessions[0].LastStatusAt.Add(time.Minute) }, false},
		{"row opened", closeoutAskDelay, func(m *Model) { m.mode, m.focusedID = modeFocus, m.sessions[0].ID }, false},
		{"operator typed in it", closeoutAskDelay, func(m *Model) {
			m.jevFinish.attended = map[string]string{m.sessions[0].ID: jevFinishIdentity(m.sessions[0])}
		}, false},
		{"row no longer finished", closeoutAskDelay, func(m *Model) { m.sessions[0].Status = status.Idle }, false},
		{"check turned off", closeoutAskDelay, func(m *Model) { m.jevFinishCheck = false }, false},
		{"close-out turned off", closeoutAskDelay, func(m *Model) { m.cfg.FinishCheck.Closeout = new(false) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "closeout", t.TempDir(), "")
			start := time.Now()
			now := start
			m.clock = func() time.Time { return now }
			m.jevFinishCheck = true
			m.cfg.FinishCheck.Closeout = new(true)
			m.sessions[0].Status = status.Finished
			m.sessions[0].LastStatusAt = start
			sess := m.sessions[0]
			input := jevFinishInput{InitialRequest: "Export the report",
				Messages: []suggestMessage{{Role: "assistant", Text: "Which region should the export use?"}}}
			if cmd := m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: jevFinishIdentity(sess), ok: true,
				input: input, verdict: waiting}); cmd != nil {
				t.Fatal("check-in sent at once, want it to wait")
			}
			if tc.disturb != nil {
				tc.disturb(m)
			}
			now = start.Add(tc.after)
			cmd := m.sendDueCloseoutAsks()
			if (cmd != nil) != tc.wantSend {
				t.Fatalf("sent = %v, want %v", cmd != nil, tc.wantSend)
			}
			if tc.wantSend {
				if !strings.Contains(m.errBar.text, "check-in") {
					t.Fatalf("status bar = %q, want the check-in named", m.errBar.text)
				}
				if m.sendDueCloseoutAsks() != nil {
					t.Fatal("check-in sent twice for one rest")
				}
			}
		})
	}
}

func TestFinishCheckRetriesAfterFailure(t *testing.T) {
	m := &Model{cfg: config.Config{Tools: map[string]config.Tool{"claude": {Command: "claude"}}},
		sessions: []store.Session{{ID: "finished", Tool: "claude", Status: status.Finished, LastStatusAt: time.Now()}}}
	now := time.Now()
	m.clock = func() time.Time { return now }
	m.jevFinishCheck = true
	sess := m.sessions[0]
	identity := jevFinishIdentity(sess)
	m.jevFinish.checked = map[string]string{sess.ID: identity}
	m.jevFinish.busy = true
	m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: identity, asked: true})
	if m.jevFinish.busy {
		t.Fatal("still busy after a failed call")
	}
	if _, _, ok := m.jevFinishCandidate(); ok {
		t.Fatal("failed row asked again at once")
	}
	for try := 2; try <= jevFinishMaxTries; try++ {
		now = now.Add(jevFinishRetryAfter)
		if got, _, ok := m.jevFinishCandidate(); !ok || got.ID != sess.ID {
			t.Fatalf("failed row not asked again after the retry delay (try %d)", try)
		}
		m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: identity, asked: true})
	}
	now = now.Add(time.Hour)
	if _, _, ok := m.jevFinishCandidate(); ok {
		t.Fatalf("failed row asked again after %d tries", jevFinishMaxTries)
	}
	m.sessions[0].LastStatusAt = m.sessions[0].LastStatusAt.Add(time.Minute)
	if _, _, ok := m.jevFinishCandidate(); !ok {
		t.Fatal("a new finish of a row that gave up is not asked about")
	}
}

func TestCloseoutPromptsShareTheNeedsUserStep(t *testing.T) {
	for name, prompt := range map[string]string{"close-out": closeoutPrompt, "check-in": closeoutAskPrompt} {
		if !strings.Contains(prompt, closeoutStepNeedsUser) {
			t.Fatalf("%s prompt lacks the step for a session that still needs the user", name)
		}
		if !isCloseoutPrompt(prompt) {
			t.Fatalf("%s prompt not recognised as Gate Inbox's own", name)
		}
	}
}
