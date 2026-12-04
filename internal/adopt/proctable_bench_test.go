package adopt

import "testing"

// One snapshot of this machine's process table, which the naming sweep and
// the adoption scan each take every pass. Run it on a loaded box: the cost
// is per process.
func BenchmarkNewProcTable(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		NewProcTable()
	}
}
