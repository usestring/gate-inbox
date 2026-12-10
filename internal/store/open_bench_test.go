package store

import (
	"fmt"
	"path/filepath"
	"testing"
)

// openBenchBoard is an up-to-date database with a board's worth of rows,
// which is what every Open after the first on a build finds.
func openBenchBoard(b *testing.B) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	for i := range 500 {
		if err := st.CreateSession(sample(fmt.Sprintf("s%03d", i), "g1")); err != nil {
			b.Fatal(err)
		}
	}
	st.Close()
	return path
}

// BenchmarkOpenFirstInProcess is the first Open of a current database in a
// process: a hook, an MCP server or a CLI command starting.
func BenchmarkOpenFirstInProcess(b *testing.B) {
	path := openBenchBoard(b)
	for b.Loop() {
		migrated.Clear()
		st, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}
		st.Close()
	}
}

// BenchmarkOpenAgain is a later Open in the same process, which the board
// does for each session an extension asks about.
func BenchmarkOpenAgain(b *testing.B) {
	path := openBenchBoard(b)
	st, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	st.Close()
	for b.Loop() {
		st, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}
		st.Close()
	}
}
