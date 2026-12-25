package ui

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func prepareTestBriefing(t *testing.T, m *Model) store.ReviewRequest {
	t.Helper()
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m.cfg.Integrations.Reviews.Tool = "claude"
	m.cfg.Integrations.Reviews.Directory = t.TempDir()
	m.cfg.Integrations.Reviews.Prompt = "Brief me on {head}"
	m.reviewQueue, m.reviewsTab = true, true
	ask := store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", TriggeredAt: time.Now(),
	}
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{ask}, time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := m.launchReview(ask)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.AttachReviewSession(ask.Repo, ask.Number, id, ask.HeadSHA, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.reloadReviewRequests(); err != nil {
		t.Fatal(err)
	}
	m.rebuildRows()
	for i := range m.sessions {
		if m.sessions[i].ID == id {
			m.sessions[i].Status = status.Finished
			break
		}
	}
	return m.reviews[0]
}

func ingestTestBriefingHead(t *testing.T, m *Model, ask store.ReviewRequest, head string) {
	t.Helper()
	ask.HeadSHA = head
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{ask}, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.finishReviews(ingested(m, 1, 0))
}

// ingested is what an ingest that found found asks and added added of them
// answers with: the queue read back from the store, as its command reads it.
func ingested(m *Model, found, added int) reviewsMsg {
	return reviewsMsg{
		health: forge.Health{OK: true}, found: found, added: added,
		reviews: readReviews(m.store, m.reviewsClockOf(), true),
	}
}

func TestReviewChatKeepsActionsInFocus(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)

	m.handleKey(key("ctrl+k"))
	if slices.ContainsFunc(m.quickActionEntries(), func(entry quickActionEntry) bool {
		return entry.action == keymap.ReviewDismiss || entry.action == keymap.ReviewView
	}) {
		t.Fatal("the list palette shows commands for the selected review")
	}
	m.handleKey(key("esc"))
	m.handleKey(key("ctrl+alt+]"))
	m.handleKey(enterKey())
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID || !m.onReviewsTab() {
		t.Fatalf("Enter should focus the prepared chat in Reviews, got mode %v and session %q", m.mode, m.cursorSessionID())
	}
	if slices.ContainsFunc(m.listedSessions(), func(sess store.Session) bool { return sess.ID == review.SessionID }) {
		t.Fatal("the review chat is listed in Sessions")
	}
	m.width, m.height = 132, 28
	frame := ansi.Strip(m.viewListFrame())
	if !strings.Contains(frame, review.Repo+"#7") || !strings.Contains(frame, "Review chat") {
		t.Fatal("the chat pane should identify the pull request")
	}
	if m.previewBodyOffset != m.listBodyHeight()-m.previewPaneHeight() {
		t.Fatal("the mirrored pane should leave room for the review header")
	}
	m.handleKey(key("ctrl+k"))
	if m.mode != modeQuickActions || !strings.Contains(m.viewQuickActions(), "View pull request details") {
		t.Fatal("the focused chat did not open review Quick Actions")
	}
	m.handleKey(key("esc"))
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatal("closing Quick Actions did not return to the same chat")
	}

	m.handleKey(key("ctrl+k"))
	m.handleKey(enterKey())
	if !m.reviewPageOpen() || m.reviewPage().review.Number != review.Number {
		t.Fatal("Quick Actions did not open details for the focused review")
	}
	m.handleKey(key("s"))
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatal("opening the chat from details did not reuse the prepared session")
	}
	m.handleKey(key("ctrl+]"))
	if m.onReviewsTab() || m.mode != modeList {
		t.Fatal("switching tabs from review chat did not open Sessions")
	}
	m.handleKey(key("ctrl+]"))
	if selected, ok := m.selectedReview(); !m.reviewPageOpen() || !ok || selected.Number != review.Number {
		t.Fatal("returning to Reviews did not restore the same pull request page")
	}
}

func TestLastPaneReturnsToReviewChat(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	m.handleKey(enterKey())
	m.handleKey(key("ctrl+]"))
	setStatus(t, m, review.SessionID, status.Working)
	m.statusesAsOf = m.now()
	m.openCleared()
	if m.mode != modeCleared {
		t.Fatal("expected Inbox Zero before returning to the last pane")
	}
	m.handleKey(key("ctrl+l"))
	if m.mode != modeFocus || !m.onReviewsTab() || m.cursorSessionID() != review.SessionID {
		t.Fatal("Last Pane should reopen the review chat in Reviews")
	}
}

