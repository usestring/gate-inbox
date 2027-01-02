package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// reviewAsk is a pending ask somebody made age before smartNow, ingested
// at smartNow.
func reviewAsk(number int, age time.Duration) store.ReviewRequest {
	return store.ReviewRequest{Repo: "example/api", Number: number, Trigger: "requested",
		State: store.ReviewPending, TriggeredAt: smartNow.Add(-age), CreatedAt: smartNow}
}

// showBoth turns the review queue on and shows both queues, which is also
// what triage walks.
func showBoth(m *Model) {
	m.reviewQueue = true
	m.triageContent = triageContentBoth
}

// reviewDrain walks the queue the way successive handovers do, naming a
// review by its pull request number, "#1".
func reviewDrain(m *Model) []string {
	var handed []string
	left := ""
	tried := map[string]bool{}
	for {
		step, ok := m.nextTriageStep(left, tried)
		if !ok {
			return handed
		}
		tried[step.triedKey(m)] = true
		if step.isReview() {
			handed = append(handed, fmt.Sprintf("#%d", step.review.Number))
			continue
		}
		left = m.rows[step.row].sess.ID
		handed = append(handed, m.rows[step.row].sess.Name)
	}
}

// handedReview is whether triage has handed over pull request number: its
// page open on the Reviews tab, on the board rather than in a chat.
func handedReview(m *Model, number int) bool {
	return m.mode == modeList && m.onReviewsTab() && m.reviewPageOpen() &&
		m.reviewsPage.page.review.Number == number
}

// landBatchLook answers the review batch's live look for the backlog the way
// GitHub would, through the test board's canned answers, and takes the
// answer in.
func landBatchLook(t *testing.T, m *Model) {
	t.Helper()
	if m.livePRs == nil {
		t.Fatal("the board would ask GitHub: set m.livePRs")
	}
	updated, _ := m.Update(m.lookLive(batchTopUp, m.reviewBacklog())())
	*m = *updated.(*Model)
}

func TestATieredReviewGoesAheadOfEverySessionBelowItsTier(t *testing.T) {
	m := smartFleet(t,
		smartSess("asking", status.Waiting, 30*time.Minute),
		smartSess("done", status.Finished, time.Minute),
		smartSess("idle", status.Idle, time.Minute),
		smartSess("asleep", status.Hibernating, time.Minute),
		smartSess("crashed", status.Errored, time.Minute),
		smartSess("busy", status.Working, time.Minute),
	)
	showBoth(m)
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.triageDeferred = []string{"idle"}
	m.rebuildRows()

	// The tier leads the type and the state; the working row never comes
	// up, the errored one falls back behind live work, and the row skipped
	// this pass waits behind the error.
	if got, want := reviewDrain(m), []string{"#1", "asking", "done", "asleep", "crashed", "idle"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
}

func TestAnAssignedTierLeadsTheStateAcrossSessions(t *testing.T) {
	idle := smartSess("idle", status.Idle, 3*time.Hour)
	broken := smartSess("urgent-crashed", status.Errored, time.Hour)
	broken.Priority = priority.Urgent
	busy := smartSess("urgent-busy", status.Working, time.Minute)
	busy.Priority = priority.Urgent
	low := smartSess("low-asking", status.Waiting, time.Minute)
	low.Priority = priority.Low
	m := smartFleet(t, smartSess("asking", status.Waiting, time.Minute), idle, broken, busy, low)
	m.rebuildRows()
	// A working row, however urgent, is never handed over; a low tier sorts
	// after the rest, and an urgent error falls back behind all of it but is
	// still handed over.
	if got, want := reviewDrain(m), []string{"asking", "idle", "low-asking", "urgent-crashed"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
}

func TestAnUntieredReviewRanksWithAFinishedSessionByRecency(t *testing.T) {
	m := smartFleet(t,
		smartSess("asking", status.Waiting, 30*time.Minute),
		smartSess("fresh", status.Finished, time.Minute),
		smartSess("stale", status.Finished, 3*time.Hour),
		smartSess("idle", status.Idle, time.Minute),
	)
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Hour)}
	batchEveryReview(m)
	nothingToBrief(m)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking", "fresh", "#1", "stale", "idle"}; !slices.Equal(got, want) {
		t.Fatalf("smart drain = %v, want %v", got, want)
	}

	m.smartTriage = false
	m.triageOrder = triageOrderOldest
	m.rebuildRows()
	if got := reviewDrain(m); slices.Index(got, "#1") > slices.Index(got, "fresh") {
		t.Fatalf("oldest-first drain = %v: the review asked for before the fresh finish should come first", got)
	}
}

