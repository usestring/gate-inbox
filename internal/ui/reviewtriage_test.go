package ui

import (
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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

func TestStartedAsksDoNotQueueTheReviewsTab(t *testing.T) {
	m := smartFleet(t, smartSess("asking", status.Waiting, 30*time.Minute))
	started := reviewAsk(1, 3*time.Hour)
	started.State = store.ReviewStarted
	m.reviewQueue = true
	m.reviews = []store.ReviewRequest{started}
	m.rebuildRows()
	if got, want := reviewDrain(m), []string{"asking"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v: a started ask queues through its session", got, want)
	}
}

func TestTriageHandsOverTheReviewsTabAndLeavingItMovesOn(t *testing.T) {
	m := smartFleet(t, smartSess("busy", status.Working, 30*time.Minute))
	m.reviewQueue = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, 3*time.Hour), reviewAsk(2, time.Hour)}
	m.markReviewsSeen()
	fresh := reviewAsk(3, time.Minute)
	fresh.CreatedAt = smartNow.Add(time.Minute)
	m.reviews = append(m.reviews, fresh)
	m.rebuildRows()

	m.advanceTriage("")
	if !m.onReviewsTab() {
		t.Fatal("the drain did not hand over the Reviews tab")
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
	m.reviewQueue = true
	ask := reviewAsk(1, time.Minute)
	m.Update(reviewsMsg{open: []store.ReviewRequest{ask}})

	if m.mode != modeList || !m.onReviewsTab() || !m.reviewPageOpen() || m.triageResume {
		t.Fatalf("new ask left mode %v, Reviews tab %t, review page %t, resuming %t", m.mode, m.onReviewsTab(), m.reviewPageOpen(), m.triageResume)
	}
}

func TestInboxZeroKeepsADraftWhenAReviewArrives(t *testing.T) {
	m := drainedBoard(t)
	m.reviewQueue = true
	m.typeInto(t, "draft")
	asks := reviewsMsg{open: []store.ReviewRequest{reviewAsk(1, time.Minute)}}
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

func TestTriageStartupKeepsTheSelectedTab(t *testing.T) {
	for _, manual := range []bool{false, true} {
		name := "sessions by default"
		if manual {
			name = "reviews chosen before first poll"
		}
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			m.triage, m.triageStartupEnter, m.reviewQueue = true, true, true
			m.finishReviews(reviewsMsg{open: []store.ReviewRequest{reviewAsk(1, time.Hour)}})
			if manual {
				m.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
			}

			m.Update(refreshMsg{listedAt: m.now()})
			if m.onReviewsTab() != manual {
				t.Fatalf("startup Reviews tab = %v, manual choice = %v", m.onReviewsTab(), manual)
			}
			if m.triageStartupEnter {
				t.Fatal("startup entry remained armed after the first poll")
			}
			if m.mode == modeForm {
				m.handleKey(key("esc"))
			}
			m.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
			if m.onReviewsTab() == manual {
				t.Fatal("Ctrl+] did not toggle the tab after startup")
			}
		})
	}
}
