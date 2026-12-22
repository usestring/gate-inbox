package opencode

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/boardhelper"
)

// A claimed standby and the replacement warmed after it are both live
// helpers when a board restarts; adoption keeps both rather than ending
// the older one, which a session is running on.
func TestAdoptionKeepsEveryStandby(t *testing.T) {
	home := t.TempDir()
	for _, pid := range []int{101, 102} {
		helper, err := boardhelper.Register(home, StandbyHelperKind(pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(helper.Close)
	}
	adopted := boardhelper.Adopt(home, 1)
	if len(adopted.Reaped) != 0 || len(adopted.Kept) != 2 {
		t.Fatalf("adopted %+v, want both standbys kept and none reaped", adopted)
	}
}