func TestEachReviewIsItsOwnTurnInTheQueue(t *testing.T) {
	m := smartFleet(t,
		smartSess("fresh", status.Finished, time.Minute),
		smartSess("stale", status.Finished, 3*time.Hour),
	)
	showBoth(m)
	newer, older := reviewAsk(1, 30*time.Minute), reviewAsk(2, 5*time.Hour)
	again := reviewAsk(1, 10*time.Minute)
	again.Trigger, again.TriggerID = "rerequested", "2"
	m.reviews = []store.ReviewRequest{older, newer, again}
	batchEveryReview(m)
	nothingToBrief(m)
	m.rebuildRows()
	// Two asks on one pull request are one turn, and the sessions between
	// the reviews keep their place.
	if got, want := reviewDrain(m), []string{"fresh", "#1", "stale", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}

	if got, want := len(m.triageUpcoming("", 3)), 3; got != want {
		t.Fatalf("upcoming holds %d items, want %d", got, want)
	}
	if ahead := m.triageUpcoming("", 2); !ahead[1].isReview() || ahead[1].review.Number != 1 {
		t.Fatalf("upcoming = %v, want the session then review #1", ahead)
	}
}

func TestShowingOneQueueWalksOnlyThatQueue(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	m.reviewQueue = true
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.rebuildRows()

	if got, want := reviewDrain(m), []string{"asking"}; !slices.Equal(got, want) {
		t.Fatalf("showing sessions: drain = %v, want %v", got, want)
	}
	m.toggleCombinedViews()
	if !m.showsBoth() || m.triageContent != triageContentBoth {
		t.Fatalf("show both left content %q", m.triageContent)
	}
	if got, want := reviewDrain(m), []string{"#1", "asking"}; !slices.Equal(got, want) {
		t.Fatalf("showing both: drain = %v, want %v", got, want)
	}
	if err := m.store.SetSetting(reviewQueueSetting, "on"); err != nil {
		t.Fatal(err)
	}
	m.store.FlushWrites()
	restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
	if !restored.showsBoth() {
		t.Fatal("reopening the board lost the combined view")
	}

	m.toggleReviewsTab()
	m.toggleCombinedViews()
	if m.showsBoth() || !m.onReviewsTab() || m.triageContent != triageContentReviews {
		t.Fatalf("showing Reviews alone left content %q", m.triageContent)
	}
	m.toggleReviewsTab()
	if m.onReviewsTab() || m.triageContent != triageContentSessions {
		t.Fatalf("switching to Sessions alone left content %q", m.triageContent)
	}
	restored = New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
	if restored.showsBoth() || restored.triageContent != triageContentSessions {
		t.Fatalf("reopened board shows content %q, want sessions alone", restored.triageContent)
	}
}

func TestAnOlderBoardWalksWhatItShowed(t *testing.T) {
	for saved, want := range map[string]string{
		"":                    triageContentSessions,
		triageContentBoth:     triageContentSessions,
		triageContentSessions: triageContentSessions,
		triageContentReviews:  triageContentReviews,
	} {
		t.Run("saved "+saved, func(t *testing.T) {
			m := buildModel(t)
			if err := m.store.SetSetting(reviewQueueSetting, "on"); err != nil {
				t.Fatal(err)
			}
			if saved != "" {
				if err := m.store.SetSetting(triageContentSetting, saved); err != nil {
					t.Fatal(err)
				}
			}
			restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
			if restored.triageContent != want || restored.showsBoth() {
				t.Fatalf("content = %q, shows both %t; want %q shown alone", restored.triageContent, restored.showsBoth(), want)
			}
		})
	}
}

