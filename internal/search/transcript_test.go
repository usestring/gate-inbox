package search

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pi turn, and a tool result, in the shape pi writes them: one JSON object
// per line, tool results carrying most of the bytes.
func piLine(role, text string) string {
	return `{"type":"message","id":"m","message":{"role":"` + role + `","content":"` + text + `"}}`
}

func piToolResult(payload string) string {
	return `{"type":"message","id":"t","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"` + payload + `"}]}}`
}

func claudeRecord(role, text, at string) string {
	return `{"type":"` + role + `","timestamp":"` + at + `","message":{"role":"` + role + `","content":"` + text + `"}}`
}

func writeTranscriptLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTranscriptLines(t *testing.T, path string, lines ...string) int64 {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	added := strings.Join(lines, "\n") + "\n"
	if _, err := file.WriteString(added); err != nil {
		t.Fatal(err)
	}
	return int64(len(added))
}

// Reading a file nobody touched is a stat, not a parse: the held conversation
// is answered from memory even when the bytes on disk say something else.
func TestTranscriptReaderDoesNotReReadAnUnchangedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	writeTranscriptLines(t, path, piLine("user", "first"))
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}

	first, err := reader.Read(target, "")
	if err != nil || len(first.Messages) != 1 || first.Messages[0].Text != "first" {
		t.Fatalf("first read = %+v, %v", first, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Same length, same modification time: nothing marks the file changed, so
	// nothing may be read again. A re-read would report the new text.
	if err := os.WriteFile(path, []byte(piLine("user", "other")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	again, err := reader.Read(target, "")
	if err != nil || len(again.Messages) != 1 || again.Messages[0].Text != "first" {
		t.Fatalf("a file whose stamp did not move was read again: %+v, %v", again, err)
	}
}

// A growing session costs the bytes written since the last read, and the
// offset lands on the line boundary the next read can append to.
func TestTranscriptReaderFoldsOnlyWhatWasAppended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	writeTranscriptLines(t, path, piLine("user", "open the pr"))
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}

	if _, err := reader.Read(target, ""); err != nil {
		t.Fatal(err)
	}
	folded := reader.files[path]
	if folded == nil {
		t.Fatal("nothing was held after a read")
	}
	from := folded.offset
	added := appendTranscriptLines(t, path, piLine("assistant", "done"))
	conv, err := reader.Read(target, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != 2 || conv.Messages[1].Text != "done" {
		t.Fatalf("appended turn missing: %+v", conv.Messages)
	}
	if grew := folded.offset - from; grew != added {
		t.Fatalf("folded %d bytes for a %d byte append", grew, added)
	}
}

// A turn still being written is left for the next read rather than parsed
// halfway, and the read that sees its newline picks it up whole.
func TestTranscriptReaderLeavesAHalfWrittenLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	line := piLine("user", "still typing")
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}

	conv, err := reader.Read(target, "")
	if err != nil || len(conv.Messages) != 0 {
		t.Fatalf("a half-written record was read: %+v, %v", conv, err)
	}
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err = reader.Read(target, "")
	if err != nil || len(conv.Messages) != 1 || conv.Messages[0].Text != "still typing" {
		t.Fatalf("the finished record was not read: %+v, %v", conv, err)
	}

	// The same holds for a line arriving on a session already being followed.
	half := piLine("user", "half of a record")
	if _, err := reader.Read(target, ""); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(half[:len(half)/2]); err != nil {
		t.Fatal(err)
	}
	file.Close()
	conv, err = reader.Read(target, "")
	if err != nil || len(conv.Messages) != 1 {
		t.Fatalf("half a record was read as a turn: %+v, %v", conv.Messages, err)
	}
	file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(half[len(half)/2:] + "\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	conv, err = reader.Read(target, "")
	if err != nil || len(conv.Messages) != 2 || conv.Messages[1].Text != "half of a record" {
		t.Fatalf("the finished record was not folded: %+v, %v", conv.Messages, err)
	}
}

// An unseen file is opened from its end. A conversation whose prose is older
// than the window is reported as beginning later than the file does, rather
// than paid for in full.
func TestTranscriptReaderOpensFromTheEndOfALongFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	writeTranscriptLines(t, path,
		piLine("user", "the first thing I asked"),
		piToolResult(strings.Repeat("tool output ", 400)),
		piLine("assistant", "the last thing I said"),
	)
	reader := &TranscriptReader{files: map[string]*heldTranscript{}, first: 256, largest: 512, enough: 2}
	conv, err := reader.Read(Target{Tool: ToolPi, Path: path}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !conv.Truncated {
		t.Fatalf("a read that began past the file's start did not say so: %+v", conv)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if held := reader.files[path]; held == nil || held.offset != info.Size() {
		t.Fatalf("held offset = %+v, want the end of the file (%d)", held, info.Size())
	}
	// A window this small cannot reach prose 6KB back, so the opening turn is
	// not held; what follows an append still is.
	added := appendTranscriptLines(t, path, piLine("user", "and then?"))
	conv, err = reader.Read(Target{Tool: ToolPi, Path: path}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) == 0 || conv.Messages[len(conv.Messages)-1].Text != "and then?" {
		t.Fatalf("the appended turn is missing: %+v", conv.Messages)
	}
	if held := reader.files[path]; held.offset != info.Size()+added {
		t.Fatalf("offset = %d, want %d", held.offset, info.Size()+added)
	}
}

// A long session keeps its newest turns and forgets the rest, so a board left
// open does not grow with every session it has drawn.
func TestTranscriptReaderBoundsWhatItHolds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	var lines []string
	for i := 0; i < maxMessages+50; i++ {
		lines = append(lines, piLine("user", "turn "+strings.Repeat("x", i%7)))
	}
	writeTranscriptLines(t, path, lines...)
	conv, err := NewTranscriptReader().Read(Target{Tool: ToolPi, Path: path}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Messages) != maxMessages {
		t.Fatalf("held %d turns, want %d", len(conv.Messages), maxMessages)
	}
	if !conv.Truncated {
		t.Fatal("a conversation that lost its opening did not say so")
	}
	if len(conv.Times) != len(conv.Messages) {
		t.Fatalf("%d times for %d messages", len(conv.Times), len(conv.Messages))
	}
}

// A file replaced by a shorter one under the same path is read again: the
// offsets belong to the file that was there, not to the name.
func TestTranscriptReaderStartsOverWhenTheFileGetsShorter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	writeTranscriptLines(t, path, piLine("user", "one"), piLine("assistant", "two"))
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}
	if conv, err := reader.Read(target, ""); err != nil || len(conv.Messages) != 2 {
		t.Fatalf("first read = %+v, %v", conv, err)
	}
	writeTranscriptLines(t, path, piLine("user", "replaced"))
	conv, err := reader.Read(target, "")
	if err != nil || len(conv.Messages) != 1 || conv.Messages[0].Text != "replaced" {
		t.Fatalf("a shortened file was not read again: %+v, %v", conv, err)
	}
}

