package search

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"
)

// Follows a conversation forward instead of re-reading it.
//
// The board draws the selected row's conversation on every cursor move and on
// a tick while the file is live, and a transcript is append-only, so nearly
// all of that work is avoidable: TranscriptReader remembers where it stopped
// in each file and folds only what was written since. An unchanged file costs
// one stat. A file it has not seen is opened from a window measured back from
// the end, so the first look at a month-old session is not a read of its
// whole history.
//
// Safe to call from any goroutine: the reads run in Bubble Tea commands, off
// the event loop, and the held transcripts are behind a mutex.

const (
	// firstWindow is how much of an unseen transcript is read before the
	// reader decides it holds enough of the conversation to draw. Most
	// sessions end with prose in their last few kilobytes.
	firstWindow = int64(256 << 10)
	// maxWindow bounds the widening search for a conversation whose prose is
	// sparse: a Pi turn of tool calls can run meters between two messages, so
	// a window that caught no prose is widened rather than reported empty.
	maxWindow = int64(8 << 20)
	// windowMessages is the count a first read widens to reach.
	windowMessages = 200
	// maxMessages and maxText bound what one held transcript keeps as a long
	// session grows, so a board left open overnight does not keep every word
	// it has ever drawn. The newest turn is always kept, however tall.
	maxMessages = 2000
	maxText     = 8 << 20
	// maxFiles bounds how many transcripts are held. The board shows one at a
	// time; the rest are the rows the cursor just left and the ones it is
	// walking through.
	maxFiles = 6
)

// Transcript is a conversation as far as a reader has followed it.
type Transcript struct {
	// Messages are the visible turns, oldest first. The slice belongs to the
	// reader and is shared with every call that has not seen the file change:
	// read it, never append to or sort it.
	Messages []Message
	// Times is each message's timestamp, parallel to Messages, and the zero
	// time wherever the tool keeps no clock a caller compares against: only
	// Claude Code and Codex timestamp a turn in a way the board's delivery
	// matching can read.
	Times []time.Time
	// Truncated reports that the conversation began before what is held --
	// the first window left its opening out, or a cap dropped it later.
	Truncated bool
}

// heldTranscript is one file as far as the reader has read it.
type heldTranscript struct {
	tool    string
	offset  int64 // bytes folded, always just past a newline
	size    int64
	modTime time.Time
	// text is the retained prose, kept as a running total so the caps cost
	// one subtraction per dropped turn rather than a pass over the file.
	text int
	conv Transcript
}

// TranscriptReader follows conversations forward, holding a few of them.
type TranscriptReader struct {
	mu    sync.Mutex
	files map[string]*heldTranscript
	// order is the held files by last use, least recent first.
	order []string

	// The window knobs are NewTranscriptReader's, and a test's way to make a
	// bounded read cheap to observe. A zero one is filled with the default.
	first, largest int64
	enough         int
}

// NewTranscriptReader returns a reader holding nothing.
func NewTranscriptReader() *TranscriptReader {
	return &TranscriptReader{
		files:   map[string]*heldTranscript{},
		first:   firstWindow,
		largest: maxWindow,
		enough:  windowMessages,
	}
}

// defaults fills whatever a hand-built reader left unset.
func (r *TranscriptReader) defaults() {
	if r.files == nil {
		r.files = map[string]*heldTranscript{}
	}
	if r.first <= 0 {
		r.first = firstWindow
	}
	if r.largest < r.first {
		r.largest = maxWindow
	}
	if r.enough <= 0 {
		r.enough = windowMessages
	}
}

