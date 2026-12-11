package adopt

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAppendPIDsParsesAChildrenFile(t *testing.T) {
	for raw, want := range map[string][]int32{
		"":                              nil,
		"123 ":                          {123},
		"123 45 6 ":                     {123, 45, 6},
		"123 45":                        {123, 45},
		" 7\n8 ":                        {7, 8},
		"2147483647 ":                   {2147483647},
		"2147483648 ":                   nil,
		"99999999999999999999999999 5 ": {5},
	} {
		if got := appendPIDs(nil, []byte(raw)); !slices.Equal(got, want) {
			t.Errorf("appendPIDs(%q) = %v, want %v", raw, got, want)
		}
	}
	if got := appendPIDs([]int32{1}, []byte("2 ")); !slices.Equal(got, []int32{1, 2}) {
		t.Errorf("appendPIDs onto {1} = %v, want [1 2]", got)
	}
}

// A pid's children are split across its threads' lists, each thread holding
// the children it forked, so the lazy read merges every thread's file.
func TestReadChildListsMergesEveryThread(t *testing.T) {
	root := t.TempDir()
	for tid, children := range map[string]string{"100": "101 102 ", "105": "103 ", "107": ""} {
		dir := filepath.Join(root, "100", "task", tid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "children"), []byte(children), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := readChildLists(root, 100)
	slices.Sort(got)
	if want := []int32{101, 102, 103}; !slices.Equal(got, want) {
		t.Errorf("readChildLists(100) = %v, want %v", got, want)
	}
	if got := readChildLists(root, 999); len(got) != 0 {
		t.Errorf("readChildLists(gone pid) = %v, want none", got)
	}
}
