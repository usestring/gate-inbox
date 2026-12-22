package convo

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Reading the questions a pending AskUserQuestion call is asking.
//
// The dialog Claude Code draws for a call asking several questions shows one
// at a time, under a row of tabs whose labels it cuts to fit the pane: on a
// 50-column pane "Compliance" is drawn "Com…" and the question under it is not
// on the screen at all until the tab is visited. The transcript has no such
// limit. The assistant record carrying the tool call is written before the
// dialog is drawn, with every header, question and option spelled out, and
// the tool_result answering it lands only once the dialog is submitted. So a
// call with no result after it is the dialog standing on the screen, read
// whole without a keystroke into the pane.

// AskOption is one choice an AskUserQuestion question offers.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// Preview is the markdown a dialog draws beside the option when it is
	// focused, clipped there to the pane; the call carries it whole.
	Preview string `json:"preview,omitempty"`
}

// AskQuestion is one question of an AskUserQuestion call, as the model wrote
// it.
//
// Kind and the fields after it are Claude Code 2.1.339's extended questions,
// which a host draws only when it serves the extended schema: "text" is a
// free-text box with no options, "number" a stepper between Min and Max. A
// host on the older schema strips them from the call, so a question with no
// Kind is a choice question as it always was. Every one is omitempty, so a
// question without them marshals as it did before they existed (gate channel
// revisions hash that form).
type AskQuestion struct {
	ID          string      `json:"id,omitempty"`
	Header      string      `json:"header"`
	Question    string      `json:"question"`
	MultiSelect bool        `json:"multiSelect"`
	Options     []AskOption `json:"options"`
	Kind        string      `json:"kind,omitempty"`
	// Description is the question's helper line, drawn under it.
	Description  string   `json:"description,omitempty"`
	Min          *float64 `json:"min,omitempty"`
	Max          *float64 `json:"max,omitempty"`
	Step         *float64 `json:"step,omitempty"`
	DefaultValue *float64 `json:"defaultValue,omitempty"`
	Unit         string   `json:"unit,omitempty"`
}

// askWindow bounds how much of a transcript's end is read for a pending call.
// The call is the last thing the model wrote before the dialog went up, so it
// is near the end; the window only has to be wider than one assistant record.
const askWindow = 512 << 10

// PendingAsk is the questions of the AskUserQuestion call path's conversation
// is waiting on, or ok false when the last such call has been answered or the
// window holds none.
func PendingAsk(path string) (questions []AskQuestion, ok bool) {
	call, ok := PendingAskCall(path)
	return call.Questions, ok
}

// AskCall is a pending AskUserQuestion call: its tool_use id, its questions
// and when the model wrote it.
type AskCall struct {
	ToolUseID string
	Questions []AskQuestion
	AskedAt   time.Time
}

// PendingAskCall is the AskUserQuestion call path's conversation is waiting
// on, with the id and time PendingAsk leaves out.
func PendingAskCall(path string) (AskCall, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return AskCall{}, false
	}
	if hit, ok := pendingAsks.get(path, info); ok {
		return hit.call.clone(), hit.ok
	}
	call, ok := pendingAskCall(path, info)
	pendingAsks.put(path, info, pendingAsk{call: call, ok: ok})
	return call.clone(), ok
}

// pendingAsks remembers PendingAskCall's answer per transcript until the
// file changes. The board asks it for every child on every poller pass, and
// each ask decoded up to askWindow of JSON lines: about 6% of a busy board's
// CPU while nearly every transcript sat unchanged between passes. A
// transcript only grows by appends, so its inode, size and mtime are enough
// to tell a changed file from an unchanged one.
var pendingAsks = statCache[pendingAsk]{max: 1024}

type pendingAsk struct {
	call AskCall
	ok   bool
}

type statCache[V any] struct {
	mu      sync.Mutex
	max     int
	entries map[string]statEntry[V]
}

type statEntry[V any] struct {
	info os.FileInfo
	val  V
}

