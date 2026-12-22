package forge

import (
	"strings"
	"testing"
	"time"
)

// The operator's own pull requests are read a page at a time until GitHub says there are no more,
// each as one standing ask that is never acknowledged, dated when it was opened.
func TestMinePagesThroughEveryAuthoredPullRequest(t *testing.T) {
	pages := []string{
		`{"data":{"rateLimit":{"remaining":4000,"resetAt":"2026-12-11T12:00:00Z"},"mine":{
			"pageInfo":{"hasNextPage":true,"endCursor":"c1"},
			"nodes":[{"id":"PR_1","number":1,"title":"New","isDraft":false,"createdAt":"2026-12-10T00:00:00Z",
				"additions":3,"deletions":1,"changedFiles":1,"mergeable":"CONFLICTING",
				"author":{"login":"me"},"repository":{"nameWithOwner":"o/r"}}]}}}`,
		`{"data":{"rateLimit":{"remaining":4000,"resetAt":"2026-12-11T12:00:00Z"},"mine":{
			"pageInfo":{"hasNextPage":false,"endCursor":"c2"},
			"nodes":[{"id":"PR_2","number":2,"title":"Old draft","isDraft":true,"createdAt":"2026-11-01T00:00:00Z",
				"author":{"login":"me"},"repository":{"nameWithOwner":"o/s"}}]}}}`,
	}
	var queries []string
	gh := &GitHub{
		Run: func(args ...string) ([]byte, error) {
			queries = append(queries, strings.Join(args, " "))
			return []byte(pages[len(queries)-1]), nil
		},
		Now:   func() time.Time { return time.Unix(1700000000, 0) },
		login: "me",
	}

	got, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerMine}})
	if !health.OK {
		t.Fatalf("health = %+v", health)
	}
	if len(queries) != 2 {
		t.Fatalf("made %d requests, want 2", len(queries))
	}
	if !strings.Contains(queries[0], "author:me") || strings.Contains(queries[0], "after:") {
		t.Errorf("first page query = %s", queries[0])
	}
	if !strings.Contains(queries[1], `after: "c1"`) {
		t.Errorf("second page does not start after the first: %s", queries[1])
	}
	if len(got) != 2 {
		t.Fatalf("got %d pull requests, want 2: %+v", len(got), got)
	}
	first := got[0]
	if first.Key() != "o/r#1/mine/author" || first.AckSubject != "" || !first.Conflicting || first.Additions != 3 {
		t.Errorf("first = %+v", first)
	}
	if want := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC); !first.TriggeredAt.Equal(want) {
		t.Errorf("first dated %v, want when it was opened %v", first.TriggeredAt, want)
	}
	if !got[1].Draft || got[1].Repo != "o/s" {
		t.Errorf("second = %+v", got[1])
	}
}

// Without the mine trigger no authored search is made.
func TestMineIsOffUnlessNamed(t *testing.T) {
	gh, queries := githubReturning(t, reviewSearchResponse)
	gh.login = "me"
	if _, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerRequested}}); !health.OK {
		t.Fatalf("health = %+v", health)
	}
	for _, q := range *queries {
		if strings.Contains(q, "author:") {
			t.Fatalf("searched authored pull requests unasked: %s", q)
		}
	}
}

// A failed authored search fails the fetch rather than reading as no pull requests, which would
// retire every one of them from the queue.
func TestMineFailureIsNotAnEmptyList(t *testing.T) {
	gh, _ := githubReturning(t, `{"errors":[{"message":"boom"}]}`)
	gh.login = "me"
	got, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerMine}})
	if health.OK || got != nil {
		t.Fatalf("got %v, health %+v; want a failure", got, health)
	}
}
