package forge

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const reviewSearchResponse = `{"data":{
	"rateLimit":{"remaining":4000,"resetAt":"2026-10-23T12:00:00Z"},
	"requested":{"nodes":[{"id":"PR_1","number":7,"title":"Fix it","url":"u","headRefOid":"abc",
		"author":{"login":"ann"},"repository":{"nameWithOwner":"o/r"},
		"commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]},
		"timelineItems":{"nodes":[
			{"__typename":"ReviewRequestedEvent","id":"RR_other","createdAt":"2026-10-22T10:00:00Z","requestedReviewer":{"__typename":"User","login":"bob"}},
			{"__typename":"ReviewRequestedEvent","id":"RR_me","createdAt":"2026-10-22T11:00:00Z","requestedReviewer":{"__typename":"User","login":"me"}}]},
		"comments":{"nodes":[]}}]},
	"label":{"nodes":[{"id":"PR_2","number":8,"repository":{"nameWithOwner":"o/r"},
		"timelineItems":{"nodes":[{"__typename":"LabeledEvent","id":"LE_1","createdAt":"2026-10-22T09:00:00Z","label":{"name":"gate-review"}}]},
		"comments":{"nodes":[]}}]},
	"comment":{"nodes":[{"id":"PR_3","number":9,"repository":{"nameWithOwner":"o/r"},
		"timelineItems":{"nodes":[]},
		"comments":{"nodes":[
			{"id":"C_quote","body":"we could use /gate review here","author":{"login":"ann"}},
			{"id":"C_ask","body":"thanks\n/gate review please","author":{"login":"ann"}},
			{"id":"C_stranger","body":"/gate review","author":{"login":"eve"}}]}}]}
}}`

// Each trigger keys on the ask that made it, and a comment counts only when a line starts with
// the command and its author may ask.
func TestReviewRequestsKeyOnTheAsk(t *testing.T) {
	gh, queries := githubReturning(t, reviewSearchResponse)
	gh.login = "me"
	search := ReviewSearch{
		Triggers:   []Trigger{TriggerRequested, TriggerLabel, TriggerComment},
		Label:      "gate-review",
		Command:    "/gate review",
		Orgs:       []string{"o"},
		Commenters: []string{"ann"},
	}

	requests, health := gh.ReviewRequests(search)
	if !health.OK {
		t.Fatalf("health = %+v", health)
	}
	if len(*queries) != 1 {
		t.Fatalf("made %d requests, want 1", len(*queries))
	}
	got := map[string]string{}
	for _, r := range requests {
		got[r.Key()] = r.AckSubject
	}
	want := map[string]string{
		"o/r#7/requested/RR_me": "PR_1",
		"o/r#8/label/LE_1":      "PR_2",
		"o/r#9/comment/C_ask":   "C_ask",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for key, subject := range want {
		if got[key] != subject {
			t.Errorf("%s acks %q, want %q (all: %v)", key, got[key], subject, got)
		}
	}
}

// Label and comment searches are scoped to orgs; without any, only review requests are asked.
func TestReviewSearchWithoutOrgsAsksOnlyForRequests(t *testing.T) {
	query, ok := reviewQuery(ReviewSearch{
		Triggers: []Trigger{TriggerRequested, TriggerLabel, TriggerComment},
		Label:    "gate-review", Command: "/gate review",
	}, "me")
	if !ok || !strings.Contains(query, "review-requested:me") || strings.Contains(query, "label:") || strings.Contains(query, "in:comments") {
		t.Fatalf("query = %s", query)
	}
}

func TestReviewRequestsIgnoreUnrelatedTeamEvents(t *testing.T) {
	response := strings.Replace(reviewSearchResponse,
		`"requestedReviewer":{"__typename":"User","login":"me"}}]`,
		`"requestedReviewer":{"__typename":"User","login":"me"}},
		{"__typename":"ReviewRequestedEvent","id":"RR_team","requestedReviewer":{"__typename":"Team"}}]`, 1)
	gh, _ := githubReturning(t, response)
	gh.login = "me"
	asks, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerRequested}})
	if !health.OK || len(asks) != 1 || asks[0].TriggerID != "RR_me" {
		t.Fatalf("asks = %+v, health = %+v", asks, health)
	}
}

