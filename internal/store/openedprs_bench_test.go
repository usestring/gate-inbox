package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BenchmarkOpenedPRs is one row's lookup on a board of the operator's shape:
// 800 rows, each holding a pane snapshot of about 5KB. The board asks it of
// every live row on every work pass.
func BenchmarkOpenedPRs(b *testing.B) {
	st, err := Open(filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	snapshot := strings.Repeat("⏺ Bash(go test ./...)\n  ⎿  ok\n", 180)
	snapshots := map[string]string{}
	for i := range 800 {
		id := fmt.Sprintf("s%04d", i)
		if err := st.CreateSession(Session{ID: id, Name: id, Tool: "claude", Cwd: "/repo", Status: "idle"}); err != nil {
			b.Fatal(err)
		}
		snapshots[id] = snapshot
	}
	if err := st.SetSnapshots(snapshots); err != nil {
		b.Fatal(err)
	}
	if err := st.RecordOpenedPRs("s0001", []string{"https://github.com/o/r/pull/1"}, time.Now()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := st.OpenedPRs("s0001"); err != nil {
			b.Fatal(err)
		}
	}
}
