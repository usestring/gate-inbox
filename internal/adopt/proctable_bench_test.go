package adopt

import (
	"os"
	"testing"
)

// One snapshot of this machine's process table, which the naming sweep and
// the adoption scan each take every pass. Run it on a loaded box: the cost
// is per process.
func BenchmarkNewProcTable(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		NewProcTable()
	}
}

// BenchmarkProcTableScan is what a scan actually pays: build the table and
// walk one pane's tree, here this process's own. Run it on a box with a
// large process table: the eager table's cost is per process on the machine
// while the walk's is per descendant, and that gap is the lazy table's gain.
var sinkPIDs []int

func BenchmarkProcTableScan(b *testing.B) {
	b.ReportAllocs()
	self := int32(os.Getpid())
	for b.Loop() {
		sinkPIDs = NewProcTable().PIDs(self)
	}
}