func TestCombinedViewsSwitchQueues(t *testing.T) {
	m := smartFleet(t, smartSess("ordinary", status.Waiting, time.Minute))
	m.width, m.height = 132, 28
	m.reviewQueue = true
	first, second := reviewAsk(11, time.Hour), reviewAsk(12, time.Minute)
	m.reviews = []store.ReviewRequest{first, second}

	m.handleKey(key("ctrl+alt+]"))
	if !m.combinedViews || m.onReviewsTab() {
		t.Fatal("combined view should keep Sessions selected")
	}
	m.viewListFrame()

	reviewRow := -1
	for row, id := range m.railHit.reviews {
		if id == reviewKey(second) {
			reviewRow = row
			break
		}
	}
	sessionRow := slices.Index(m.railHit.sessions, "ordinary")
	if reviewRow < 0 || sessionRow < 0 {
		t.Fatal("both queues should have selectable rows")
	}
	clickRow := func(row int) {
		m.handleMouse(tea.MouseClickMsg{X: m.railHit.x, Y: row + m.listChromeRows(), Button: tea.MouseLeft})
	}
	clickRow(reviewRow)
	if review, ok := m.selectedReview(); !m.onReviewsTab() || !ok || reviewKey(review) != reviewKey(second) {
		t.Fatal("clicking a review should switch to Reviews and select that pull request")
	}
	clickRow(sessionRow)
	if !m.combinedViews || m.onReviewsTab() || m.cursorSessionID() != "ordinary" {
		t.Fatal("clicking a session should switch to Sessions and select that session")
	}
	m.handleKey(key("ctrl+]"))
	m.handleKey(key("ctrl+alt+]"))
	if review, ok := m.selectedReview(); m.combinedViews || !m.onReviewsTab() || !ok || reviewKey(review) != reviewKey(second) {
		t.Fatal("switching to Reviews and closing the combined view should preserve the selected review")
	}
}

func TestReviewStartRefreshesAStaleBriefing(t *testing.T) {
	for _, surface := range []string{"queue", "pull request page"} {
		t.Run(surface, func(t *testing.T) {
			m := buildModel(t)
			old := prepareTestBriefing(t, m)
			if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, "briefing failed") {
				t.Fatalf("review row for a finished session with no brief = %q; want briefing failed", got)
			}
			if err := m.store.SetPRBrief(store.PRBrief{
				Repo: old.Repo, Number: old.Number, HeadSHA: old.HeadSHA, SessionID: old.SessionID,
				Summary: "Retries reuse the write's key.", Relevance: store.RelevanceLive,
			}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := m.reloadReviewRequests(); err != nil {
				t.Fatal(err)
			}
			old = m.reviews[0]
			if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, "briefing ready") {
				t.Fatalf("initial review row = %q; want briefing ready", got)
			}

			const head = "bbbbbbb"
			if surface == "queue" {
				ingestTestBriefingHead(t, m, old, head)
			} else {
				_ = m.openPullRequest(old)
				m.finishPullRequest(prDetailMsg{
					key: prDetailKey(old), previousHead: old.HeadSHA, health: forge.Health{OK: true},
					detail: &forge.PRDetail{Repo: old.Repo, Number: old.Number, HeadSHA: head},
				})
				var header strings.Builder
				for _, line := range m.reviewsPR().renderPage(100, 24) {
					for _, span := range line {
						header.WriteString(span.Text)
					}
				}
				if got := header.String(); !strings.Contains(got, "press s to refresh briefing") {
					t.Errorf("PR page = %q; want a refresh hint", got)
				}
			}
			if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, "briefing stale") || strings.Contains(got, "briefing ready") {
				t.Errorf("review row at %s = %q; want briefing stale", head, got)
			}
			if got := m.reviews[0]; got.SessionID != old.SessionID || got.SessionHead != old.HeadSHA {
				t.Fatalf("fetch replaced the old briefing: %+v", got)
			}

			open := enterKey()
			if surface == "pull request page" {
				open = key("s")
			}
			m.handleKey(open)
			got := m.reviews[0]
			if got.SessionID == old.SessionID || got.SessionHead != head || got.HeadSHA != head || got.State != store.ReviewStarted {
				t.Fatalf("after opening the chat, review = %+v; want a new session on %s", got, head)
			}
			if !m.tmux.Exists(old.SessionID) || !m.tmux.Exists(got.SessionID) {
				t.Fatal("refresh should keep the old session and launch a new one")
			}
			if sess, _ := m.reviewSession(got); sess == nil || !strings.Contains(sess.LaunchPrompt, "Brief me on "+head) {
				t.Fatal("the new session was not asked to brief the new head")
			}
			m.handleKey(key("ctrl+q"))
			m.handleKey(open)
			if m.mode != modeFocus || m.cursorSessionID() != got.SessionID {
				t.Fatal("starting again should reuse the current session")
			}
		})
	}
}

