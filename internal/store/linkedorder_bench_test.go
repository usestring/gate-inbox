package store

import (
	"fmt"
	"testing"
)

// BenchmarkOrderAndKeyListing is what a whole-board listing does with the
// rows it read once they are decoded: OrderLinkedSessions in the store's
// read, then ListKeys in sessioncmd's list, over the perf gate's 200 live
// rows. "unlinked" is a board with no migration link, "linked" one with ten
// linked pairs, the second of each filed further down its group.
//
// CI never runs benchmarks; this reproduces the numbers in the PR that added
// it. Delete it if keeping it up costs more than they are worth.
func BenchmarkOrderAndKeyListing(b *testing.B) {
	for _, linked := range []bool{false, true} {
		name := "unlinked"
		if linked {
			name = "linked"
		}
		b.Run(name, func(b *testing.B) {
			sessions := make([]Session, 200)
			for i := range sessions {
				group := fmt.Sprintf("g%d", i%4)
				sessions[i] = Session{ID: fmt.Sprintf("9ea7%04d", i), Name: fmt.Sprintf("fleet %04d", i), Tool: "claude", Status: "idle",
					Group: group, position: rowKey{Group: group, SortOrder: i, Created: int64(i), RowID: int64(i + 1)}}
			}
			if linked {
				for pair := range 10 {
					first, second := pair*8, pair*8+40
					link := fmt.Sprintf("m%d", pair)
					sessions[first].MigrationID, sessions[second].MigrationID = link, link
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ordered := OrderLinkedSessions(sessions)
				if keys := ListKeys(ordered); len(keys) != len(sessions) {
					b.Fatalf("%d keys for %d rows", len(keys), len(sessions))
				}
			}
		})
	}
}
