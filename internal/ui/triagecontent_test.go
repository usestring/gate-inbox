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

func TestTriageContentKeepsTheDrainInTheChosenQueue(t *testing.T) {
	for _, tc := range []struct {
		content string
		want    []string
	}{
		{triageContentBoth, []string{"asking", "done", "#1", "#2"}},
		{triageContentSessions, []string{"asking", "done"}},
		{triageContentReviews, []string{"#1", "#2"}},
	} {
		t.Run(tc.content, func(t *testing.T) {
			m := smartFleet(t,
				smartSess("asking", status.Waiting, time.Hour),
				smartSess("briefing", status.Finished, 30*time.Minute),
				smartSess("done", status.Finished, time.Minute),
			)
			m.reviewQueue = true
			started := reviewAsk(2, time.Hour)
			started.State, started.SessionID = store.ReviewStarted, "briefing"
			m.reviews = []store.ReviewRequest{reviewAsk(1, time.Hour), started}
			batchEveryReview(m)
			m.triageContent = tc.content
			m.rebuildRows()
			if got := reviewDrain(m); !slices.Equal(got, tc.want) {
				t.Fatalf("drain = %v, want %v", got, tc.want)
			}
		})
	}
}

// A session whose own pull request waits under Reviews is still a session.
// Its question belongs to the sessions-only drain, at its own priority, and
// must not be passed over for lower-priority work.
func TestSessionsOnlyDrainKeepsASessionWithAPullRequestInReview(t *testing.T) {
	author := smartSess("author", status.Waiting, time.Hour)
	low := smartSess("low", status.Waiting, time.Minute)
	low.Priority = priority.Low
	m := smartFleet(t, author, low)
	m.reviewQueue = true
	ask := reviewAsk(1, time.Minute)
	ask.OriginSessionID = author.ID
	m.replaceReviews([]store.ReviewRequest{ask})
	batchEveryReview(m)
	nothingToBrief(m)
	for _, tc := range []struct {
		content string
		want    []string
	}{
		{triageContentBoth, []string{"author", "#1", "low"}},
		{triageContentSessions, []string{"author", "low"}},
		{triageContentReviews, []string{"author", "#1"}},
	} {
		t.Run(tc.content, func(t *testing.T) {
			m.triageContent = tc.content
			m.rebuildRows()
			if got := reviewDrain(m); !slices.Equal(got, tc.want) {
				t.Fatalf("drain = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTriageContentShortcutPersistsAndSwitchesTabs(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue = true
	if err := m.store.SetSetting(reviewQueueSetting, "on"); err != nil {
		t.Fatal(err)
	}
	// A fresh board shows Sessions alone, so the shortcut steps on from it.
	for _, content := range []string{triageContentReviews, triageContentBoth, triageContentSessions} {
		m.handleKey(key("alt+]"))
		restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
		if restored.triageContent != content || restored.onReviewsTab() != (content == triageContentReviews) {
			t.Fatalf("restored content = %q, reviews tab = %v for %s", restored.triageContent, restored.onReviewsTab(), content)
		}
		if content != triageContentBoth && m.onReviewsTab() != (content == triageContentReviews) {
			t.Fatalf("reviews tab = %v for %s", m.onReviewsTab(), content)
		}
	}
}

func TestTriageContentRestoresReviewClassificationBeforeFirstPoll(t *testing.T) {
	m := buildModel(t)
	for key, value := range map[string]string{
		reviewQueueSetting:   "on",
		triageContentSetting: triageContentSessions,
	} {
		if err := m.store.SetSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}
	ask := reviewAsk(1, time.Minute)
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{ask}, smartNow); err != nil {
		t.Fatal(err)
	}
	if err := m.store.AttachReviewSession(ask.Repo, ask.Number, "briefing", ask.HeadSHA, smartNow); err != nil {
		t.Fatal(err)
	}
	restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "test")
	if restored.inTriageContent(smartSess("briefing", status.Waiting, time.Minute)) {
		t.Fatal("saved sessions-only mode included a review before its first poll")
	}
	if !restored.inTriageContent(smartSess("ordinary", status.Waiting, time.Minute)) {
		t.Fatal("saved sessions-only mode excluded an ordinary session")
	}
}

func TestTriageContentDoesNotPickUpExcludedArrivals(t *testing.T) {
	for _, content := range []string{triageContentSessions, triageContentReviews} {
		t.Run(content, func(t *testing.T) {
			m := smartFleet(t, smartSess("asking", status.Waiting, time.Hour))
			m.reviewQueue = true
			m.triageContent = content
			m.triageResume = true
			if content == triageContentSessions {
				m.sessions = nil
				m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute)}
				batchEveryReview(m)
				m.rebuildRows()
			}
			if cmd := m.triagePickupCmd(); cmd != nil || m.onReviewsTab() || !m.triageResume {
				t.Fatal("an excluded arrival took over the exhausted drain")
			}
		})
	}
}

func TestTriageContentPicksUpNewReviewAfterTheQueueEmpties(t *testing.T) {
	m := smartFleet(t)
	m.reviewQueue = true
	m.triageContent = triageContentReviews
	m.triageResume = true
	m.reviews = []store.ReviewRequest{reviewAsk(1, time.Minute)}
	batchEveryReview(m)
	if cmd := m.triagePickupCmd(); cmd == nil || !m.onReviewsTab() || m.triageResume {
		t.Fatal("a new review did not take over the waiting reviews-only drain")
	}
}

func TestTriageContentShortcutLeavesExcludedReviewFocus(t *testing.T) {
	m := smartFleet(t, smartSess("briefing", status.Finished, time.Minute))
	m.reviewQueue = true
	ask := reviewAsk(1, time.Minute)
	ask.State, ask.SessionID = store.ReviewStarted, "briefing"
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.triageContent = triageContentBoth
	m.reviewsTab = true
	m.reviewChatID = "briefing"
	m.mode = modeFocus
	m.handleKey(tea.KeyPressMsg{Code: ']', Mod: tea.ModAlt})
	if m.triageContent != triageContentSessions || m.mode != modeList || m.onReviewsTab() {
		t.Fatalf("mode switch left content=%s, mode=%v, reviews=%v", m.triageContent, m.mode, m.onReviewsTab())
	}
}
