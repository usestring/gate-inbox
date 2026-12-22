package ui

import (
	"testing"
	"time"
)

// A poll fetches only with fetch_every set, the queue on, nothing in flight, and the interval
// passed since the last fetch, whichever way that one started.
func TestReviewPollFetchesOnlyWhenDue(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue = true
	if m.pollReviews() != nil || m.reviewsFetching {
		t.Fatal("polled with fetch_every unset")
	}
	m.cfg.Integrations.Reviews.FetchEvery.Duration = 10 * time.Minute
	m.reviewsFetchedAt = time.Now().Add(-5 * time.Minute)
	if m.pollReviews() != nil {
		t.Fatal("polled before fetch_every passed")
	}
	m.reviewQueue = false
	m.reviewsFetchedAt = time.Now().Add(-time.Hour)
	if m.pollReviews() != nil {
		t.Fatal("polled with the review queue off")
	}
	m.reviewQueue = true
	if m.pollReviews() == nil || !m.reviewsFetching {
		t.Fatal("did not poll once fetch_every passed")
	}
	if time.Since(m.reviewsFetchedAt) > time.Minute {
		t.Fatal("a poll did not restart the interval")
	}
	if m.pollReviews() != nil {
		t.Fatal("polled again while a fetch was in flight")
	}
}
