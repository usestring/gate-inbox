//go:build linux

package adopt

import (
	"os"
	"slices"
	"testing"
)

func TestStatParentCountsFromTheLastParenthesis(t *testing.T) {
	for line, want := range map[string]int32{
		"1234 (claude) S 77 1234 1234 0 -1 4194560 0 0":         77,
		"99 (sh -c (x) ) y) R 4321 99 99 0 -1 0 0 0":            4321,
		"5 (kworker/0:0H-events_highpri) I 2 0 0 0 -1 69238880": 2,
	} {
		got, ok := statParent([]byte(line))
		if !ok || got != want {
			t.Errorf("statParent(%q) = %d, %v; want %d", line, got, ok, want)
		}
	}
	for _, line := range []string{"", "12 (truncated", "12 (x) S"} {
		if _, ok := statParent([]byte(line)); ok {
			t.Errorf("statParent(%q) read a parent", line)
		}
	}
}

// The table read from /proc finds this test under its parent, as the
// gopsutil one did.
func TestReadParentsFindsThisProcess(t *testing.T) {
	children := readParents()
	if !slices.Contains(children[int32(os.Getppid())], int32(os.Getpid())) {
		t.Fatalf("pid %d is not among parent %d's children %v", os.Getpid(), os.Getppid(), children[int32(os.Getppid())])
	}
}