// Read returns the conversation in target, folding only what has changed
// since the last call for that file.
func (r *TranscriptReader) Read(target Target, database string) (Transcript, error) {
	if target.Tool == ToolOpenCode {
		// opencode keeps its history in a database, where there is no
		// append to follow; the query is the read.
		messages, err := readOpenCodeMessages(database, target.AgentID)
		return Transcript{Messages: messages}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaults()
	info, err := os.Stat(target.Path)
	if err != nil {
		delete(r.files, target.Path)
		return Transcript{}, err
	}
	held, err := r.fold(target, info.Size())
	if err != nil {
		return Transcript{}, err
	}
	held.size, held.modTime = info.Size(), info.ModTime()
	r.hold(target.Path, held)
	return held.conv, nil
}

// fold returns the held transcript for target, advanced to size. The caller
// holds the mutex.
func (r *TranscriptReader) fold(target Target, size int64) (*heldTranscript, error) {
	held := r.files[target.Path]
	switch {
	case held != nil && held.tool == target.Tool && held.size == size:
		return held, nil
	case held != nil && held.tool == target.Tool && size > held.offset:
		if err := held.appendFrom(target, size); err != nil {
			delete(r.files, target.Path)
			return nil, err
		}
		return held, nil
	}
	// New, another tool's, or shorter than the offset already folded: not the
	// file it was, so start again from its end.
	fresh, err := readTranscriptWindow(target, size, r.first, r.largest, r.enough)
	if err != nil {
		return nil, err
	}
	return fresh, nil
}

// appendFrom folds the bytes written since offset. A line still being
// written is left for the next call: the offset only advances past a
// newline, so a half-written turn is never half-parsed.
func (h *heldTranscript) appendFrom(target Target, size int64) error {
	data, err := readFileRange(target.Path, h.offset, size)
	if err != nil {
		return err
	}
	whole := bytes.LastIndexByte(data, '\n') + 1
	if whole == 0 {
		return nil
	}
	h.appendRecords(target.Tool, data[:whole])
	h.offset += int64(whole)
	h.cap()
	return nil
}

// readTranscriptWindow opens an unseen file from its end, reading the rest of
// the window once more when the first look caught no conversation worth
// drawing. One second read rather than a ladder of them: each rung would
// re-read and re-parse the region the rung below it already paid for, and a
// file whose prose is sparse -- a Pi session of tool calls -- pays that price
// on every rung.
func readTranscriptWindow(target Target, size, first, largest int64, enough int) (*heldTranscript, error) {
	start := max(int64(0), size-first)
	conv, offset, err := readTranscriptFrom(target, start, size)
	if err != nil {
		return nil, err
	}
	if start > 0 && len(conv.Messages) < enough {
		start = max(int64(0), size-largest)
		if conv, offset, err = readTranscriptFrom(target, start, size); err != nil {
			return nil, err
		}
	}
	conv.Truncated = start > 0
	held := &heldTranscript{tool: target.Tool, offset: offset, conv: conv}
	for _, message := range conv.Messages {
		held.text += len(message.Text)
	}
	held.cap()
	return held, nil
}

// readTranscriptFrom reads [start, size) and returns the conversation in it
// with the offset just past its last whole line. A window that does not begin
// at byte zero starts in the middle of a record, so its first, partial line is
// skipped; the offset handed back is therefore a line boundary the next read
// can append to, not the start it was asked for.
func readTranscriptFrom(target Target, start, size int64) (Transcript, int64, error) {
	data, err := readFileRange(target.Path, start, size)
	if err != nil {
		return Transcript{}, 0, err
	}
	base := start
	if start > 0 {
		cut := bytes.IndexByte(data, '\n') + 1
		if cut == 0 {
			return Transcript{}, start, nil
		}
		base += int64(cut)
		data = data[cut:]
	}
	whole := bytes.LastIndexByte(data, '\n') + 1
	var conv Transcript
	if whole > 0 {
		held := &heldTranscript{tool: target.Tool}
		held.appendRecords(target.Tool, data[:whole])
		conv = held.conv
	}
	return conv, base + int64(whole), nil
}

// appendRecords parses the whole lines in data and appends the visible
// messages among them, skipping the lines that cannot be one before the JSON
// decode.
func (h *heldTranscript) appendRecords(tool string, data []byte) {
	stamped := tool == ToolClaude || tool == ToolCodex
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if !lineWanted(tool, line) {
			continue
		}
		message, at, ok := parseRecordedMessage(line, tool)
		if !ok {
			continue
		}
		var stamp time.Time
		if stamped && message.Role == "user" {
			_ = json.Unmarshal(at, &stamp)
		}
		h.conv.Messages = append(h.conv.Messages, message)
		h.conv.Times = append(h.conv.Times, stamp)
		h.text += len(message.Text)
	}
}

// cap drops the oldest turns once a session has grown past what the board
// keeps, and records that the conversation now begins later than the file
// does.
func (h *heldTranscript) cap() {
	drop := 0
	for len(h.conv.Messages)-drop > maxMessages || (h.text > maxText && len(h.conv.Messages)-drop > 1) {
		h.text -= len(h.conv.Messages[drop].Text)
		drop++
	}
	if drop == 0 {
		return
	}
	h.conv.Messages = append(h.conv.Messages[:0:0], h.conv.Messages[drop:]...)
	h.conv.Times = append(h.conv.Times[:0:0], h.conv.Times[drop:]...)
	h.conv.Truncated = true
}

// hold files a transcript and evicts the least recently read one past the
// cap.
func (r *TranscriptReader) hold(path string, held *heldTranscript) {
	if _, known := r.files[path]; !known {
		r.order = append(r.order, path)
	}
	r.files[path] = held
	r.touch(path)
	for len(r.order) > maxFiles {
		oldest := r.order[0]
		r.order = r.order[1:]
		delete(r.files, oldest)
	}
}

// touch moves path to the most recently read end of the order.
func (r *TranscriptReader) touch(path string) {
	for i, seen := range r.order {
		if seen != path {
			continue
		}
		copy(r.order[i:], r.order[i+1:])
		r.order[len(r.order)-1] = path
		return
	}
}

// readFileRange reads [start, end) of path.
func readFileRange(path string, start, end int64) ([]byte, error) {
	if end <= start {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if start > 0 {
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(file, end-start))
}
