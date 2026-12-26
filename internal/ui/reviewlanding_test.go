package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestPRIntentReadsTheWhyElseTheOpeningParagraph(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"why section", "Intro line.\n\n## Why\nRetries double-charge.\nIt cost a refund.\n\n## Summary\n- keys", "Retries double-charge.\nIt cost a refund."},
		{"why with colon, deeper heading dropped", "# Why:\nBecause.\n### Detail\nMore.\n# Summary\nx", "Because.\nMore."},
		{"opening paragraph", "Retries reuse the key\nso writes land once.\n\nSecond paragraph.", "Retries reuse the key so writes land once."},
		{"a fence inside a comment is not code", "<!--\n```\nhint\n```\n-->\nThe real reason.", "The real reason."},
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

	// An answered question is not a decision: the review stays queued.
	if err := m.reloadReviewRequests(); err != nil {
		t.Fatal(err)
	}
	showBoth(m)
	if got := m.queuedReview(review); got.State != review.State || !slices.Contains(reviewDrain(m), "#7") {
		t.Fatalf("after an answer the review is %q with drain %v; want it still %q and queued", got.State, reviewDrain(m), review.State)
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

// Enter, a click and a double-click on a prepared review all land on its
// page, not in the agent chat; s still opens the chat.
func TestOpeningAReviewRowLandsOnItsPage(t *testing.T) {
	for _, how := range []string{"enter", "click", "double-click"} {
		t.Run(how, func(t *testing.T) {
			m := buildModel(t)
			m.width, m.height = 132, 28
			review := prepareTestBriefing(t, m)
			if how == "enter" {
				m.handleKey(enterKey())
			} else {
				m.viewListFrame()
				row := -1
				for y, id := range m.railHit.reviews {
					if id == reviewKey(review) {
						row = y
					}
				}
				if row < 0 {
					t.Fatal("the review has no row to click")
				}
				click := tea.MouseClickMsg{X: m.railHit.x, Y: row + m.listChromeRows(), Button: tea.MouseLeft}
				m.handleMouse(click)
				if how == "double-click" {
					m.handleMouse(click)
				}
			}
			if m.mode == modeFocus || !m.reviewPageOpen() || m.reviewPage().review.Number != review.Number {
				t.Fatalf("%s left mode %v with page open %v; want the review page", how, m.mode, m.reviewPageOpen())
			}
			if tab := m.reviewPage().tab; tab != tabBrief {
				t.Fatalf("%s opened tab %d; want the Review tab", how, tab)
			}
			m.handleKey(key("s"))
			if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
				t.Fatalf("s from the page left mode %v; want the review chat", m.mode)
			}
		})
	}
}

// Two questions asked back to back are each matched to the reply that
// followed their own prompt, so the first is not left waiting.
func TestAnswerToMatchesEachQuestionToItsOwnReply(t *testing.T) {
	line := func(role, text string) string {
		if role == "user" {
			return `{"type":"user","message":{"role":"user","content":"` + text + `"}}` + "\n"
		}
		return `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	}
	path := filepath.Join(t.TempDir(), "conv.jsonl")
	body := line("user", "Q: is the retry safe?") + line("assistant", "Yes, it is keyed.") +
		line("user", "Q: what about the lock?")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	delta, err := convo.Since(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := answerTo(delta, "is the retry safe?"); got != "Yes, it is keyed." {
		t.Errorf("first question's answer = %q", got)
	}
	if got := answerTo(delta, "what about the lock?"); got != "" {
		t.Errorf("second question read %q before its reply", got)
	}
}

func TestPRSectionsReadEachSectionWhateverItsHeading(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       [prSectionCount]string
	}{
		{"house headings", "## Why\nW.\n## Summary\n- S\n## Risks\nR.\n## Tradeoffs\nT.\n## Test plan\n- [x] go test",
			[prSectionCount]string{"W.", "- S", "R.", "T.", "- [x] go test"}},
		{"levels, case, colons and variants", "# WHY:\nW.\n### What changed\nS.\n# risks\nR.\n#### Trade-offs:\nT.\n## Testing\nran it",
			[prSectionCount]string{"W.", "S.", "R.", "T.", "ran it"}},
		{"bold labels", "**Why:** W.\n\n**Summary**\nS.\n\n**Risks:** none\n\n**What** it does is fine.",
			[prSectionCount]string{"W.", "S.", "none\n\n**What** it does is fine."}},
		{"an unknown heading ends the section above it", "## Risks\nR.\n## Screenshots\nimg\n### Tradeoffs\nT.",
			[prSectionCount]string{"", "", "R.", "T."}},
		{"a deeper unknown heading stays inside", "## Test plan\n### Unit\n- [ ] a\n## Notes\nx",
			[prSectionCount]string{"", "", "", "", "- [ ] a"}},
		{"comments and code are not headings", "<!--\n## Risks\n-->\n## Summary\n```\n## Risks\n```",
			[prSectionCount]string{"", "```\n## Risks\n```"}},
		{"a fence inside a comment is not code", "## Risks\n<!--\n```\nTemplate risk.\n```\n-->\nR.\n```\n<!-- kept -->\n```",
			[prSectionCount]string{"", "", "R.\n```\n<!-- kept -->\n```"}},
		{"a sparse description", "Just a fix.", [prSectionCount]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prSections(tc.body); got != tc.want {
				t.Errorf("prSections = %q; want %q", got, tc.want)
			}
		})
	}
}

// landingRows is the Review tab's text above the diff, one string per row.
func landingRows(m *Model, r store.ReviewRequest, width int) string {
	got := landingText(m, r, width)
	if at := strings.Index(got, "── Files changed"); at >= 0 {
		got = got[:at]
	}
	return got
}

