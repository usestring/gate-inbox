package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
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

// reviewDrain walks the queue the way successive handovers do, naming the
// Reviews tab "reviews".
func reviewDrain(m *Model) []string {
	var handed []string
	left := ""
	tried := map[string]bool{}
	for {
		i, ok := m.nextTriageInput(left, tried)
		if !ok {
			return handed
		}
		if i == reviewsTurn {
			tried[reviewsTriedKey] = true
			handed = append(handed, "reviews")
			continue
		}
		left = m.rows[i].sess.ID
		tried[left] = true
		handed = append(handed, m.rows[i].sess.Name)
	}
}

func TestReviewHandoffDefaultsToAfterReadySessions(t *testing.T) {
	m := smartFleet(t,
		smartSess("asking", status.Waiting, 30*time.Minute),
		smartSess("done", status.Finished, time.Minute),
		smartSess("idle", status.Idle, time.Minute),
		smartSess("asleep", status.Hibernating, time.Minute),
		smartSess("crashed", status.Errored, time.Minute),
		smartSess("busy", status.Working, time.Minute),
	)
	m.reviewQueue = true
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	m.triageDeferred = []string{"idle"}
	m.rebuildRows()

	if got, want := reviewDrain(m), []string{"asking", "done", "asleep", "idle", "reviews", "crashed"}; !slices.Equal(got, want) {
		t.Fatalf("default handoff = %v, want %v", got, want)
	}

	m.openSettings()
	m.settings.field = settingsFieldReviewHandoff
	m.cycleSetting(1)
	m.persistSettings()
	if got, want := reviewDrain(m), []string{"reviews", "asking", "done", "crashed", "asleep", "idle"}; !slices.Equal(got, want) {
		t.Fatalf("priority handoff = %v, want %v", got, want)
	}
	restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
	if !restored.reviewsByRank {
		t.Fatal("reopening the board lost the priority handoff setting")
	}
}

func TestOldestTriageHonorsPriorityAcrossReviewsAndSessions(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	m.reviewQueue = true
	m.smartTriage = false
	m.triageOrder = triageOrderOldest
	m.reviewsByRank = true
	ask := reviewAsk(1, time.Minute)
	ask.OriginSession = &store.Session{Priority: priority.High}
	m.reviews = []store.ReviewRequest{ask}
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"reviews", "asking"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
}

func TestTriageWidensTheGroupBeforeHandingOverReviews(t *testing.T) {
	asking := smartSess("asking", status.Waiting, 30*time.Minute)
	asking.Group = "backend"
	m := smartFleet(t, asking)
	m.triageScope = asking.Group
	m.reviewsByRank = true
	m.reviewQueue = true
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

func TestReviewsTabLeavesTheDrainOnceSeenAndReturnsForANewAsk(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	m.reviewQueue = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour)}
	m.rebuildRows()
	m.markReviewsSeen()
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking"}; !slices.Equal(got, want) {
		t.Fatalf("after the tab was seen: drain = %v, want %v", got, want)
	}

	later := reviewAsk(2, time.Minute)
	later.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, later)
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking", "reviews"}; !slices.Equal(got, want) {
		t.Fatalf("after a new ask: drain = %v, want %v", got, want)
	}
}

func TestStartedChatsQueueThroughTheReviewsTab(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	started := reviewAsk(1, 3*time.Hour)
	started.State = store.ReviewStarted
	started.SessionID = "asking"
	m.reviewQueue = true
	m.reviews = []store.ReviewRequest{started}
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"reviews"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v: a started chat queues through Reviews", got, want)
	}
}

func TestTriageHandsOverTheReviewChat(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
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
	m.reviewQueue = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, time.Hour)}
	m.markReviewsSeen()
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
	m.reviewsTab = false
	m.Update(reviewsMsg{health: forge.Health{OK: true}, found: 1, added: 1})

	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID || m.triageResume {
		t.Fatalf("new ask left mode %v, session %q, resuming %t", m.mode, m.cursorSessionID(), m.triageResume)
	}
}

func TestInboxZeroKeepsADraftWhenAReviewArrives(t *testing.T) {
	m := drainedBoard(t)
	m.reviewQueue = true
	m.cfg.Integrations.Reviews.Tool = "missing"
	m.typeInto(t, "draft")
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{reviewAsk(1, time.Minute)}, m.now()); err != nil {
		t.Fatal(err)
	}
	asks := reviewsMsg{health: forge.Health{OK: true}, found: 1, added: 1}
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
				triageSetting:        "on",
				reviewQueueSetting:   "on",
				triageContentSetting: content,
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
	msg := reviewsMsg{health: forge.Health{OK: true}, found: 1, added: 1}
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

	m.Update(reviewsMsg{health: forge.Health{OK: true}, found: 1, added: 1})
	if m.mode != modeFocus || m.cursorSessionID() != review.SessionID {
		t.Fatal("fetching a new review should open its prepared chat from the list")
	}
}