func (c *statCache[V]) get(path string, info os.FileInfo) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[path]
	if !ok || !os.SameFile(e.info, info) || e.info.Size() != info.Size() || !e.info.ModTime().Equal(info.ModTime()) {
		var zero V
		return zero, false
	}
	return e.val, true
}

func (c *statCache[V]) put(path string, info os.FileInfo, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Archived sessions' transcripts stop being asked about, so an entry
	// set can only grow; dropping everything at the cap is the simplest
	// bound, and costs one decode per live transcript.
	if c.entries == nil || len(c.entries) >= c.max {
		c.entries = map[string]statEntry[V]{}
	}
	c.entries[path] = statEntry[V]{info: info, val: val}
}

// clone keeps callers from writing through to the cached questions.
func (a AskCall) clone() AskCall {
	if a.Questions == nil {
		return a
	}
	qs := make([]AskQuestion, len(a.Questions))
	for i, q := range a.Questions {
		q.Options = slices.Clone(q.Options)
		qs[i] = q
	}
	a.Questions = qs
	return a
}

func pendingAskCall(path string, info os.FileInfo) (AskCall, bool) {
	start := max(info.Size()-askWindow, 0)
	raw, err := readRange(path, start, info.Size())
	if err != nil {
		return AskCall{}, false
	}
	lines := bytes.Split(raw, []byte{'\n'})
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	var pending AskCall
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var rec record
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "assistant":
			if id, asked, found := askCall(rec.Message.Content); found {
				pending = AskCall{ToolUseID: id, Questions: asked, AskedAt: recordTime(rec.Timestamp)}
			}
		case "user":
			for _, result := range toolResults(rec.Message.Content) {
				if pending.ToolUseID != "" && result.ToolUseID == pending.ToolUseID {
					pending = AskCall{}
				}
			}
		}
	}
	if pending.ToolUseID == "" || len(pending.Questions) == 0 {
		return AskCall{}, false
	}
	return pending, true
}

// PendingAskFile is the pending call the ask-pending hook saved, for a
// transcript that does not hold it yet: Claude Code 2.1.286 writes an
// AskUserQuestion call to the transcript only once it is answered, so while
// its dialog stands only the PreToolUse hook has seen it. The saved call
// counts while the transcript records no result for it.
func PendingAskFile(transcript, saved string) (AskCall, bool) {
	if transcript != "" {
		if call, ok := PendingAskCall(transcript); ok {
			return call, true
		}
	}
	raw, err := os.ReadFile(saved)
	if err != nil {
		return AskCall{}, false
	}
	var call AskCall
	if json.Unmarshal(raw, &call) != nil || call.ToolUseID == "" || len(call.Questions) == 0 {
		return AskCall{}, false
	}
	if transcript != "" && answeredIn(transcript, call.ToolUseID) {
		return AskCall{}, false
	}
	return call, true
}

// answeredIn reports whether path records a tool_result for id.
func answeredIn(path, id string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	start := max(info.Size()-askWindow, 0)
	raw, err := readRange(path, start, info.Size())
	if err != nil {
		return false
	}
	return bytes.Contains(raw, []byte(`"tool_use_id":"`+id+`"`))
}

// AnswersTo is the answers path records for the AskUserQuestion call id,
// keyed by question text, and false while it records none. It is the child's
// own record of what its dialog returned, which a pane can no longer show
// once Claude Code has redrawn a record taller than the screen.
func AnswersTo(path, id string) (map[string]string, bool) {
	if path == "" || id == "" {
		return nil, false
	}
	asks, err := AnsweredAsks(path, time.Time{})
	if err != nil {
		return nil, false
	}
	for i := len(asks) - 1; i >= 0; i-- {
		if asks[i].ToolUseID == id {
			return asks[i].Answers, true
		}
	}
	return nil, false
}

