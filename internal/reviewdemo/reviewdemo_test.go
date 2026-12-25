package reviewdemo

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// The demo data has to satisfy the same parsers a real GitHub answer does, or
// the walkthrough would show a shape the production path never produces.
func TestDemoAnswersTheReviewQueue(t *testing.T) {
	gh := &forge.GitHub{Run: func(args ...string) ([]byte, error) { return GH(args) }}
	asks, health := gh.ReviewRequests(forge.ReviewSearch{Triggers: []forge.Trigger{forge.TriggerRequested}})
	if !health.OK {
		t.Fatalf("review queue health = %+v", health)
	}
	if len(asks) != 3 {
		t.Fatalf("asks = %d, want 3", len(asks))
	}
	want := map[int]struct {
		title  string
		checks forge.ChecksState
	}{
		405: {"Update install steps in README", forge.ChecksPassing},
		412: {"Add CSV export to billing", forge.ChecksPassing},
		421: {"Rate-limit the public API", forge.ChecksFailing},
	}
	for _, ask := range asks {
		expect, ok := want[ask.Number]
		if !ok {
			t.Fatalf("unexpected ask %s#%d", ask.Repo, ask.Number)
		}
		if ask.Repo != Repo || ask.Title != expect.title || ask.Checks != expect.checks {
			t.Errorf("ask %d = %+v, want repo %s, title %q, checks %s", ask.Number, ask, Repo, expect.title, expect.checks)
		}
		if ask.Trigger != forge.TriggerRequested || ask.HeadSHA == "" || ask.URL == "" {
			t.Errorf("ask %d is not a complete requested ask: %+v", ask.Number, ask)
		}
	}
}

func TestDemoAnswersThePullRequestPage(t *testing.T) {
	gh := &forge.GitHub{Run: func(args ...string) ([]byte, error) { return GH(args) }}
	detail, health := gh.PullRequestDetail(Repo, 412)
	if !health.OK {
		t.Fatalf("pull request health = %+v", health)
	}
	if detail.Title != "Add CSV export to billing" || len(detail.Files) != 4 {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Checks != forge.ChecksPassing {
		t.Errorf("checks = %s, want passing", detail.Checks)
	}
	if len(detail.Threads) != 2 || detail.Threads[0].Resolved || !detail.Threads[1].Resolved {
		t.Errorf("threads = %+v, want one unresolved and one resolved", detail.Threads)
	}
	if len(detail.CheckRuns) == 0 || len(detail.Files[0].Patch) == 0 {
		t.Errorf("detail lacks checks or patches: %+v", detail)
	}

	failing, health := gh.PullRequestDetail(Repo, 421)
	if !health.OK {
		t.Fatalf("failing pull request health = %+v", health)
	}
	if failing.Checks != forge.ChecksFailing {
		t.Errorf("421 checks = %s, want failing", failing.Checks)
	}
	if len(failing.Threads) != 1 || failing.Threads[0].Resolved {
		t.Errorf("421 threads = %+v, want one unresolved", failing.Threads)
	}
}

func TestDemoAcceptsAReviewWithoutPostingIt(t *testing.T) {
	gh := &forge.GitHub{Run: func(args ...string) ([]byte, error) { return GH(args) }}
	detail, health := gh.PullRequestDetail(Repo, 412)
	if !health.OK {
		t.Fatalf("pull request health = %+v", health)
	}
	if err := gh.SubmitReview(detail.NodeID, detail.HeadSHA, forge.ReviewApprove, "demo approval", nil); err != nil {
		t.Fatalf("SubmitReview: %v", err)
	}
}

func TestDemoBriefingNamesTheUnresolvedThreadAndTheDataIsSynthetic(t *testing.T) {
	got := Briefing(412)
	for _, want := range []string{"billing/export.go:14", "Unresolved threads", "Clean", "synthetic"} {
		if !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
			t.Errorf("briefing does not mention %q:\n%s", want, got)
		}
	}
	if got := Briefing(421); !strings.Contains(got, "unit-tests") || !strings.Contains(got, "request changes") {
		t.Errorf("421 briefing does not carry the failing check and recommendation:\n%s", got)
	}
}

func TestTheBiggestDemoChangeIsTheOldestAsk(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	asks := Requests(now)
	if len(asks) != 3 || asks[2].Number != 421 {
		t.Fatalf("requests = %+v", asks)
	}
	if !asks[2].TriggeredAt.Before(asks[0].TriggeredAt) || !asks[2].TriggeredAt.Before(now) {
		t.Fatalf("the largest change should be the oldest ask: %+v", asks)
	}
}

// The review batch asks GitHub about each pull request before admitting it;
// the demo answers that look so its pull requests can enter the batch.
func TestDemoAnswersTheBatchLiveLook(t *testing.T) {
	gh := &forge.GitHub{Run: func(args ...string) ([]byte, error) { return GH(args) }}
	var refs []workspec.Ref
	for _, pr := range PRs() {
		refs = append(refs, workspec.Ref{Kind: workspec.KindPR, Repo: Repo, Number: pr.Number})
	}
	prs, health := gh.PRs(refs)
	if !health.OK {
		t.Fatalf("live look failed: %+v", health)
	}
	if len(prs) != len(refs) {
		t.Fatalf("answered %d of %d pull requests", len(prs), len(refs))
	}
	for _, pr := range prs {
		if pr.State != forge.PROpen || !pr.Mergeable || !pr.MergeKnown || pr.CI.HeadSHA == "" {
			t.Fatalf("#%d read as %+v, want open, mergeable and headed", pr.Number, pr)
		}
	}
}
