package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	continuedFrom  = "0b6c1d2e-3f40-4a51-8b62-7c83d94ea5f6"
	continuedNext  = "1c7d2e3f-4051-4b62-9c73-8d94ea5fb607"
	continuedLater = "2d8e3f40-5162-4c73-ad84-9ea5fb60c718"
	continuedOther = "3e9f4051-6273-4d84-be95-afb60c71d829"
)

// writeContinued writes conversation id's transcript under home's project
// directory dir: a turn, then a continued-in record for each of next, each
// followed by the bookkeeping Claude Code can still append after one.
func writeContinued(t *testing.T, home, dir, id string, next ...string) {
	t.Helper()
	lines := []string{
		`{"type":"user","sessionId":"` + id + `","message":{"role":"user","content":"start"}}`,
		`{"type":"assistant","sessionId":"` + id + `","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`,
	}
	for _, to := range next {
		lines = append(lines,
			`{"type":"continued-in","timestamp":"2026-01-02T03:04:05.000Z","sessionId":"`+id+`","continuedInSessionId":"`+to+`"}`,
			`{"type":"last-prompt","lastPrompt":"start","sessionId":"`+id+`"}`)
	}
	path := filepath.Join(home, "projects", dir, id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Backgrounding a Claude Code session goes on with the conversation under a
// new id, and the old transcript's continued-in record is what says so. The
// link is followed through every later move, and only forward.
func TestContinuesFollowsClaudeCodesContinuedInRecords(t *testing.T) {
	home := t.TempDir()
	const cwd = "/work/repo"
	writeContinued(t, home, projectDir(cwd), continuedFrom, continuedNext)
	// The next one went on in another checkout, which only the walk over the
	// project directories finds.
	writeContinued(t, home, "-elsewhere", continuedNext, continuedLater)
	writeContinued(t, home, projectDir(cwd), continuedLater)

	for _, tc := range []struct {
		from, to string
		want     bool
	}{
		{continuedFrom, continuedNext, true},
		{continuedFrom, continuedLater, true},
		{continuedNext, continuedLater, true},
		{continuedNext, continuedFrom, false},
		{continuedLater, continuedNext, false},
		{continuedFrom, continuedOther, false},
		{continuedFrom, continuedFrom, false},
		{"", continuedNext, false},
		{continuedFrom, "", false},
	} {
		if got := Continues(home, tc.from, tc.to, cwd); got != tc.want {
			t.Errorf("Continues(%s -> %s) = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

// Only Claude Code's own record links two conversations: a message that
// quotes one, a record naming an id that is not a UUID, and a conversation
// with no transcript link nothing.
func TestContinuesTakesOnlyAContinuedInRecord(t *testing.T) {
	home := t.TempDir()
	quoted := `{\"type\":\"continued-in\",\"continuedInSessionId\":\"` + continuedNext + `\"}`
	lines := []string{
		`{"type":"user","sessionId":"` + continuedFrom + `","message":{"role":"user","content":"` + quoted + `"}}`,
		`{"type":"continued-in","sessionId":"` + continuedFrom + `","continuedInSessionId":"../../../etc/passwd"}`,
		`{"type":"continued-in","sessionId":"` + continuedFrom + `","continuedInSessionId":"` + strings.ToUpper(continuedLater) + `"}`,
	}
	path := filepath.Join(home, "projects", "-work", continuedFrom+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := continuedIn(path); len(got) != 0 {
		t.Fatalf("continuedIn = %q, want nothing", got)
	}
	if Continues(home, continuedFrom, continuedNext, "/work") {
		t.Fatal("a quoted record linked two conversations")
	}
	if Continues(home, continuedOther, continuedNext, "/work") {
		t.Fatal("a conversation with no transcript linked to another")
	}
}

// Two conversations that each say they continued in the other are a loop,
// not a path to a third.
func TestContinuesStopsOnALoop(t *testing.T) {
	home := t.TempDir()
	writeContinued(t, home, "-work", continuedFrom, continuedNext)
	writeContinued(t, home, "-work", continuedNext, continuedFrom)
	if Continues(home, continuedFrom, continuedOther, "/work") {
		t.Fatal("a loop reached a conversation neither names")
	}
}
