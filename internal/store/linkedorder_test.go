package store

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

// OrderLinkedSessions and ListKeys order rows by index rather than by
// copying them into blocks, and must still order and key every board as the
// blocks did: each linked row drawn up beside the first row of its
// migration, group and parent, every other row left where it was, and a
// repeated row drawn up beside its first appearance.
func TestLinkedOrderMatchesMigrationBlocks(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for board := range 500 {
		n := rng.IntN(40)
		sessions := make([]Session, n)
		for i := range sessions {
			group := fmt.Sprintf("g%d", rng.IntN(3))
			sess := Session{ID: fmt.Sprintf("s%02d", i), Group: group, ParentID: []string{"", "p1", "p2"}[rng.IntN(3)],
				position: rowKey{Group: group, SortOrder: rng.IntN(5), Created: rng.Int64N(1000), RowID: int64(i + 1)}}
			// Some boards have no link at all, the case nearly every
			// listing hits; the rest link a third of their rows.
			if board%4 != 0 && rng.IntN(3) == 0 {
				sess.MigrationID = fmt.Sprintf("m%d", rng.IntN(4))
			}
			sessions[i] = sess
		}
		// Some boards list a row twice, as the UI's tree guards against;
		// the blocks drew the repeat up beside its first appearance.
		if board%5 == 4 && n > 0 {
			sessions = slices.Insert(sessions, rng.IntN(n+1), sessions[rng.IntN(n)])
		}
		blocks := migrationBlocks(sessions)
		want := flattenMigrationBlocks(blocks)
		got := OrderLinkedSessions(sessions)
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("board %d: OrderLinkedSessions = %v, want %v", board, rowIDs(got), rowIDs(want))
		}
		var wantKeys []ListKey
		for _, block := range blocks {
			for _, sess := range block {
				wantKeys = append(wantKeys, ListKey{Lead: block[0].position, Row: sess.position})
			}
		}
		if keys := ListKeys(sessions); len(keys) != len(wantKeys) || (len(wantKeys) > 0 && !reflect.DeepEqual(keys, wantKeys)) {
			t.Fatalf("board %d: ListKeys = %+v, want %+v", board, keys, wantKeys)
		}
		// The order is stable: ordering an ordered board moves nothing.
		if again := OrderLinkedSessions(got); !reflect.DeepEqual(again, got) {
			t.Fatalf("board %d: ordering twice = %v, want %v", board, rowIDs(again), rowIDs(got))
		}
	}
}

func rowIDs(sessions []Session) []string {
	out := make([]string, len(sessions))
	for i, sess := range sessions {
		out[i] = sess.ID
	}
	return out
}