func TestOldestTriageHonorsPriorityAcrossReviewsAndSessions(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	showBoth(m)
	m.smartTriage = false
	m.triageOrder = triageOrderOldest
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"#1", "asking"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
}

func TestTriageWidensTheGroupBeforeHandingOverReviews(t *testing.T) {
	asking := smartSess("asking", status.Waiting, 30*time.Minute)
	asking.Group = "backend"
	m := smartFleet(t, asking)
	m.triageScope = asking.Group
	showBoth(m)
	m.cfg.Integrations.Reviews.Tool = "missing"
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.rebuildRows()

	if got, want := reviewDrain(m), []string{"asking"}; !slices.Equal(got, want) {
		t.Fatalf("scoped drain = %v, want %v", got, want)
	}
	m.advanceTriage(asking.ID)
	if m.triageScope != "" || !m.reviewPageOpen() {
		t.Fatalf("after the group drained, scope = %q, details open = %t; want the whole board and the review details fallback", m.triageScope, m.reviewPageOpen())
	}
}

// Deciding on a review closes its ask, which takes it out of the drain; a
// later ask on the same pull request brings it back.
func TestADecidedReviewLeavesTheDrainAndANewAskReturns(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, 2*time.Hour)}
	batchEveryReview(m)
	m.reviews[0].State = store.ReviewDismissed
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("after #1 was decided: drain = %v, want %v", got, want)
	}

	later := reviewAsk(1, time.Minute)
	later.Trigger, later.TriggerID = "rerequested", "2"
	later.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, later)
	batchEveryReview(m)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking", "#1", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("after a new ask on #1: drain = %v, want %v", got, want)
	}
}

func TestAReviewTakesATierOfItsOwn(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute)}
	batchEveryReview(m)
	if _, err := m.store.UpsertReviewRequests(m.reviews, smartNow); err != nil {
		t.Fatal(err)
	}
	m.rebuildRows()
	m.reviewsTab = true
	m.cycleReviewPriority(m.reviews[0])
	if got := m.reviews[0].Priority; got == priority.Unset {
		t.Fatal("p on a review with no session set no tier")
	}
	if got, want := reviewDrain(m), []string{"#1", "asking"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
	m.store.FlushWrites()
	open, err := m.store.OpenReviewRequests()
	if err != nil || len(open) != 1 || open[0].Priority != m.reviews[0].Priority {
		t.Fatalf("stored asks = %+v, %v; want the tier kept", open, err)
	}
	if head := m.reviewTabLines(80, 4)[0].text; !strings.Contains(head, m.reviews[0].Priority.Glyph()) {
		t.Fatal("the review row does not show its tier")
	}
}

func TestStartedChatsQueueThroughTheReviewsTab(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	started := reviewAsk(1, 3*time.Hour)
	started.State = store.ReviewStarted
	started.SessionID = "asking"
	showBoth(m)
	m.reviews = []store.ReviewRequest{started}
	batchEveryReview(m)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"#1"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v: a started chat queues through Reviews", got, want)
	}
}

// Triage hands a review over as its page on the Reviews tab, even with its
// chat prepared: the chat keeps working behind the page and never takes the
// screen.
func TestTriageHandsOverTheReviewPage(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	showBoth(m)
	m.reviewsTab = false
	m.triage = true

	m.advanceTriage("")
	if !handedReview(m, review.Number) {
		t.Fatalf("triage left mode %v, Reviews tab %t, page open %t; want #%d's page", m.mode, m.onReviewsTab(), m.reviewPageOpen(), review.Number)
	}
	if tab := m.reviewPage().tab; tab != tabBrief {
		t.Fatalf("triage opened tab %d; want the Review tab with the why, brief and diff", tab)
	}
	if m.cursorSessionID() == review.SessionID && m.mode == modeFocus {
		t.Fatal("triage focused the review chat")
	}
	// Handed over is not dealt with: it waits until the operator acts on it,
	// but the walk onward from its page goes past it.
	if !m.reviewQueued(review) {
		t.Fatal("handing the review over took it out of the queue")
	}
	if step, ok := m.nextTriageStep(m.triageDrainFrom(), map[string]bool{}); ok && step.isReview() && prKey(step.review) == prKey(review) {
		t.Fatal("the walk onward from the review's page offers the same review")
	}
}