// Every section shows with its label: the description's text when it has
// one, a quiet "not in this PR's description" when it does not.
func TestReviewLandingShowsFiveSectionsFromTheDescription(t *testing.T) {
	m := buildModel(t)
	review, detail := landingReview(m)
	detail.Body = "## Why\nRetries double-charge.\n\n## Summary\n- Writes carry a key.\n\n## Risks\nA cold cache is slower."
	got := landingRows(m, review, 100)
	for _, want := range []string{
		"Retries double-charge.", "Summary    • Writes carry a key.", "Risks      A cold cache is slower.",
		"Tradeoffs  not in this PR's description", "Test plan  not in this PR's description",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("landing lacks %q:\n%s", want, got)
		}
	}
	for _, l := range m.reviewsPR().landingBody(100).lines {
		if strings.Contains(spanText(l), sectionMissing) && l[len(l)-1].Tone != toneDim {
			t.Errorf("a missing section is not muted: %#v", l)
		}
	}

	detail.Body = "Just a fix."
	got = landingRows(m, review, 100)
	for _, label := range []string{"Summary", "Risks", "Tradeoffs", "Test plan"} {
		if !strings.Contains(got, label+spaces(prSectionLabelWidth-len(label))+sectionMissing) {
			t.Errorf("a sparse description hid %s:\n%s", label, got)
		}
	}
}

// Before the description arrives every section says it is loading rather
// than missing.
func TestReviewLandingSaysTheSectionsAreLoading(t *testing.T) {
	m := buildModel(t)
	review, _ := landingReview(m)
	m.reviewsPR().cache.details = map[string]*forge.PRDetail{}
	got := landingRows(m, review, 100)
	for _, label := range prSectionLabels {
		if !strings.Contains(got, label+spaces(prSectionLabelWidth-len(label))+"the description is still loading") {
			t.Errorf("%s does not say the description is loading:\n%s", label, got)
		}
	}
	if strings.Contains(got, sectionMissing) {
		t.Errorf("a loading description read as missing:\n%s", got)
	}
}

// A summary stops at 8 lines and a test plan at 5, each cut marked where it
// falls and pointed to the whole description; the test plan still keeps
// every unchecked task. Risks and tradeoffs are never cut.
func TestReviewLandingCapsSectionsButKeepsUncheckedTasks(t *testing.T) {
	m := buildModel(t)
	review, detail := landingReview(m)
	var summary, risks, tradeoffs strings.Builder
	for i := 1; i <= 12; i++ {
		n := strconv.Itoa(i)
		summary.WriteString("- s" + n + "\n")
		risks.WriteString("- r" + n + "\n")
		tradeoffs.WriteString("- t" + n + "\n")
	}
	detail.Body = "## Summary\n" + summary.String() + "\n## Risks\n" + risks.String() +
		"\n## Tradeoffs\n" + tradeoffs.String() + "\n## Test plan\n" +
		"- [x] a\n- [x] b\n- [x] c\n- [x] d\n- [x] e\n- [x] f\n- [ ] load test\n- [ ] staging run"
	got := landingRows(m, review, 100)
	for _, cut := range []string{"• s9", "✓ f"} {
		if strings.Contains(got, cut) {
			t.Errorf("a long section was not capped: %q shows\n%s", cut, got)
		}
	}
	for _, want := range []string{"• s8…", "✓ e…", "• r12\n", "• t12\n", "[ ] load test\n", "[ ] staging run\n",
		"the whole description on Conversation"} {
		if !strings.Contains(got, want) {
			t.Errorf("landing lacks %q:\n%s", want, got)
		}
	}
}

// A task written over several lines is one task: past the cap, an unchecked
// one keeps the instruction on its continuation lines.
func TestSectionItemsJoinATasksContinuationLines(t *testing.T) {
	items := sectionItems("- [x] a\n- [ ] On staging:\n  run the load test\n- [x] b\n\nAfter.")
	want := []sectionItem{
		{text: "✓ a"}, {text: "[ ] On staging: run the load test", unchecked: true}, {text: "✓ b"}, {text: "After."},
	}
	if !slices.Equal(items, want) {
		t.Fatalf("sectionItems = %#v; want %#v", items, want)
	}
	rows, _ := sectionRows("Test plan", "- [x] a\n- [x] b\n- [x] c\n- [x] d\n- [x] e\n- [x] f\n- [ ] On staging:\n  run the load test", 100, prSectionCaps[sectionTestPlan])
	var text []string
	for _, row := range rows {
		text = append(text, spanText(row))
	}
	if got := strings.Join(text, "\n"); !strings.Contains(got, "[ ] On staging: run the load test") {
		t.Errorf("the capped test plan dropped the task's instruction:\n%s", got)
	}
}

// The brief's risks are the reviewer's and the description's the author's:
// both show, each under its own label.
func TestReviewLandingKeepsTheReviewersRisksApartFromTheAuthors(t *testing.T) {
	m := buildModel(t)
	review, detail := landingReview(m)
	detail.Body = "## Risks\nThe author's worry."
	review.Brief = &store.PRBrief{
		Repo: review.Repo, Number: 1, HeadSHA: review.HeadSHA, Summary: "s", Relevance: store.RelevanceLive,
		Risks: "The reviewer's worry.", NextStep: "n",
	}
	m.reviews = []store.ReviewRequest{review}
	got := landingRows(m, review, 100)
	for _, want := range []string{"Risks      The author's worry.", "Reviewer's risks: The reviewer's worry."} {
		if !strings.Contains(got, want) {
			t.Errorf("landing lacks %q:\n%s", want, got)
		}
	}
}
