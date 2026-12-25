package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

func TestSessionReviewHandoffLifecycle(t *testing.T) {
	m := buildModel(t)
	now := time.Unix(1700000000, 0)
	sess := store.Session{ID: "author", Name: "Implement search", Tool: "claude", Cwd: "/repo", CreatedAt: now, Priority: priority.High}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	url := "https://github.com/example/api/pull/7"
	m.reviewQueue = true
	m.sessions = []store.Session{sess}
	m.sessions[0].LaunchPrompt = url
	refresh := func(state forge.PRState, recorded, verified bool) []store.ReviewRequest {
		t.Helper()
		if recorded {
			if err := m.store.RecordOpenedPRs(sess.ID, []string{url}, now); err != nil {
				t.Fatal(err)
			}
		}
		m.work = worktracker.New(fakeGit{}, fakePRs{
			prs:    map[string]forge.PR{"pr:example/api#7": {Repo: "example/api", Number: 7, URL: url, Title: "Add search", State: state}},
			health: forge.Health{OK: verified},
		}, nil)
		msg := m.refreshWork()().(workLoadedMsg)
		if msg.reviewsErr != nil {
			t.Fatal(msg.reviewsErr)
		}
		m.update(msg)
		return m.reviews
	}
	if got := refresh(forge.PROpen, false, true); len(got) != 0 {
		t.Fatal("a mentioned PR graduated as authored work")
	}
	if got := refresh(forge.PROpen, true, false); len(got) != 0 {
		t.Fatal("an unverified PR graduated")
	}
	if got := refresh(forge.PRDraft, true, true); len(got) != 0 {
		t.Fatal("a draft graduated")
	}
	for range 2 {
		got := refresh(forge.PROpen, true, true)
		if len(got) != 1 || got[0].OriginSessionID != sess.ID || got[0].OriginSession.Priority != priority.High {
			t.Fatalf("handoff = %+v; want one linked high-priority review", got)
		}
	}
	if got := refresh(forge.PRDraft, true, true); len(got) != 0 {
		t.Fatal("a PR returned to draft stayed in reviews")
	}
	if got := refresh(forge.PROpen, true, true); len(got) != 1 {
		t.Fatal("a PR made ready again did not return")
	}
	if got := refresh(forge.PRMerged, true, true); len(got) != 0 {
		t.Fatal("a merged PR stayed in reviews")
	}
	if got := refresh(forge.PROpen, true, true); len(got) != 0 {
		t.Fatal("polling reopened a dismissed review")
	}
}