func TestReviewPageDoesNotRestoreAnOlderHeadAfterIngest(t *testing.T) {
	m := buildModel(t)
	old := prepareTestBriefing(t, m)
	_ = m.openPullRequest(old)
	ingestTestBriefingHead(t, m, old, "ccccccc")

	// The page request started on A and returned B after the queue learned C.
	m.finishPullRequest(prDetailMsg{
		key: prDetailKey(old), previousHead: old.HeadSHA, health: forge.Health{OK: true},
		detail: &forge.PRDetail{Repo: old.Repo, Number: old.Number, HeadSHA: "bbbbbbb"},
	})
	m.handleKey(tea.KeyPressMsg{Code: 's', Text: "s"})
	if got := m.reviews[0]; got.HeadSHA != "ccccccc" || got.SessionHead != "ccccccc" {
		t.Fatalf("after pressing s, review = %+v; want a new session on the ingested head", got)
	}
}

func TestReviewRefreshKeepsOldSessionIfLaunchFails(t *testing.T) {
	m := buildModel(t)
	old := prepareTestBriefing(t, m)
	ingestTestBriefingHead(t, m, old, "bbbbbbb")
	m.cfg.Integrations.Reviews.Directory = filepath.Join(t.TempDir(), "missing")

	m.handleKey(tea.KeyPressMsg{Code: 's', Text: "s"})
	got := m.reviews[0]
	if got.State != store.ReviewPending || got.SessionID != old.SessionID || got.SessionHead != old.HeadSHA ||
		!m.reviewsTab || !strings.Contains(m.errBar.text, "working directory does not exist") {
		t.Fatalf("failed refresh should keep the old attachment and report the error: review=%+v, reviews tab=%v, error=%q",
			got, m.reviewsTab, m.errBar.text)
	}
}

// queueTestReview puts one ask in the store and on the Reviews tab, the way an
// ingest would, without launching the briefing session.
func queueTestReview(t *testing.T, m *Model, r store.ReviewRequest) store.ReviewRequest {
	t.Helper()
	m.reviewQueue, m.reviewsTab = true, true
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{r}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.reloadReviewRequests(); err != nil {
		t.Fatal(err)
	}
	m.rebuildRows()
	return m.reviews[0]
}

// The review pane keeps its own action bar at the foot, always on: the queue
// entry and the sessions list are different screens and only one carries it.
func TestReviewPaneDocksAnAlwaysOnActionBar(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 120, 40
	queueTestReview(t, m, store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", TriggeredAt: time.Now(),
	})

	var pane strings.Builder
	for _, row := range m.contentLines(80, 20) {
		pane.WriteString(ansi.Strip(row.text) + "\n")
	}
	for _, want := range []string{"m merge", "t draft", "x remove"} {
		if !strings.Contains(pane.String(), want) {
			t.Fatalf("review pane lacks %q:\n%s", want, pane.String())
		}
	}

	m.reviewsTab = false
	for _, row := range m.contentLines(80, 20) {
		if strings.Contains(ansi.Strip(row.text), "m merge") {
			t.Fatal("the sessions pane kept the review action bar")
		}
	}
}

