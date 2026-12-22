package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A child its parent archived, killed or hibernated is not news to relay:
// the end is recorded before the pane goes, so the pass that finds the pane
// gone already sees it. A child that died on its own still relays, and so
// does one whose recorded end is about an earlier launch.
func TestADeathSomebodyChoseIsNotRelayedToTheParent(t *testing.T) {
	launched := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name   string
		reason string
		// relaunched moves the child's launch past the recorded end.
		relaunched bool
		want       bool
	}{
		{name: "crashed", want: true},
		{name: "archived", reason: store.EndArchived},
		{name: "killed", reason: store.EndKilled},
		{name: "hibernated", reason: store.EndHibernated},
		{name: "parked", reason: store.EndParked},
		{name: "archived in an earlier life", reason: store.EndArchived, relaunched: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, st := pollerWithStore(t)
			p.delivery.ChildRests = new(true)
			parent := seedSession(t, st, store.Session{ID: "parent01", Name: "parent", Status: status.Working})
			child := seedSession(t, st, store.Session{ID: "child001", Name: "child", ParentID: parent.ID,
				Status: status.Working, AgentLaunchedAt: launched})
			if tc.reason != "" {
				if err := st.RecordEnd(child, tc.reason); err != nil {
					t.Fatal(err)
				}
			}
			if tc.relaunched {
				child.AgentLaunchedAt = launched.Add(time.Minute)
			}
			if got := p.childRest(child, status.Dead) != nil; got != tc.want {
				t.Fatalf("relayed = %v, want %v", got, tc.want)
			}
		})
	}
}