// The session that opened a pull request is usually a child folded under the
// session the operator tiered, and the child itself is never tiered. The
// review has to queue at the parent's tier, and ctrl+p on the Reviews tab
// tiers the pull request itself, which then stands on its own.
func TestReviewPriorityInheritsItsTrackersAndCyclesFromTheReviewsTab(t *testing.T) {
	parent := smartSess("mic-parent", status.Finished, time.Minute)
	parent.Priority = priority.High
	child := smartSess("android-child", status.Finished, time.Minute)
	child.ParentID, child.SpawnedBy = parent.ID, parent.ID
	m := smartFleet(t, parent, child, smartSess("other", status.Finished, time.Hour))
	for _, sess := range m.sessions {
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	m.reviewQueue = true
	linked := reviewAsk(7, time.Minute)
	linked.OriginSessionID = child.ID
	linked.URL = "https://github.com/example/api/pull/7"
	m.replaceReviews([]store.ReviewRequest{reviewAsk(8, time.Hour), linked})
	batchEveryReview(m)
	m.rebuildRows()
	if m.reviews[0].Number != 7 || m.reviewPriority(m.reviews[0]) != priority.High || m.reviewTriageKey(m.reviews[0]).priority != priority.High.Rank() {
		t.Fatalf("review = #%d at %q (key %d), want #7 inheriting its tracker's high",
			m.reviews[0].Number, m.reviewPriority(m.reviews[0]), m.reviewTriageKey(m.reviews[0]).priority)
	}

	m.reviewsTab = true
	pressKey(t, m, ctrlP())
	own := m.reviews[0].Priority
	if own == priority.Unset || m.reviews[0].Number != 7 {
		t.Fatalf("ctrl+p on Reviews left #%d first with its own tier %q, want #7 tiered", m.reviews[0].Number, own)
	}
	got, err := m.store.Get(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Priority != priority.Unset {
		t.Fatalf("ctrl+p on Reviews tiered the origin session %q; the pull request keeps its own", got.Priority)
	}
	// The pull request's tier stands on its own: clearing the parent's
	// leaves the review at it.
	for i := range m.sessions {
		if m.sessions[i].ID == parent.ID {
			m.sessions[i].Priority = priority.Unset
		}
	}
	if tier := m.reviewPriority(m.reviews[0]); tier != m.scale().Clamp(own) {
		t.Fatalf("review lost its own tier with the parent's: %q", tier)
	}
}

// A tier set on the pull request is its tier outright, lower than the one its
// session passes down or not: a tier the operator assigns outranks every other
// designation. Stepping it back to none inherits again.
func TestAnAssignedReviewTierWinsOverTheInheritedOne(t *testing.T) {
	origin := smartSess("origin", status.Finished, time.Minute)
	origin.Priority = priority.High
	m := smartFleet(t, origin)
	m.reviewQueue = true
	linked := reviewAsk(7, time.Minute)
	linked.OriginSessionID = origin.ID
	linked.Priority = priority.Low
	m.replaceReviews([]store.ReviewRequest{linked, reviewAsk(8, time.Hour)})
	batchEveryReview(m)
	m.rebuildRows()
	if tier := m.reviewPriority(linked); tier != priority.Low {
		t.Fatalf("#7 queues at %q, want the low tier it was given over its session's high", tier)
	}
	if first := m.reviews[0].Number; first != 8 {
		t.Fatalf("#%d leads the queue, want the untiered #8 ahead of #7 lowered to low", first)
	}

	i := slices.IndexFunc(m.reviews, func(r store.ReviewRequest) bool { return r.Number == 7 })
	m.cycleReviewPriority(m.reviews[i])
	if own := m.reviews[0].Priority; m.reviews[0].Number != 7 || own != priority.Unset {
		t.Fatalf("stepping low on: #%d first with its own tier %q, want #7 cleared", m.reviews[0].Number, own)
	}
	if tier := m.reviewPriority(m.reviews[0]); tier != priority.High {
		t.Fatalf("cleared #7 queues at %q, want its session's high again", tier)
	}
}

func TestSessionReviewsKeepPriorityAndReturnToTheirConversation(t *testing.T) {
	author := smartSess("author", status.Finished, time.Minute)
	author.Priority = priority.Low
	other := smartSess("other", status.Finished, time.Hour)
	briefing := smartSess("briefing", status.Finished, time.Minute)
	m := smartFleet(t, author, other, briefing)
	m.reviewQueue = true
	m.priorityGroups = map[string]priority.Tier{"release": priority.High}
	m.sessions[0].Group = "release"
	linked := reviewAsk(7, time.Minute)
	linked.OriginSessionID, linked.SessionID = author.ID, briefing.ID
	linked.URL = "https://github.com/example/api/pull/7"
	m.replaceReviews([]store.ReviewRequest{reviewAsk(8, time.Hour), linked})
	batchEveryReview(m)
	m.rebuildRows()
	if m.reviews[0].Number != 7 || m.reviewTriageKey(m.reviews[0]).priority != priority.High.Rank() || m.tierOf(briefing) != priority.High {
		t.Fatal("the PR and briefing lost the source group's priority")
	}
	m.triageContent = triageContentBoth
	if got, want := reviewDrain(m), []string{"#7", "other", "#8"}; !slices.Equal(got, want) {
		t.Fatalf("drain = %v, want %v", got, want)
	}
	m.triageContent = triageContentReviews
	if !m.inTriageContent(author) {
		t.Fatal("the source was not linked to review work")
	}
	delete(m.priorityGroups, "release")
	m.replaceReviews(m.reviews)
	batchEveryReview(m)
	if m.reviews[0].Number != 8 || m.reviewPriority(linked) != priority.Low || m.tierOf(briefing) != priority.Low {
		t.Fatal("a low-priority source was promoted by the handoff")
	}
	m.reviewsCursor = 1
	detail := ansi.Strip(strings.Join(m.reviewDetailLines(120), "\n"))
	if !strings.Contains(detail, "author") || !strings.Contains(detail, linked.URL) {
		t.Fatalf("missing source or PR link: %s", detail)
	}
	m.reviewsTab = true
	m.reviewsTabAction(keymap.ReviewAuthor)
	selected, ok := m.selected()
	if !ok || selected.ID != author.ID || m.onReviewsTab() {
		t.Fatal("the PR question shortcut did not return to its source")
	}
}
