package sessioncmd

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// The brief is taken only from the session reviewing the pull request, is pinned to the head that
// session read, and reads as outdated once the pull request moves on.
func TestPRBriefIsPinnedToTheReviewingSessionsHead(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	ask := store.ReviewRequest{Repo: "example/api", Number: 7, Trigger: "requested", TriggerID: "R_1", HeadSHA: "aaaaaaa"}
	if _, err := st.UpsertReviewRequests([]store.ReviewRequest{ask}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.AttachReviewSession(ask.Repo, ask.Number, "a1", ask.HeadSHA, now); err != nil {
		t.Fatal(err)
	}
	in := PRBriefInput{Repo: ask.Repo, Number: ask.Number, Summary: "Adds a cache.", Relevance: " Live ", NextStep: "merge it"}

	for _, bad := range []struct {
		session string
		in      PRBriefInput
		want    string
	}{
		{"a1", PRBriefInput{Repo: ask.Repo, Number: ask.Number, Summary: "x", Relevance: "maybe", NextStep: "y"}, "relevance"},
		{"a1", PRBriefInput{Repo: ask.Repo, Number: ask.Number, Summary: "x", Relevance: "live"}, "next step"},
		{"a1", PRBriefInput{Repo: ask.Repo, Number: 8, Summary: "x", Relevance: "live", NextStep: "y"}, "no open review ask"},
		{"b2", in, "another review session"},
	} {
		if _, err := PRBrief(dir, bad.session, bad.in, now); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("PRBrief(%s, %+v) error = %v, want one about %q", bad.session, bad.in, err, bad.want)
		}
	}

	ask.HeadSHA = "bbbbbbb"
	if _, err := st.UpsertReviewRequests([]store.ReviewRequest{ask}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := PRBrief(dir, "a1", in, now); err != nil {
		t.Fatal(err)
	}
	open, err := st.OpenReviewRequests()
	if err != nil || len(open) != 1 || open[0].Brief == nil {
		t.Fatalf("open = %+v, err = %v; want the ask with its brief", open, err)
	}
	b := open[0].Brief
	if b.HeadSHA != "aaaaaaa" || b.SessionID != "a1" || b.Relevance != store.RelevanceLive || b.NextStep != "merge it" {
		t.Fatalf("brief = %+v; want a1's live brief on the head it read", b)
	}
	if !b.OutdatedFor(open[0].HeadSHA) {
		t.Fatal("a brief on an earlier head does not read as outdated")
	}
}
