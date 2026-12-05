package agentsession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	agyFresh = "c9a4489d-8dba-4b04-b48e-9558fab54d04"
	agyOther = "44075d1f-1fa6-481a-b95a-4bb34fbbe730"
)

// agyRoot lays out agy's data directory: last_conversations.json mapping
// directories to ids, and a conversations/<id>.db per entry in written,
// stamped with the time given.
func agyRoot(t *testing.T, last map[string]string, written map[string]time.Time) string {
	t.Helper()
	root := t.TempDir()
	if last != nil {
		data, err := json.Marshal(last)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, "cache", "last_conversations.json"), string(data), time.Now())
	}
	for name, at := range written {
		writeFile(t, filepath.Join(root, "conversations", name), "sqlite", at)
	}
	return root
}

func TestCaptureAntigravityTakesTheConversationWrittenSinceLaunch(t *testing.T) {
	launched := time.Now()
	cwd := t.TempDir()
	root := agyRoot(t,
		map[string]string{cwd: agyFresh, "/elsewhere": agyOther},
		map[string]time.Time{agyFresh + ".db": launched.Add(2 * time.Second), agyOther + ".db": launched.Add(time.Second)})
	id, ok := captureAntigravity(root, cwd, launched, nil)
	if !ok || id != agyFresh {
		t.Fatalf("capture = %q, %v; want %s", id, ok, agyFresh)
	}
}

func TestCaptureAntigravityCountsTheWriteAheadLog(t *testing.T) {
	// The .db is from before the launch, but the turn sits in the -wal
	// until SQLite checkpoints it.
	launched := time.Now()
	cwd := t.TempDir()
	root := agyRoot(t, map[string]string{cwd: agyFresh}, map[string]time.Time{
		agyFresh + ".db":     launched.Add(-time.Hour),
		agyFresh + ".db-wal": launched.Add(time.Second),
	})
	if id, ok := captureAntigravity(root, cwd, launched, nil); !ok || id != agyFresh {
		t.Fatalf("capture = %q, %v; want %s from its -wal", id, ok, agyFresh)
	}
}

func TestCaptureAntigravityRefusesAConversationFromBeforeTheLaunch(t *testing.T) {
	// The map still names the directory's previous conversation until agy
	// writes the new one; taking it would revive the wrong conversation.
	launched := time.Now()
	cwd := t.TempDir()
	root := agyRoot(t, map[string]string{cwd: agyFresh}, map[string]time.Time{agyFresh + ".db": launched.Add(-time.Hour)})
	if id, ok := captureAntigravity(root, cwd, launched, nil); ok {
		t.Fatalf("captured stale %q", id)
	}
	// Within the clock slack it still counts.
	root = agyRoot(t, map[string]string{cwd: agyFresh}, map[string]time.Time{agyFresh + ".db": launched.Add(-clockSlack / 2)})
	if id, ok := captureAntigravity(root, cwd, launched, nil); !ok || id != agyFresh {
		t.Fatalf("capture = %q, %v; want %s inside the clock slack", id, ok, agyFresh)
	}
}

func TestCaptureAntigravityLeavesAClaimedConversation(t *testing.T) {
	launched := time.Now()
	cwd := t.TempDir()
	root := agyRoot(t, map[string]string{cwd: agyFresh}, map[string]time.Time{agyFresh + ".db": launched.Add(time.Second)})
	if id, ok := captureAntigravity(root, cwd, launched, map[string]bool{agyFresh: true}); ok {
		t.Fatalf("captured %q, which another session holds", id)
	}
}

func TestCaptureAntigravityMatchesTheDirectoryThroughSymlinks(t *testing.T) {
	launched := time.Now()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	// agy keys the map by the resolved directory; the board knows the link.
	root := agyRoot(t, map[string]string{real: agyFresh}, map[string]time.Time{agyFresh + ".db": launched.Add(time.Second)})
	if id, ok := captureAntigravity(root, link, launched, nil); !ok || id != agyFresh {
		t.Fatalf("capture through a symlink = %q, %v; want %s", id, ok, agyFresh)
	}
}

func TestCaptureAntigravityWithoutItsFiles(t *testing.T) {
	launched := time.Now()
	cwd := t.TempDir()
	for name, root := range map[string]string{
		"no map":               agyRoot(t, nil, map[string]time.Time{agyFresh + ".db": launched.Add(time.Second)}),
		"directory not in it":  agyRoot(t, map[string]string{"/elsewhere": agyFresh}, map[string]time.Time{agyFresh + ".db": launched.Add(time.Second)}),
		"no conversation file": agyRoot(t, map[string]string{cwd: agyFresh}, nil),
		"malformed id":         agyRoot(t, map[string]string{cwd: "../../etc/passwd"}, nil),
	} {
		if id, ok := captureAntigravity(root, cwd, launched, nil); ok {
			t.Errorf("%s: captured %q", name, id)
		}
	}
	root := agyRoot(t, nil, nil)
	writeFile(t, filepath.Join(root, "cache", "last_conversations.json"), "{not json", time.Now())
	if id, ok := captureAntigravity(root, cwd, launched, nil); ok {
		t.Errorf("unreadable map: captured %q", id)
	}
}
