package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

// The work tick reloaded the review queue on the event loop every 30
// seconds, a query that took over 300 ms on a large board. Its command reads
// the queue now, and the loop only shows what it brought.
func TestAWorkTickShowsTheReviewQueueWithoutWaitingOnTheStore(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue = true
	m.work = worktracker.New(fakeGit{}, fakePRs{}, nil)
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{reviewAsk(1, time.Minute)}, m.now()); err != nil {
		t.Fatal(err)
	}

	updateWhileBlocked(t, m, m.refreshWork()())
	if len(m.reviews) != 1 || m.reviews[0].Number != 1 {
		t.Fatalf("after the work tick the queue is %+v, want the stored ask", m.reviews)
	}
}

func TestAReviewReadNeverReplacesANewerOne(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue = true
	clock := m.reviewsClockOf()
	older, newer := clock.Add(1), clock.Add(1)
	both := []store.ReviewRequest{reviewAsk(1, time.Hour), reviewAsk(2, time.Minute)}

	m.Update(reviewsLoadedMsg{reviewsLoad{gen: newer, open: both}})
	_, cmd := m.Update(workLoadedMsg{reviews: reviewsLoad{gen: older, open: both[:1], wrote: true}})
	if len(m.reviews) != 2 {
		t.Fatalf("an older read replaced a newer one: queue = %d asks", len(m.reviews))
	}
	// What the stale tick wrote is read again rather than left to the next tick.
	if cmd == nil {
		t.Fatal("a stale read from a command that wrote asks was not read again")
	}

	outstanding := clock.Add(1)
	m.openSettings()
	m.settings.reviewQueue = false
	m.persistSettings()
	m.openSettings()
	m.settings.reviewQueue = true
	reload := m.persistSettings()
	m.Update(reviewsLoadedMsg{reviewsLoad{gen: outstanding, open: nil}})
	if len(m.reviews) != 2 {
		t.Fatal("a read handed out before the queue was turned off landed after it came back on")
	}
	if reload == nil {
		t.Fatal("turning the queue on did not read it")
	}
}

// A dismissal shows at once, and a read that started before it cannot
// bring the ask back.
func TestADismissedReviewStaysGoneWhenAnOlderReadLands(t *testing.T) {
	m := buildModel(t)
	r := queueTestReview(t, m, reviewAsk(1, time.Minute))
	stale := readReviews(m.store, m.reviewsClockOf(), false)

	_, reload := m.reviewAction(r, keymap.ReviewDismiss)
	if len(m.reviews) != 0 {
		t.Fatalf("the dismissed ask is still listed: %+v", m.reviews)
	}
	m.Update(reviewsLoadedMsg{stale})
	if len(m.reviews) != 0 {
		t.Fatal("a read from before the dismissal brought the ask back")
	}
	if reload == nil {
		t.Fatal("the dismissal did not read the queue again to confirm it")
	}
	m.Update(reload())
	if len(m.reviews) != 0 {
		t.Fatalf("the store disagrees with the dismissal: %+v", m.reviews)
	}
}
