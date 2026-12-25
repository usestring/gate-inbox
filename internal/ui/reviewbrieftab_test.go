package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// The Review tab names where the briefing stands: waiting for a session, preparing, ready,
// stale once the pull request moves, or failed when the session stopped without a brief.
func TestBriefTabShowsTheBriefingState(t *testing.T) {
	brief := func(head string) *store.PRBrief {
		return &store.PRBrief{HeadSHA: head, Summary: "Adds a cache.", Relevance: store.RelevanceLive,
			NextStep: "merge it", WrittenAt: time.Now().Add(-time.Hour)}
	}
	for _, tc := range []struct {
		name          string
		session       string // "" for no session on the board
		attached      bool
		sessionHead   string
		brief         *store.PRBrief
		want          briefingState
		wantBriefText bool
	}{
		{name: "waiting", want: briefingWaiting},
		{name: "preparing", session: status.Working, attached: true, sessionHead: "h2", want: briefingPreparing},
		{name: "ready", session: status.Idle, attached: true, sessionHead: "h2", brief: brief("h2"), want: briefingReady, wantBriefText: true},
		{name: "stale brief", brief: brief("h1"), want: briefingStaleHead, wantBriefText: true},
		{name: "stale session", session: status.Working, attached: true, sessionHead: "h1", want: briefingStaleHead},
		{name: "resting without a brief", session: status.Idle, attached: true, sessionHead: "h2", want: briefingFailed},
		{name: "session gone", attached: true, sessionHead: "h2", want: briefingFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			m.reviewQueue = true
			r := store.ReviewRequest{Repo: "o/r", Number: 7, HeadSHA: "h2", State: store.ReviewPending, Brief: tc.brief}
			if tc.attached {
				r.SessionID, r.SessionHead = "rev1", tc.sessionHead
			}
			if tc.session != "" {
				m.sessions = append(m.sessions, store.Session{ID: "rev1", Status: tc.session})
			}
			m.reviews = []store.ReviewRequest{r}
			// The page keeps the ask it was opened from; the tab reads the queue's.
			got := landingText(m, store.ReviewRequest{Repo: "o/r", Number: 7}, 60)
			// A ready briefing needs no line of its own: the brief is there.
			if says := strings.Contains(got, "Briefing "+string(tc.want)); says != (tc.want != briefingReady) {
				t.Fatalf("tab =\n%s\nwant state %q", got, tc.want)
			}
			if has := strings.Contains(got, "Next: merge it"); has != tc.wantBriefText {
				t.Fatalf("tab =\n%s\nbrief shown = %v, want %v", got, has, tc.wantBriefText)
			}
		})
	}
}

// landingText is the Review tab of r's page as text.
func landingText(m *Model, r store.ReviewRequest, width int) string {
	m.openPullRequest(r)
	var text []string
	for _, l := range m.reviewsPR().landingBody(width).lines {
		text = append(text, spanText(l))
	}
	return strings.Join(text, "\n")
}