// pressReviewKey answers k the way the board does, dropping the commands it
// returns: opening a review's page fetches it from GitHub.
func pressReviewKey(t *testing.T, m *Model, k string) {
	t.Helper()
	updated, _ := m.handleKey(key(k))
	*m = *updated.(*Model)
}

func askNumbered(m *Model, number int) store.ReviewRequest {
	for _, r := range m.reviews {
		if r.Number == number {
			return r
		}
	}
	return store.ReviewRequest{}
}

// Moving on from a review without acting on it passes it over, as it does a
// session: the rest of the pass comes first, then the review again.
func TestASkippedReviewComesBackLaterInThePass(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, time.Minute))
	showBoth(m)
	m.triage = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute), reviewAsk(2, time.Hour)}
	batchEveryReview(m)
	m.rebuildRows()

	m.advanceTriage("")
	if !handedReview(m, 1) {
		t.Fatal("triage did not hand over #1 first")
	}
	pressReviewKey(t, m, "ctrl+.")
	if !handedReview(m, 2) {
		t.Fatalf("ctrl+. on #1's page left page open %t, Reviews tab %t; want #2's page", m.reviewPageOpen(), m.onReviewsTab())
	}
	if !m.reviewQueued(askNumbered(m, 1)) {
		t.Fatal("skipping #1 took it out of the queue")
	}
	pressReviewKey(t, m, "ctrl+.")
	if !handedReview(m, 1) {
		t.Fatal("the skipped #1 did not come back once the rest of the pass was done")
	}
	// Leaving the Reviews tab is passing over too: closing the page, then
	// the tab.
	pressReviewKey(t, m, "esc")
	pressReviewKey(t, m, "esc")
	if !handedReview(m, 2) {
		t.Fatal("leaving #1 by its tab did not move on to #2")
	}
}

// Skipping the last review ends the walk rather than handing the same review
// straight back, and inbox zero does not pull the operator back in for it.
func TestSkippingTheOnlyReviewEndsTheWalk(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, time.Minute))
	showBoth(m)
	m.triage = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute)}
	batchEveryReview(m)
	m.rebuildRows()

	m.advanceTriage("")
	pressReviewKey(t, m, "ctrl+.")
	if m.reviewPageOpen() || m.onReviewsTab() {
		t.Fatal("skipping the only review handed it straight back")
	}
	if m.triagePickupCmd() != nil {
		t.Fatal("inbox zero would pull the operator back in for the review they skipped")
	}
	if !m.reviewsWaiting() {
		t.Fatal("the skipped review left the queue")
	}
}

// Asking a review's chat about the pull request is not deciding on it: the
// review stays in the batch and in the drain until it is approved, sent back,
// commented on, merged, removed or closed.
func TestAQuestionOnAReviewChatKeepsTheReviewQueued(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, time.Minute))
	showBoth(m)
	chat := reviewAsk(1, time.Minute)
	chat.State, chat.SessionID = store.ReviewStarted, "review-chat"
	m.reviews = []store.ReviewRequest{chat, reviewAsk(2, time.Hour)}
	batchEveryReview(m)
	m.rebuildRows()

	m.answerLanded(pendingLanding{
		sess: store.Session{ID: "review-chat"}, via: extension.OperatorPane,
		text: "why does this change the retry limit?", armed: time.Now(), probe: &landingProbe{},
	})
	if !m.inReviewBatch(chat) {
		t.Fatal("a question on the review chat took the review out of the batch")
	}
	if got, want := reviewDrain(m), []string{"#1", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("after a question on the chat: drain = %v, want %v", got, want)
	}
}

