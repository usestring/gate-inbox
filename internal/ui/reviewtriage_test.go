package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
	m.triageDeferred = []string{"idle"}
	m.rebuildRows()

	// The tier leads the type and the state; a pass deferral still holds
	// inside the tier, and the working row never comes up.
	if got, want := reviewDrain(m), []string{"#1", "asking", "done", "crashed", "asleep", "idle"}; !slices.Equal(got, want) {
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
	// An urgent error comes before an untiered question, but a working row,
	// however urgent, is never handed over; a low tier still sorts last.
	if got, want := reviewDrain(m), []string{"urgent-crashed", "asking", "idle", "low-asking"}; !slices.Equal(got, want) {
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
	m.rebuildRows()

	if got, want := reviewDrain(m), []string{"asking"}; !slices.Equal(got, want) {
		t.Fatalf("scoped drain = %v, want %v", got, want)
	}
	m.advanceTriage(asking.ID)
	if m.triageScope != "" || !m.reviewPageOpen() {
		t.Fatalf("after the group drained, scope = %q, details open = %t; want the whole board and the review details fallback", m.triageScope, m.reviewPageOpen())
	}
}

func TestAHandledReviewLeavesTheDrainAndANewAskReturns(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, 2*time.Hour)}
	m.rebuildRows()
	m.markReviewHandled(m.reviews[0])
	if got, want := reviewDrain(m), []string{"asking", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("after #1 was handled: drain = %v, want %v", got, want)
	}

	later := reviewAsk(1, time.Minute)
	later.Trigger, later.TriggerID = "rerequested", "2"
	later.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, later)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking", "#1", "#2"}; !slices.Equal(got, want) {
		t.Fatalf("after a new ask on #1: drain = %v, want %v", got, want)
	}
}

func TestAReviewTakesATierOfItsOwn(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute)}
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
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"#1"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v: a started chat queues through Reviews", got, want)
	}
}

func TestTriageHandsOverTheReviewChat(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	showBoth(m)
	m.reviewsTab = false
	m.triage = true
	m.autoProceed = true

	m.advanceTriage("")
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID || !m.onReviewsTab() {
		t.Fatal("triage did not hand over the prepared chat in Reviews")
	}
	if m.autoProceeds() {
		t.Fatal("sending a chat message should keep the review focused")
	}
	// Handing the chat over, rather than leaving it: it is dealt with, so it
	// must not come back as still waiting on the board.
	m.handleKey(key("ctrl+."))
	if m.mode != modeList || m.reviewsWaiting() {
		t.Fatal("leaving the chat should move past the review and stay on the board")
	}
}

func TestTriageFallsBackToDetailsWhenChatIsUnavailable(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, 30*time.Minute))
	m.cfg.Integrations.Reviews.Tool = "missing"
	showBoth(m)
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, time.Hour)}
	m.markReviewHandled(m.reviews[0])
	m.markReviewHandled(m.reviews[1])
	fresh := reviewAsk(3, time.Minute)
	fresh.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, fresh)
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
	if m.reviewsWaiting() {
		t.Fatal("leaving the tab did not mark its asks seen")
	}
}

func TestInboxZeroPicksUpANewReview(t *testing.T) {
	m := drainedBoard(t)
	review := prepareTestBriefing(t, m)
	showBoth(m)
	m.reviewsTab = false
	m.Update(ingested(m, 1, 1))

	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID || m.triageResume {
		t.Fatalf("new ask left mode %v, session %q, resuming %t", m.mode, m.cursorSessionID(), m.triageResume)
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
	if !m.reviewPageOpen() {
		t.Fatal("the queued review did not open after dismissing the prompt")
	}
}

func TestTheReviewQueueStaysOffUntilItsExperimentIsOn(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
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

func TestTriageStartupFocusesThePreparedReviewChat(t *testing.T) {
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
			m.Update(refreshMsg{sessions: initial.sessions, listedAt: m.now()})
			if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
				t.Fatalf("startup landed in mode %v on %q, want the prepared review chat", m.mode, m.cursorSessionID())
			}
			if m.triageStartupEnter || m.reviewsWaiting() {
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
		t.Fatal("the new review chat should move the draft to the launch form")
	}
	m.Update(key("esc"))
	m.Update(workLoadedMsg{})
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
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
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatal("fetching a new review should open its prepared chat from the list")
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