func TestReviewActionBarFollowsThePullRequestPageAndItsComposeBox(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue, m.reviewsTab = true, true
	review := store.ReviewRequest{Repo: "example/app", Number: 1, HeadSHA: "abc"}
	m.reviewsPR().cache.details = map[string]*forge.PRDetail{
		prDetailKey(review): {
			Repo: "example/app", Number: 1, HeadSHA: "abc", BaseRef: "main", Checks: forge.ChecksPassing,
		},
	}
	_ = m.openPullRequest(review)

	bar := strings.Join(m.reviewActionBar(120), "\n")
	for _, want := range []string{"merge", "draft", "remove", "approve", "changes", "comment"} {
		if !strings.Contains(bar, want) {
			t.Fatalf("page bar lacks %q:\n%s", want, bar)
		}
	}

	m.reviewPage().compose = &draftCompose{event: forge.ReviewApprove}
	bar = strings.Join(m.reviewActionBar(120), "\n")
	if !strings.Contains(bar, "submit") || !strings.Contains(bar, "cancel") {
		t.Fatalf("compose bar = %q; want its own keys", bar)
	}
}

func TestReviewMergeAsksBeforeLandingAndDismissesTheAsk(t *testing.T) {
	m := buildModel(t)
	ask := queueTestReview(t, m, store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", TriggeredAt: time.Now(),
	})

	_, _ = m.confirmMergeReview(ask)
	if m.mode != modeConfirmDelete || m.confirm.action != actionReviewMerge || m.confirm.review == nil {
		t.Fatalf("merge did not ask: mode=%v action=%q", m.mode, m.confirm.action)
	}
	if label := m.confirm.label; !strings.Contains(label, "Merge example/api#7") || !strings.Contains(label, "aaaaaaa") {
		t.Fatalf("confirm label = %q; want the pull request and the pinned head", label)
	}

	review := *m.confirm.review
	m.confirm = confirmTarget{}
	if _, _ = m.finishMerge(reviewMergedMsg{review: review}); len(m.reviews) != 0 {
		t.Fatalf("merged ask stayed in the queue: %+v", m.reviews)
	}
	if !strings.Contains(m.errBar.text, "merged example/api#7") {
		t.Fatalf("status = %q; want the merge reported", m.errBar.text)
	}
}

func TestReviewMergeRefusesADraft(t *testing.T) {
	m := buildModel(t)
	ask := queueTestReview(t, m, store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", Draft: true, TriggeredAt: time.Now(),
	})

	_, _ = m.confirmMergeReview(ask)
	if m.mode == modeConfirmDelete {
		t.Fatal("a draft opened a merge dialog")
	}
	if !strings.Contains(m.errBar.text, "draft") || !strings.Contains(m.errBar.text, "t") {
		t.Fatalf("status = %q; want the draft refusal and the key that clears it", m.errBar.text)
	}
}

func TestReviewDraftToggleUpdatesTheQueueAndThePage(t *testing.T) {
	m := buildModel(t)
	ask := queueTestReview(t, m, store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", TriggeredAt: time.Now(),
	})

	if _, _ = m.finishDraftToggle(reviewDraftToggledMsg{review: ask, draft: true}); !m.reviews[0].Draft {
		t.Fatalf("queue still reads %+v; want a draft", m.reviews[0])
	}

	// The page's fetched state, not the row's older copy, decides the
	// direction: this page already knows the pull request is a draft.
	review := m.reviews[0]
	m.reviewsPR().cache.details = map[string]*forge.PRDetail{
		prDetailKey(review): {Repo: review.Repo, Number: review.Number, HeadSHA: review.HeadSHA, Draft: true},
	}
	_ = m.openPullRequest(review)
	if cmd := m.toggleReviewDraft(review); cmd == nil {
		t.Fatal("the toggle did not start")
	}
	if !strings.Contains(m.errBar.text, "ready for review") {
		t.Fatalf("status = %q; want the page's draft to be marked ready", m.errBar.text)
	}
}

func TestReviewQueueAnswersMergeAndDraftKeys(t *testing.T) {
	m := buildModel(t)
	queueTestReview(t, m, store.ReviewRequest{
		Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1",
		Title: "Make writes idempotent", HeadSHA: "aaaaaaa", TriggeredAt: time.Now(),
	})

	m.handleKey(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if m.mode != modeConfirmDelete || m.confirm.action != actionReviewMerge {
		t.Fatalf("m on the queue: mode=%v action=%q", m.mode, m.confirm.action)
	}

	m.mode, m.confirm = modeList, confirmTarget{}
	if _, cmd := m.handleKey(tea.KeyPressMsg{Code: 't', Text: "t"}); cmd == nil {
		t.Fatal("t on the queue did not start the draft toggle")
	}
}
