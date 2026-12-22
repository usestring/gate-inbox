//go:build linux

package adopt

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// fakeProcTree writes a small process tree in stat and children-list shape:
//
//	1 ── 100 ──┬── 101 ── 103
//	           └── 102
func fakeProcTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	ppid := map[int32]int32{100: 1, 101: 100, 102: 100, 103: 101}
	children := map[int32]map[int32]string{
		100: {100: "101 102 "},
		101: {101: "103 "},
		102: {102: ""},
		103: {103: ""},
	}
	for pid, parent := range ppid {
		dir := filepath.Join(root, fmt.Sprint(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (fake) S %d %d %d 0 -1 0 0 0\n", pid, parent, pid, pid)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		for tid, list := range children[pid] {
			tdir := filepath.Join(dir, "task", fmt.Sprint(tid))
			if err := os.MkdirAll(tdir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tdir, "children"), []byte(list), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func eagerTableAt(root string) *ProcTable {
	table := &ProcTable{children: readParentsAt(root)}
	for _, children := range table.children {
		sort.Slice(children, func(i, j int) bool { return children[i] < children[j] })
	}
	return table
}

// The lazy table must answer what the eager snapshot answers over the same
// tree: same children per pid, same walk, same nothing for a gone pid.
func TestLazyTableMatchesTheEagerOne(t *testing.T) {
	root := fakeProcTree(t)
	eager := eagerTableAt(root)
	lazy := &ProcTable{children: map[int32][]int32{}, root: root}

	for pid := range map[int32]bool{100: true, 101: true, 102: true, 103: true, 999: true} {
		if got, want := lazy.kids(pid), eager.kids(pid); !slices.Equal(got, want) {
			t.Errorf("kids(%d): lazy %v, eager %v", pid, got, want)
		}
	}
	if got, want := lazy.PIDs(100), eager.PIDs(100); !slices.Equal(got, want) {
		t.Errorf("PIDs(100): lazy %v, eager %v", got, want)
	}
}

// A lazy table reads a pid's children once: a fork after the first read is
// invisible to it, as it is to the snapshot, while a pid not yet read still
// sees its current children.
func TestLazyTableMemoisesWhatItRead(t *testing.T) {
	root := fakeProcTree(t)
	lazy := &ProcTable{children: map[int32][]int32{}, root: root}

	if got := lazy.kids(100); !slices.Equal(got, []int32{101, 102}) {
		t.Fatalf("kids(100) = %v, want [101 102]", got)
	}
	for pid, list := range map[int32]string{100: "101 102 199 ", 101: "103 198 "} {
		path := filepath.Join(root, fmt.Sprint(pid), "task", fmt.Sprint(pid), "children")
		if err := os.WriteFile(path, []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := lazy.kids(100); !slices.Equal(got, []int32{101, 102}) {
		t.Errorf("kids(100) after a later fork = %v, want the memoised [101 102]", got)
	}
	if got := lazy.kids(101); !slices.Equal(got, []int32{103, 198}) {
		t.Errorf("kids(101) first read after the fork = %v, want [103 198]", got)
	}
}
