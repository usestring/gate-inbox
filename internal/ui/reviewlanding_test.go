package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestPRIntentReadsTheWhyElseTheOpeningParagraph(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"why section", "Intro line.\n\n## Why\nRetries double-charge.\nIt cost a refund.\n\n## Summary\n- keys", "Retries double-charge.\nIt cost a refund."},
		{"why with colon, deeper heading dropped", "# Why:\nBecause.\n### Detail\nMore.\n# Summary\nx", "Because.\nMore."},
		{"opening paragraph", "Retries reuse the key\nso writes land once.\n\nSecond paragraph.", "Retries reuse the key so writes land once."},
		{"skips comment, heading, code and tasks", "<!-- template\nhint -->\n# Title\n```\ncode\n```\n- [ ] tested\nThe real reason.", "The real reason."},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prIntent(tc.body); got != tc.want {
				t.Errorf("prIntent = %q; want %q", got, tc.want)
			}
		})
	}
}

func landingReview(m *Model) (store.ReviewRequest, *forge.PRDetail) {
	m.reviewQueue, m.reviewsTab = true, true
	review := store.ReviewRequest{
		Repo: "example/app", Number: 1, HeadSHA: "aaaaaaa", URL: "https://github.com/example/app/pull/1",
		Title: "Make writes idempotent",
	}
	detail := &forge.PRDetail{
		Repo: review.Repo, Number: 1, HeadSHA: review.HeadSHA, Title: review.Title,
		Body:      "## Why\nThe description's reason.\n\n## Summary\n- keys",
		Files:     []forge.PRFile{{Path: "a.go", Patch: "@@ -1,2 +1,2 @@\n keep\n-gone\n+came\n"}},
		CheckRuns: []forge.CheckRun{{Name: "test", State: forge.ChecksFailing}, {Name: "lint", State: forge.ChecksPassing}},
	}
	m.reviewsPR().cache.details = map[string]*forge.PRDetail{prDetailKey(review): detail}
	return review, detail
}

// Entering a review shows why the change exists, the brief, the checks and
// the diff in one first screen, and the GitHub link is clickable.
func TestReviewLandingShowsWhyBriefAndDiffOnTheFirstScreen(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 120, 40
	review, _ := landingReview(m)
	review.Brief = &store.PRBrief{
		Repo: review.Repo, Number: 1, HeadSHA: review.HeadSHA,
		Intent: "The briefing's reason.", Summary: "Writes carry a key.", Relevance: store.RelevanceLive,
		Risks: "A retried write could still race.", NextStep: "Approve once test passes.",
	}
	m.openReview(review)
	if tab := m.reviewsPR().page.tab; tab != tabBrief {
		t.Fatalf("a review opened on tab %d; want the Review tab", tab)
	}
	raw := m.frame()
	screen := ansi.Strip(raw)
	for _, want := range []string{
		"The briefing's reason.", "from the briefing", "Writes carry a key.", "A retried write could still race.",
		"Approve once test passes.", "failing test", "Files changed 1", "+came",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("first screen lacks %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "The description's reason.") {
		t.Errorf("the description's reason showed over the brief's:\n%s", screen)
	}
	if !strings.Contains(raw, "\x1b]8;;https://github.com/example/app/pull/1/files") {
		t.Error("the Open on GitHub line is not a clickable link")
	}
}

// With no brief yet, the description's Why stands in and the page says the
// briefing has not been written.
func TestReviewLandingReadsTheDescriptionWithNoBrief(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 120, 40
	review, _ := landingReview(m)
	m.openReview(review)
	screen := ansi.Strip(m.frame())
	for _, want := range []string{"The description's reason.", "from the description", "Briefing ", "+came"} {
		if !strings.Contains(screen, want) {
			t.Errorf("first screen lacks %q:\n%s", want, screen)
		}
	}
}

func TestReviewAutoOpenOpensTheDiffOnlyWhenOn(t *testing.T) {
	m := buildModel(t)
	review, _ := landingReview(m)
	if cmd := m.autoOpenDiff(review); cmd != nil {
		t.Fatal("the diff opened on GitHub with the setting off")
	}
	m.reviewAutoOpen = true
	var opened []string
	openBrowser = func(url string) error { opened = append(opened, url); return nil }
	t.Cleanup(func() { openBrowser = defaultOpenBrowser })
	cmd := m.autoOpenDiff(review)
	if cmd == nil {
		t.Fatal("the diff did not open on GitHub with the setting on")
	}
	if msg, ok := cmd().(browserOpenMsg); !ok || msg.target != review.URL+"/files" {
		t.Fatalf("auto-open = %#v; want the pull request's files page", msg)
	}
}

// A question asked on the page goes to the review session, and its answer
// shows on the page, not in the session's chat.
func TestReviewAskAnswersOnThePage(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 120, 40
	review := prepareTestBriefing(t, m)
	m.openPullRequest(review)
	page := m.reviewPage()
	if cmd := m.askReviewSession(page, "Does a retry race?"); cmd == nil {
		t.Fatalf("the question was not sent: %s", m.errBar.text)
	}
	asks := m.reviewsPR().cache.asks[reviewPRName(review)]
	if len(asks) != 1 || asks[0].sessionID != review.SessionID || asks[0].failed != "" {
		t.Fatalf("asks = %+v; want one question to the review session", asks)
	}
	if screen := ansi.Strip(m.frame()); !strings.Contains(screen, "You asked: Does a retry race?") || !strings.Contains(screen, "answering…") {
		t.Fatalf("the page does not show the question waiting:\n%s", screen)
	}

	reviewAnswerReadable = func(store.Session) bool { return true }
	reviewSessionAnswer = func(_ store.Session, q string) string { return "No: the key is taken first. (" + q + ")" }
	t.Cleanup(func() {
		reviewAnswerReadable = func(sess store.Session) bool { return sess.Tool == "claude" && sess.AgentSessionID != "" }
		reviewSessionAnswer = defaultReviewSessionAnswer
	})
	for i := range m.sessions {
		if m.sessions[i].ID == review.SessionID {
			m.sessions[i].Status = status.Finished
		}
	}
	runAnswerReads(m, m.pollReviewAnswers())
	if screen := ansi.Strip(m.frame()); !strings.Contains(screen, "No: the key is taken first.") {
		t.Fatalf("the answer is not on the page:\n%s", screen)
	}
}

// runAnswerReads applies the answers a poll read, leaving its next tick unrun.
func runAnswerReads(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, sub := range msg {
			runAnswerReads(m, sub)
		}
	case reviewAnswerMsg:
		m.finishReviewAnswer(msg)
	}
}