func TestReviewRequestsRetainIdentityBeyondTimelineWindow(t *testing.T) {
	for _, trigger := range []Trigger{TriggerRequested, TriggerLabel} {
		t.Run(string(trigger), func(t *testing.T) {
			event := `{"__typename":"ReviewRequestedEvent","id":"ask","requestedReviewer":{"__typename":"User","login":"me"}}`
			if trigger == TriggerLabel {
				event = `{"__typename":"LabeledEvent","id":"ask","label":{"name":"gate-review"}}`
			}
			responses := []string{
				fmt.Sprintf(`{"data":{"viewer":{"login":"me"},%q:{"nodes":[{
					"id":"PR_1","number":7,"title":"Keep metadata","repository":{"nameWithOwner":"o/r"},
					"timelineItems":{"pageInfo":{"hasPreviousPage":true,"startCursor":"recent"},"nodes":[]}
				}]}}}`, trigger),
				`{"data":{"node":{"timelineItems":{"pageInfo":{"hasPreviousPage":true,"startCursor":"older"},
					"nodes":[{"__typename":"ReviewRequestedEvent","id":"team","requestedReviewer":{"__typename":"Team"}}]}}}}`,
				fmt.Sprintf(`{"data":{"node":{"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[%s]}}}}`, event),
			}
			calls := 0
			gh := &GitHub{login: "me", Run: func(args ...string) ([]byte, error) {
				if calls >= len(responses) {
					t.Fatal("pagination did not stop")
				}
				if calls > 0 {
					cursor := []string{"recent", "older"}[calls-1]
					if !strings.Contains(strings.Join(args, " "), fmt.Sprintf("before: %q", cursor)) {
						t.Fatalf("query does not use cursor %q: %v", cursor, args)
					}
				}
				response := responses[calls]
				calls++
				return []byte(response), nil
			}}
			asks, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{trigger}, Orgs: []string{"o"}, Label: "gate-review"})
			if !health.OK || len(asks) != 1 || asks[0].Key() != fmt.Sprintf("o/r#7/%s/ask", trigger) || asks[0].Title != "Keep metadata" {
				t.Fatalf("asks = %+v, health = %+v", asks, health)
			}
			if calls != 3 {
				t.Fatalf("made %d calls, want 3", calls)
			}
		})
	}
}

func TestReviewRequestsDoNotInventIdentity(t *testing.T) {
	for _, response := range []string{
		`{"data":{"node":{"timelineItems":{"nodes":[{"__typename":"ReviewRequestedEvent","id":"team","requestedReviewer":{"__typename":"Team"}}]}}}}`,
		`{"errors":[{"message":"permission denied"}]}`,
		`{"data":{"node":null}}`,
		`{"data":{"node":{"timelineItems":{"pageInfo":{"hasPreviousPage":true,"startCursor":"recent"},"nodes":[{}]}}}}`,
	} {
		t.Run(response, func(t *testing.T) {
			calls := 0
			gh := &GitHub{login: "me", Run: func(args ...string) ([]byte, error) {
				calls++
				if calls == 1 {
					return []byte(`{"data":{"viewer":{"login":"me"},"requested":{"nodes":[{
						"id":"PR_1","number":7,"timelineItems":{"pageInfo":{"hasPreviousPage":true,"startCursor":"recent"}}
					}]}}}`), nil
				}
				if calls > 2 {
					t.Fatal("pagination did not stop")
				}
				return []byte(response), nil
			}}
			asks, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerRequested}})
			if len(asks) != 0 || calls != 2 {
				t.Fatalf("asks = %+v, calls = %d", asks, calls)
			}
			if strings.Contains(response, `"id":"team"`) != health.OK {
				t.Fatalf("health = %+v", health)
			}
		})
	}
}

