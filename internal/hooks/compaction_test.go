package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
)

func events(t *testing.T, log string) []Event {
	t.Helper()
	var out []Event
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		ev, ok := parseEvent(line)
		if !ok {
			t.Fatalf("unparsable line %q", line)
		}
		out = append(out, ev)
	}
	return out
}

func TestIdleCompactionReadsTheRestBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name, log, rest string
		ok              bool
	}{
		{"running", "finished Stop\nworking PreCompact", status.Finished, true},
		{"done", "finished Stop\nworking PreCompact\nidle PostCompact", status.Finished, true},
		{"twice", "idle SessionStart\nworking PreCompact\nidle PostCompact\nworking PreCompact\nidle PostCompact", status.Idle, true},
		{"after an error", "errored StopFailure\nworking PreCompact\nidle PostCompact", status.Errored, true},
		{"mid-turn", "working PostToolUse\nworking PreCompact\nidle PostCompact", "", false},
		{"turn after it", "finished Stop\nworking PreCompact\nidle PostCompact\nworking UserPromptSubmit", "", false},
		{"no compaction", "working UserPromptSubmit\nfinished Stop", "", false},
		{"a stray done line", "finished Stop\nidle PostCompact\nidle PostCompact", "", false},
		{"log starts at it", "working PreCompact\nidle PostCompact", "", false},
	} {
		rest, ok := IdleCompaction(events(t, tc.log))
		if ok != tc.ok || rest != tc.rest {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, rest, ok, tc.rest, tc.ok)
		}
	}
}

// A compaction is not work: a pass that finds only one since its last look
// has missed no turn.
func TestRanTurnDoesNotCountACompaction(t *testing.T) {
	if RanTurn(events(t, "working PreCompact\nidle PostCompact")) {
		t.Fatal("a compaction counted as a turn")
	}
	if !RanTurn(events(t, "working PreCompact\nidle PostCompact\nworking UserPromptSubmit\nfinished Stop")) {
		t.Fatal("a turn after a compaction was not counted")
	}
}

func TestRecentEventsReadsTheTailOfALongLog(t *testing.T) {
	m := NewManager(t.TempDir())
	path := m.StatusFile("tail0001")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	log := strings.Repeat("working PostToolUse\n", 500) + "finished Stop\nworking PreCompact\nidle PostCompact\n"
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got := m.RecentEvents("tail0001")
	if rest, ok := IdleCompaction(got); !ok || rest != status.Finished {
		t.Fatalf("IdleCompaction(%v) = (%q, %v), want finished", got, rest, ok)
	}
}