// The reader holds a handful of rows, not every row the operator has walked
// past.
func TestTranscriptReaderEvictsTheLeastRecentlyReadFile(t *testing.T) {
	dir := t.TempDir()
	reader := NewTranscriptReader()
	targets := make([]Target, maxFiles+1)
	for i := range targets {
		path := filepath.Join(dir, "pi"+string(rune('a'+i))+".jsonl")
		writeTranscriptLines(t, path, piLine("user", "turn"))
		targets[i] = Target{Tool: ToolPi, Path: path}
		if _, err := reader.Read(targets[i], ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(reader.files) != maxFiles {
		t.Fatalf("held %d files, want %d", len(reader.files), maxFiles)
	}
	if _, held := reader.files[targets[0].Path]; held {
		t.Fatal("the least recently read file was not evicted")
	}
	if _, held := reader.files[targets[maxFiles].Path]; !held {
		t.Fatal("the newest file was evicted")
	}
}

// The timestamps a caller can match a delivery against are the two tools
// that record one the board compares with; the rest keep the zero time.
func TestTranscriptReaderStampsOnlyTheToolsThatHaveAClockedTurn(t *testing.T) {
	dir := t.TempDir()
	at := "2026-01-06T12:00:00Z"
	claude := filepath.Join(dir, "claude.jsonl")
	writeTranscriptLines(t, claude, claudeRecord("user", "hello", at))
	pi := filepath.Join(dir, "pi.jsonl")
	writeTranscriptLines(t, pi, piLine("user", "hello"))

	reader := NewTranscriptReader()
	got, err := reader.Read(Target{Tool: ToolClaude, Path: claude}, "")
	if err != nil || len(got.Times) != 1 || got.Times[0].IsZero() {
		t.Fatalf("claude times = %+v, %v", got.Times, err)
	}
	got, err = reader.Read(Target{Tool: ToolPi, Path: pi}, "")
	if err != nil || len(got.Times) != 1 || !got.Times[0].IsZero() {
		t.Fatalf("pi times = %+v, %v", got.Times, err)
	}
}

// lineWanted must never reject a line the parser turns into a message, or a
// conversation would lose turns to a prefilter. The direction it is allowed
// to be wrong in is the other one: admitting a line that is then dropped.
func TestLineWantedAdmitsEveryLineTheParserKeeps(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		lines []string
	}{
		{ToolPi, []string{
			piLine("user", "hello"), piLine("assistant", "hi"), piToolResult("noise"),
			`{"type":"session","id":"s"}`, `{"type":"session_info","name":"row"}`,
			`{"type":"message","message":{"role":"system","content":"prompt and loadout"}}`,
			`{"type": "message", "message": {"role": "user", "content": "spaced out"}}`,
		}},
		{ToolClaude, []string{
			claudeRecord("user", "hello", ""), claudeRecord("assistant", "hi", ""),
			`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta"}}`,
			`{"type":"system","message":{"role":"system","content":"noise"}}`,
		}},
		{ToolCodex, []string{
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
			`{"type":"event_msg","payload":{"type":"task_complete","error":{"message":"boom"}}}`,
			`{"type":"session_meta","payload":{"id":"x"}}`,
		}},
	} {
		for _, line := range tc.lines {
			if _, _, ok := parseRecordedMessage([]byte(line), tc.tool); ok && !lineWanted(tc.tool, []byte(line)) {
				t.Errorf("%s: lineWanted rejected a line the parser keeps: %s", tc.tool, line)
			}
		}
	}
	if lineWanted(ToolPi, []byte(piToolResult("noise"))) {
		t.Error("lineWanted admitted a pi tool result, which the parser drops")
	}
	if lineWanted(ToolPi, []byte(`{"type":"session","id":"s"}`)) {
		t.Error("lineWanted admitted a pi session header")
	}
}
