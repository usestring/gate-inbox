package followup

import (
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// TestGitHubSourceLive reads real pull requests and Actions runs through gh,
// read-only, so what the board parses can be set beside what GitHub shows.
// It needs a gh login and names its targets, space-separated:
//
//	GATE_INBOX_E2E_GH_PRS="owner/repo#1 owner/repo#2"
//	GATE_INBOX_E2E_GH_RUNS="owner/repo/runs/123 owner/repo/runs/1"
//
// It asserts only what holds for any target: each gets exactly one answer.
// The logged lines are the evidence to compare.
func TestGitHubSourceLive(t *testing.T) {
	prs := strings.Fields(os.Getenv("GATE_INBOX_E2E_GH_PRS"))
	runs := strings.Fields(os.Getenv("GATE_INBOX_E2E_GH_RUNS"))
	if len(prs)+len(runs) == 0 {
		t.Skip("GATE_INBOX_E2E_GH_PRS and GATE_INBOX_E2E_GH_RUNS unset")
	}
	src := NewGitHubSource()
	for i, target := range prs {
		norm, err := NormalizeTarget(store.FollowUpPRChecks, target)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		prs[i] = norm
	}
	found, failed := src.PullRequests(prs)
	for _, target := range prs {
		pr, ok := found[target]
		cerr, bad := failed[target]
		if ok == bad {
			t.Errorf("%s: found=%v failed=%v, want exactly one", target, ok, bad)
			continue
		}
		if bad {
			t.Logf("pr %s: cannot check (permanent=%v): %s", target, cerr.Permanent, cerr.Reason)
			continue
		}
		checks := lookPR(store.FollowUp{Kind: store.FollowUpPRChecks, Target: target}, pr)
		closed := lookPR(store.FollowUp{Kind: store.FollowUpPRClosed, Target: target}, pr)
		t.Logf("pr %s: state=%s checks=%s failing=%d | pr_checks met=%v %q | pr_closed met=%v %q",
			target, pr.State, pr.Checks, pr.FailingChecks, checks.met, checks.seen, closed.met, closed.seen)
	}
	for _, target := range runs {
		norm, err := NormalizeTarget(store.FollowUpRun, target)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		repo, id := splitRun(norm)
		run, cerr := src.Run(repo, id)
		if cerr != nil {
			t.Logf("run %s: cannot check (permanent=%v): %s", norm, cerr.Permanent, cerr.Reason)
			continue
		}
		t.Logf("run %s: status=%s conclusion=%s name=%q", norm, run.Status, run.Conclusion, run.Name)
	}
}