func TestTriageFallsBackToDetailsWhenChatIsUnavailable(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, 30*time.Minute))
	m.cfg.Integrations.Reviews.Tool = "missing"
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, time.Hour)}
	batchEveryReview(m)
	// Both decided on already: only the third waits.
	m.reviews[0].State, m.reviews[1].State = store.ReviewDismissed, store.ReviewDismissed
	fresh := reviewAsk(3, time.Minute)
	fresh.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, fresh)
	batchEveryReview(m)
	m.rebuildRows()

	m.advanceTriage("")
	if !m.reviewPageOpen() {
		t.Fatal("the drain did not fall back to pull request details")
	}
	if m.reviewsCursor != 2 {
		t.Fatalf("tab cursor = %d, want 2: the ask the drain had not handed over yet", m.reviewsCursor)
	}

	m.leaveReviewsTab(true)
	if m.onReviewsTab() {
		t.Fatal("leaving the tab with nothing else waiting stayed on it")
	}
	// Leaving passes the review over for the pass; it does not handle it.
	if m.reviewDeferred(fresh) == 0 || !m.reviewQueued(fresh) {
		t.Fatalf("after leaving: deferred %d, queued %t; want passed over and still queued", m.reviewDeferred(fresh), m.reviewQueued(fresh))
	}
}

func TestInboxZeroPicksUpANewReview(t *testing.T) {
	m := drainedBoard(t)
	review := prepareTestBriefing(t, m)
	showBoth(m)
	m.reviewsTab = false
	m.Update(ingested(m, 1, 1))

	if !handedReview(m, review.Number) || m.triageResume {
		t.Fatalf("new ask left mode %v, page open %t, resuming %t", m.mode, m.reviewPageOpen(), m.triageResume)
	}
}

func TestInboxZeroKeepsADraftWhenAReviewArrives(t *testing.T) {
	m := drainedBoard(t)
	showBoth(m)
	m.cfg.Integrations.Reviews.Tool = "missing"
	m.typeInto(t, "draft")
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{reviewAsk(1, time.Minute)}, m.now()); err != nil {
		t.Fatal(err)
	}
	asks := ingested(m, 1, 1)
	m.Update(asks)

	if got := m.form.prompt.input.Value(); m.mode != modeCleared || m.onReviewsTab() || got != "draft" {
		t.Fatalf("new ask left mode %v, Reviews tab %t and prompt %q, want the Inbox Zero draft", m.mode, m.onReviewsTab(), got)
	}

	m.Update(key("esc"))
	m.Update(asks)
	if m.reviewPageOpen() {
		t.Fatal("the review opened before GitHub let it into the batch")
	}
	// Inbox zero waits for the next item, so the review opens once GitHub
	// answers and the batch takes it in.
	landBatchLook(t, m)
	if !handedReview(m, 1) {
		t.Fatalf("the admitted review did not open after dismissing the prompt: mode %v, page open %t", m.mode, m.reviewPageOpen())
	}
}

func TestTheReviewQueueStaysOffWhileItsExperimentIsOff(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	m.reviewQueue = false
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour)}
	m.rebuildRows()
	m.toggleReviewsTab()
	if m.onReviewsTab() {
		t.Fatal("the Reviews tab opened with the experiment off")
	}
	if got := reviewDrain(m); slices.Contains(got, "reviews") {
		t.Fatalf("drain = %v: the Reviews tab queued with the experiment off", got)
	}
	if cmd := m.ingestReviews(); cmd != nil || m.reviewsFetching {
		t.Fatal("the ingest key fetched reviews with the experiment off")
	}
}

// The review batch is the board's own and starts empty, so a review is handed
// over at startup once GitHub has let it into the batch.
func TestTriageStartupOpensThePreparedReviewOnceItIsInTheBatch(t *testing.T) {
	for _, content := range []string{triageContentBoth, triageContentReviews} {
		t.Run(content, func(t *testing.T) {
			initial := buildModel(t)
			review := prepareTestBriefing(t, initial)
			for setting, value := range map[string]string{
				triageSetting:      "on",
				reviewQueueSetting: "on",
				triageViewSetting:  content,
			} {
				if err := initial.store.SetSetting(setting, value); err != nil {
					t.Fatal(err)
				}
			}
			m := New(initial.cfg, initial.store, initial.tmux, initial.engine, initial.hooks, "test")
			m.livePRs = liveOpen
			m.Update(refreshMsg{sessions: initial.sessions, listedAt: m.now()})
			landBatchLook(t, m)
			if !handedReview(m, review.Number) {
				t.Fatalf("startup landed in mode %v, page open %t; want #%d's page", m.mode, m.reviewPageOpen(), review.Number)
			}
			if m.triageStartupEnter {
				t.Fatal("startup left itself armed to hand over again")
			}
			if step, ok := m.nextTriageStep(m.triageDrainFrom(), map[string]bool{}); ok && step.isReview() && prKey(step.review) == prKey(review) {
				t.Fatal("startup left the same review ready to hand over again")
			}
		})
	}
}