func TestReviewRequestsFindCommandsAcrossCommentPages(t *testing.T) {
	for _, recentAsks := range []bool{false, true} {
		t.Run(fmt.Sprintf("recent asks %t", recentAsks), func(t *testing.T) {
			recent := `{"id":"recent","body":"ordinary discussion"}`
			if recentAsks {
				recent = `{"id":"recent","body":"/gate review","author":{"login":"ann"}}`
			}
			responses := []string{
				fmt.Sprintf(`{"data":{"comment":{"nodes":[{"id":"PR_1","number":7,"repository":{"nameWithOwner":"o/r"},
					"comments":{"pageInfo":{"hasPreviousPage":true,"startCursor":"recent-page"},"nodes":[%s]}}]}}}`, recent),
				`{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":true,"startCursor":"middle-page"},
					"nodes":[{"id":"unauthorized","body":"/gate review","author":{"login":"eve"}}]}}}}`,
				`{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":false},
					"nodes":[{"id":"old-ask","body":"/gate review please","author":{"login":"ann"}}]}}}}`,
			}
			calls := 0
			gh := &GitHub{Run: func(args ...string) ([]byte, error) {
				if calls >= len(responses) {
					t.Fatal("comment pagination did not stop")
				}
				if calls > 0 {
					cursor := []string{"recent-page", "middle-page"}[calls-1]
					query := strings.Join(args, " ")
					if !strings.Contains(query, fmt.Sprintf("comments(last: 100, before: %q)", cursor)) {
						t.Fatalf("wrong comment pagination query: %s", query)
					}
				}
				response := responses[calls]
				calls++
				return []byte(response), nil
			}}
			asks, health := gh.ReviewRequests(ReviewSearch{
				Triggers: []Trigger{TriggerComment}, Orgs: []string{"o"}, Command: "/gate review", Commenters: []string{"ann"},
			})
			want := 1
			if recentAsks {
				want++
			}
			if !health.OK || len(asks) != want || calls != 3 {
				t.Fatalf("asks = %+v, health = %+v, calls = %d", asks, health, calls)
			}
			old := asks[len(asks)-1]
			if old.Key() != "o/r#7/comment/old-ask" || old.AckSubject != "old-ask" {
				t.Fatalf("older ask = %+v", old)
			}
		})
	}
}

