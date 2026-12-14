package store

import (
	"testing"
	"time"
)

// An ask's origin is the session the board saw paste the link, else one the body names by board
// or agent session id. Once recorded it outlasts the sighting.
func TestReviewOriginIsResolvedOnceAndKept(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	for _, id := range []string{"opener", "named", "agent"} {
		if err := s.CreateSession(Session{ID: id, Name: id, Tool: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAgentSessionID("agent", "ses_agentConversation"); err != nil {
		t.Fatal(err)
	}
	seen := mineAsk(1, false)
	if _, err := s.db.Exec(`INSERT INTO session_prs(session_id,url,first_seen) VALUES('opener',?,?)`, seen.URL, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	seen.OriginHints = []string{"named"}
	byName := mineAsk(2, false)
	byName.OriginHints = []string{"elsewhere", "named"}
	byAgent := mineAsk(3, false)
	byAgent.OriginHints = []string{"ses_agentConversation"}
	unknown := mineAsk(4, false)
	unknown.OriginHints = []string{"elsewhere"}
	if _, err := s.UpsertReviewRequests([]ReviewRequest{seen, byName, byAgent, unknown}, now); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "opener", 2: "named", 3: "agent", 4: ""}
	check := func(when string) {
		t.Helper()
		open, err := s.OpenReviewRequests()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range open {
			if r.OriginSessionID != want[r.Number] {
				t.Errorf("%s: #%d origin = %q, want %q", when, r.Number, r.OriginSessionID, want[r.Number])
			}
		}
	}
	check("first fetch")

	if _, err := s.db.Exec(`DELETE FROM session_prs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertReviewRequests([]ReviewRequest{mineAsk(1, false)}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check("after the sighting is gone")
}
