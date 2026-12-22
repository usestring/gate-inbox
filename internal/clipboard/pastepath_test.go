package clipboard

import (
	"path/filepath"
	"testing"
)

// TestIsPastePathAgreesWithTheDirectoryCheck holds the name check in front of
// IsPastePath to the directory comparison behind it, over the spellings a path
// into the pastes directory can take: doubled and dotted separators, a step
// out and back, and a temp directory set with the same.
func TestIsPastePathAgreesWithTheDirectoryCheck(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp/gi-test//root/./")
	dir := pastesDir()
	words := []string{
		"", "why", "paste-1.png", pastesDirName, pastesDirName + "/paste-1.png",
		dir, dir + "/", dir + "/paste-1.png", dir + "//paste-1.png", dir + "/./paste-1.png",
		dir + "/sub/../paste-1.png", dir + "/sub/paste-1.png", dir + "x/paste-1.png",
		"/tmp/gi-test//root/./" + pastesDirName + "/paste-1.png",
		"/tmp/gi-test/root/" + pastesDirName + "/../" + pastesDirName + "/paste-1.png",
		"/elsewhere/" + pastesDirName + "/paste-1.png",
	}
	var yes, no int
	for _, word := range words {
		want := filepath.Dir(word) == dir
		if got := IsPastePath(word); got != want {
			t.Errorf("IsPastePath(%q) = %v, the directory check says %v", word, got, want)
		}
		if want {
			yes++
		} else {
			no++
		}
	}
	if yes == 0 || no == 0 {
		t.Fatalf("%d paste paths and %d other words; the table should hold both", yes, no)
	}
}