// AnsweredAsk is an AskUserQuestion call and the answers its dialog returned.
type AnsweredAsk struct {
	ToolUseID  string
	Questions  []AskQuestion
	Answers    map[string]string
	AskedAt    time.Time
	AnsweredAt time.Time
	// MoreAsked is a dialog the user closed by asking the model for another
	// round of questions (toolUseResult.user_skipped_questions), instead of
	// or after answering some: Answers may be empty.
	MoreAsked bool
}

// AnsweredAsks is every AskUserQuestion call in path answered after since,
// oldest first. The questions come from the call the model wrote and the
// answers from the result Claude Code recorded (toolUseResult.answers, keyed
// by question text); a result with no call before it in the file is skipped.
func AnsweredAsks(path string, since time.Time) ([]AnsweredAsk, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<20)
	calls := map[string]AnsweredAsk{}
	var out []AnsweredAsk
	for {
		line, err := reader.ReadBytes('\n')
		if bytes.Contains(line, []byte("AskUserQuestion")) || bytes.Contains(line, []byte(`"answers"`)) {
			collectAsk(bytes.TrimSpace(line), calls, since, &out)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func collectAsk(line []byte, calls map[string]AnsweredAsk, since time.Time, out *[]AnsweredAsk) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var rec struct {
		record
		ToolUseResult json.RawMessage `json:"toolUseResult"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	at := recordTime(rec.Timestamp)
	switch rec.Type {
	case "assistant":
		if id, asked, found := askCall(rec.Message.Content); found {
			calls[id] = AnsweredAsk{ToolUseID: id, Questions: asked, AskedAt: at}
		}
	case "user":
		var result struct {
			Answers map[string]json.RawMessage `json:"answers"`
			Skipped json.RawMessage            `json:"user_skipped_questions"`
		}
		if len(rec.ToolUseResult) == 0 || rec.ToolUseResult[0] != '{' || json.Unmarshal(rec.ToolUseResult, &result) != nil {
			return
		}
		answers, moreAsked := answerTexts(result.Answers), set(result.Skipped)
		for _, tr := range toolResults(rec.Message.Content) {
			call, found := calls[tr.ToolUseID]
			if !found || len(answers) == 0 && !moreAsked {
				continue
			}
			delete(calls, tr.ToolUseID)
			if at.IsZero() || !at.After(since) {
				continue
			}
			call.Answers, call.AnsweredAt, call.MoreAsked = answers, at, moreAsked
			*out = append(*out, call)
		}
	}
}

// answerTexts is a result's answers as text. Every answer Claude Code has
// recorded is a string, but a number question's answer is a number, and one
// written as a JSON number would otherwise fail the whole result's decode and
// lose every other answer with it.
func answerTexts(raw map[string]json.RawMessage) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for question, value := range raw {
		var text string
		if json.Unmarshal(value, &text) == nil {
			out[question] = text
			continue
		}
		if trimmed := strings.TrimSpace(string(value)); trimmed != "" && trimmed != "null" {
			out[question] = trimmed
		}
	}
	return out
}

// set reports whether a result field is there with a value: true, a
// non-empty list or object, or a non-empty string. The binary describes
// user_skipped_questions only as "set when" the user asked for another round,
// so any of those shapes counts.
func set(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", "[]", "{}", `""`, "0":
		return false
	}
	return true
}

func recordTime(stamp string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}
	}
	return at
}

// askCall reads an AskUserQuestion tool call out of one assistant record's
// content.
func askCall(content json.RawMessage) (id string, questions []AskQuestion, ok bool) {
	if len(content) == 0 || content[0] != '[' {
		return "", nil, false
	}
	var blocks []struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		Name  string `json:"name"`
		Input struct {
			Questions []AskQuestion `json:"questions"`
		} `json:"input"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", nil, false
	}
	for _, block := range blocks {
		if block.Type == "tool_use" && block.Name == "AskUserQuestion" && block.ID != "" {
			id, questions, ok = block.ID, block.Input.Questions, true
		}
	}
	return id, questions, ok
}