// A comment body is free text, so quotes and newlines in it must not break the mutation, and a
// review GitHub refuses reports GitHub's reason rather than succeeding.
func TestSubmitReviewQuotesBodiesAndSurfacesRefusals(t *testing.T) {
	var query string
	g := &GitHub{Run: func(args ...string) ([]byte, error) {
		query = args[len(args)-1]
		if strings.Contains(query, "query { node(") {
			return []byte(`{"data":{"node":{"headRefOid":"abc"}}}`), nil
		}
		return []byte(`{"errors":[{"message":"Pull request review thread line must be part of the diff"}]}`), errors.New("exit 1")
	}}
	err := g.SubmitReview("PR_1", "abc", ReviewRequestChanges, "", []DraftThread{
		{Path: "a.go", Line: 3, Side: "RIGHT", Body: "say \"no\"\nhere"},
	})
	if err == nil || !strings.Contains(err.Error(), "part of the diff") {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{`pullRequestId: "PR_1"`, `commitOID: "abc"`, `event: REQUEST_CHANGES`,
		`{path: "a.go", line: 3, side: RIGHT, body: "say \"no\"\nhere"}`} {
		if !strings.Contains(query, want) {
			t.Errorf("mutation lacks %s:\n%s", want, query)
		}
	}
}

func TestSubmitReviewRefusesChangedOrUnverifiedHead(t *testing.T) {
	for _, response := range []string{
		`{"data":{"node":{"headRefOid":"new"}}}`,
		`{"data":{"node":null}}`,
		`{"data":{}}`,
		`{"errors":[{"message":"not accessible"}]}`,
		`not json`,
	} {
		t.Run(response, func(t *testing.T) {
			g, queries := githubReturning(t, response)
			if err := g.SubmitReview("PR_1", "old", ReviewApprove, "", nil); err == nil {
				t.Fatal("review was accepted without verifying the displayed head")
			}
			if len(*queries) != 1 || strings.Contains((*queries)[0], "mutation") {
				t.Fatalf("review was submitted: %v", *queries)
			}
		})
	}
}

// The merge is pinned to the head the operator was shown, and GitHub's own
// refusal is what the operator reads when it will not land.
func TestMergePullRequestPinsTheHeadAndSurfacesRefusals(t *testing.T) {
	t.Run("pins", func(t *testing.T) {
		var args []string
		g := &GitHub{Run: func(a ...string) ([]byte, error) {
			args = a
			return []byte(`{"merged":true,"message":"Pull Request successfully merged"}`), nil
		}}
		if err := g.MergePullRequest("o/r", 7, "abc123"); err != nil {
			t.Fatal(err)
		}
		call := strings.Join(args, " ")
		for _, want := range []string{"-X PUT", "repos/o/r/pulls/7/merge", "sha=abc123"} {
			if !strings.Contains(call, want) {
				t.Errorf("merge call = %q, want %s", call, want)
			}
		}
	})
	t.Run("refusal", func(t *testing.T) {
		g := &GitHub{Run: func(a ...string) ([]byte, error) {
			return []byte(`{"message":"Pull request is not mergeable"}`), errors.New("exit 1")
		}}
		err := g.MergePullRequest("o/r", 7, "abc123")
		if err == nil || !strings.Contains(err.Error(), "not mergeable") {
			t.Fatalf("err = %v", err)
		}
	})
}

// GitHub spells the two draft directions as two mutations, so each call has to
// read the node id and then send the one that matches the direction asked for.
func TestSetPullRequestDraftUsesTheMutationForTheDirection(t *testing.T) {
	for _, tc := range []struct {
		draft    bool
		mutation string
	}{
		{true, "convertPullRequestToDraft"},
		{false, "markPullRequestReadyForReview"},
	} {
		t.Run(tc.mutation, func(t *testing.T) {
			var queries []string
			g := &GitHub{Run: func(args ...string) ([]byte, error) {
				query := args[len(args)-1]
				queries = append(queries, query)
				if strings.Contains(query, "query { repository") {
					return []byte(`{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`), nil
				}
				return []byte(`{"data":{}}`), nil
			}}
			if err := g.SetPullRequestDraft("o/r", 7, tc.draft); err != nil {
				t.Fatal(err)
			}
			if len(queries) != 2 || !strings.Contains(queries[1], tc.mutation) || !strings.Contains(queries[1], `pullRequestId: "PR_1"`) {
				t.Fatalf("queries = %v", queries)
			}
		})
	}
}

func TestSetPullRequestDraftReportsAMissingPullRequest(t *testing.T) {
	g := &GitHub{Run: func(args ...string) ([]byte, error) {
		return []byte(`{"data":{"repository":{"pullRequest":null}}}`), nil
	}}
	if err := g.SetPullRequestDraft("o/r", 7, true); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
}

// Only GitHub's explicit CONFLICTING marks an ask conflicting; UNKNOWN is GitHub still computing.
func TestReviewRequestsReadConflictsOnlyFromConflicting(t *testing.T) {
	for _, tc := range []struct {
		mergeable string
		want      bool
	}{{"CONFLICTING", true}, {"UNKNOWN", false}, {"MERGEABLE", false}} {
		gh, _ := githubReturning(t, `{"data":{"requested":{"nodes":[{"id":"PR_1","number":7,
			"headRefOid":"abc","baseRefName":"main","mergeable":"`+tc.mergeable+`",
			"repository":{"nameWithOwner":"o/r"},
			"timelineItems":{"nodes":[{"__typename":"ReviewRequestedEvent","id":"RR_me","requestedReviewer":{"__typename":"User","login":"me"}}]},
			"comments":{"nodes":[]}}]}}}`)
		gh.login = "me"
		requests, health := gh.ReviewRequests(ReviewSearch{Triggers: []Trigger{TriggerRequested}})
		if !health.OK || len(requests) != 1 {
			t.Fatalf("%s: requests %+v, health %+v", tc.mergeable, requests, health)
		}
		if requests[0].Conflicting != tc.want || requests[0].BaseRef != "main" {
			t.Errorf("%s: conflicting %v base %q, want %v main", tc.mergeable, requests[0].Conflicting, requests[0].BaseRef, tc.want)
		}
	}
}