func TestTriageStartupPicksUpAReviewArrivingAfterInboxZero(t *testing.T) {
	m := buildModel(t)
	m.triage, m.triageStartupEnter, m.reviewQueue, m.reviewsTab = true, true, true, true
	m.triageContent = triageContentReviews
	m.Update(refreshMsg{listedAt: m.now()})
	if m.mode != modeCleared || !m.triageResume {
		t.Fatal("an empty startup should wait for the next review")
	}
	m.typeInto(t, "draft")
	if _, cmd := m.handleClearedKey(key("ctrl+alt+p")); cmd == nil || !m.reviewsFetching {
		t.Fatal("the fetch shortcut should work from inbox zero")
	}

	review := prepareTestBriefing(t, m)
	msg := ingested(m, 1, 1)
	m.Update(msg)
	if m.mode != modeForm || m.form.prompt.input.Value() != "draft" {
		t.Fatal("the new review should move the draft to the launch form")
	}
	m.Update(key("esc"))
	m.Update(workLoadedMsg{})
	if !handedReview(m, review.Number) {
		t.Fatal("the waiting queue did not pick up the prepared review")
	}
}

func TestBrowsingReviewsBeforeFirstPollCancelsStartupHandover(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	m.reviewsTab = false
	m.triage, m.triageStartupEnter = true, true

	m.Update(key("ctrl+]"))
	m.Update(refreshMsg{sessions: m.sessions, listedAt: m.now()})
	if m.mode != modeList || !m.onReviewsTab() || m.triageStartupEnter {
		t.Fatal("startup handover interrupted manual browsing")
	}

	m.Update(ingested(m, 1, 1))
	if !handedReview(m, review.Number) {
		t.Fatal("fetching a new review should open its page from the list")
	}
}

// With both shown, the rail marks the item triage hands over next, whichever
// kind it is, and only that one.
func TestTheRailMarksTheNextItemWithBothShown(t *testing.T) {
	m := smartFleet(t,
		smartSess("asking", status.Waiting, 30*time.Minute),
		smartSess("done", status.Finished, time.Minute),
	)
	showBoth(m)
	ask := reviewAsk(1, time.Hour)
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.rebuildRows()
	marked := func() []string {
		var lines []string
		for _, line := range strings.Split(railLinesText(m.railLines(60, 30)), "\n") {
			if strings.Contains(line, triageNextLabel) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	if got := marked(); len(got) != 1 || !strings.Contains(got[0], "asking") {
		t.Fatalf("marked rows = %q, want only the question", got)
	}

	m.cycleReviewPriority(m.reviews[0])
	if got := marked(); len(got) != 1 || strings.Contains(got[0], "asking") {
		t.Fatalf("marked rows = %q, want only the tiered review", got)
	}

	m.triageContent = triageContentSessions
	if got := marked(); len(got) != 0 {
		t.Fatalf("marked rows = %q with one queue shown, want none", got)
	}
}

// Handing over from a review's chat passes over the review too: it waits
// behind the rest of the pass instead of leaving the queue.
func TestHandingOverFromAReviewChatDefersTheReview(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	m.handleKey(key("ctrl+alt+]"))
	m.handleKey(key("s"))
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatalf("s should focus the review chat, got mode %v and session %q", m.mode, m.cursorSessionID())
	}
	m.triage = true
	m.handleKey(key("ctrl+."))
	r := m.reviews[0]
	if m.reviewDeferred(r) == 0 || !m.reviewQueued(r) {
		t.Fatalf("handing over from the chat: deferred %d, queued %v; want deferred and still waiting",
			m.reviewDeferred(r), m.reviewQueued(r))
	}
}
