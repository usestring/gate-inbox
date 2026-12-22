package sessioncmd

import (
	"strings"
	"testing"
)

func TestFormatSessionNamesTheWorkerAChildRunsOn(t *testing.T) {
	session := Session{ID: "beef", Name: "child", Tool: "claude", Directory: "/w/repo", Host: "worker", Status: "working", Running: true}
	if line := FormatSession(session); !strings.Contains(line, "child (id beef) running claude on worker worker at /w/repo") {
		t.Fatalf("FormatSession = %q", line)
	}
	lines := CompactSessionLines(SessionList{Sessions: []Session{session}})
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "in repo on worker") {
		t.Fatalf("CompactSessionLines = %q", lines)
	}
}
