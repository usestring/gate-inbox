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
	askedAboutFindings := []suggestMessage{{Role: "user", Text: closeoutPrompt}, {Role: "assistant", Text: "Work is complete. I also found a stale doc: update it now, save it for later, or drop it?"}}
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
		{"waits on the user", jevFinishVerdict{NeedsUser: 0.6, Finished: 0.9}, done, nil, closeoutLeave},
		{"already nudged", jevFinishVerdict{NeedsUser: 0.25, Finished: 0.1}, nudged, nil, closeoutLeave},
		{"already nudged by a pasted prompt", jevFinishVerdict{NeedsUser: 0.25, Finished: 0.1}, pasted, nil, closeoutLeave},
		{"nudged, asks the user about findings", jevFinishVerdict{NeedsUser: 0.7, Finished: 0.6}, askedAboutFindings, nil, closeoutLeave},
		{"nudged and now complete", jevFinishVerdict{NeedsUser: 0.05, Finished: 0.9}, nudged, nil, closeoutComplete},
		{"API error", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, apiError, nil, closeoutLeave},
		{"reported waiting", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, done, &search.StatusReport{State: "waiting"}, closeoutLeave},
		{"reported blocked", jevFinishVerdict{NeedsUser: 0.01, Finished: 0.9}, done, &search.StatusReport{State: "blocked"}, closeoutLeave},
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
			FinishCheck: config.FinishCheck{Closeout: on}},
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
	}{
		{"complete", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.9, NeedsUser: 0.02}, false, "looks complete"},
		{"nudge", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.2}, true, "sending “close-out”"},
		{"leave", false, jevFinishVerdict{SameGoal: 0.9, Finished: 0.9, NeedsUser: 0.8}, false, ""},
		{"collect only", true, jevFinishVerdict{SameGoal: 0.9, Finished: 0.1, NeedsUser: 0.2}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "closeout", t.TempDir(), "")
			m.jevFinishCheck = true
			m.cfg.FinishCheck.Closeout = true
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
		})
	}
}
