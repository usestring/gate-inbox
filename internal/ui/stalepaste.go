package ui

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/store"
)

// pasteLabel is the label Claude Code draws in its composer for a collapsed
// paste. The text behind it lives only in that Claude process: typed back as
// characters, the label is just those characters, and a recipient that took
// it got "[Pasted text #137 +5 lines]" as its whole prompt.
var pasteLabel = regexp.MustCompile(`\[Pasted text #\d+(?: \+\d+ lines)?\]`)

// hasPasteLabel reports whether a composer draft carries a collapsed paste.
func hasPasteLabel(draft string) bool { return pasteLabel.MatchString(draft) }

// pasteLabelsOnly returns the labels of a draft that is nothing but collapsed
// pastes, and false for a draft with anything else written in it.
func pasteLabelsOnly(draft string) ([]string, bool) {
	labels := pasteLabel.FindAllString(draft, -1)
	if len(labels) == 0 || strings.TrimSpace(pasteLabel.ReplaceAllString(draft, "")) != "" {
		return nil, false
	}
	return labels, true
}

// staleComposerCopy reports whether a session's draft is a copy of a prompt
// its conversation already took: nothing but collapsed pastes, the same
// labels in the same order as a prompt the transcript records with Claude
// Code's pasted contents attached, taken since the agent now in the pane
// was launched. Those copies were what stuck: one session's composer showed
// two such labels for hours, and each Enter that reached it submitted the
// same two pastes again, six times in all.
//
// A label alone proves nothing. Claude Code 2.1.326 numbers pastes again
// from where a resumed conversation left off, so a fresh paste after a
// restart can draw a label an earlier one had, and a label typed or quoted
// as characters is recorded as a prompt with no contents behind it. Hence
// the whole sequence, the attached contents and the launch: anything short
// of all three leaves the draft someone's.
func (p *poller) staleComposerCopy(sess store.Session, draft string) bool {
	labels, ok := pasteLabelsOnly(draft)
	if !ok || sess.AgentSessionID == "" {
		return false
	}
	path := convo.TranscriptFor(convo.ClaudeHome(), sess.AgentSessionID, sess.Cwd)
	if path == "" {
		return false
	}
	launched := sess.AgentLaunchedAt
	if launched.IsZero() {
		launched = sess.CreatedAt
	}
	if launched.IsZero() {
		return false
	}
	// A poll pass and a board command can both ask about one transcript, and
	// each read adds to the map the other is looking in.
	p.pasteMu.Lock()
	defer p.pasteMu.Unlock()
	at, found := p.acceptedPastePrompts(path)[strings.Join(labels, "")]
	return found && !at.Before(launched)
}

// acceptedPrompts is the paste-only prompts one transcript holds, each as
// its labels joined and when it was last taken, read up to offset.
// Transcripts only grow, so a later read starts where this one ended.
type acceptedPrompts struct {
	offset  int64
	prompts map[string]time.Time
}

// acceptedPastePrompts reads a transcript's paste-only prompts; see
// pastePrompt.
func (p *poller) acceptedPastePrompts(path string) map[string]time.Time {
	p.mu.Lock()
	cached := p.pastePrompts[path]
	p.mu.Unlock()
	if cached.prompts == nil {
		cached.prompts = map[string]time.Time{}
	}
	f, err := os.Open(path)
	if err != nil {
		return cached.prompts
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() < cached.offset {
		// Rewritten rather than appended to: read it again from the start.
		cached = acceptedPrompts{prompts: map[string]time.Time{}}
	}
	if _, err := f.Seek(cached.offset, io.SeekStart); err != nil {
		return cached.prompts
	}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			// A line still being written (io.EOF before its newline) is read
			// whole next time; any other error is retried the same way.
			break
		}
		cached.offset += int64(len(line))
		if !strings.Contains(string(line), "[Pasted text #") {
			continue
		}
		if key, at, ok := pastePrompt(line); ok && at.After(cached.prompts[key]) {
			cached.prompts[key] = at
		}
	}
	p.mu.Lock()
	if p.pastePrompts == nil {
		p.pastePrompts = map[string]acceptedPrompts{}
	}
	p.pastePrompts[path] = cached
	p.mu.Unlock()
	return cached.prompts
}

// pastePrompt reads a transcript record that is a user's prompt made of
// nothing but collapsed pastes, as Claude Code records one: the labels, then
// the pasted contents it attached. It returns the labels joined and when
// the prompt was taken. A prompt with anything else written in it, or a
// label with no contents after it, is not one.
func pastePrompt(line []byte) (string, time.Time, bool) {
	var record struct {
		Type      string    `json:"type"`
		IsMeta    bool      `json:"isMeta"`
		Timestamp time.Time `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &record) != nil || record.Type != "user" || record.IsMeta || record.Timestamp.IsZero() {
		return "", time.Time{}, false
	}
	var text string
	if json.Unmarshal(record.Message.Content, &text) != nil {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(record.Message.Content, &parts) != nil || len(parts) == 0 || parts[0].Type != "text" {
			return "", time.Time{}, false
		}
		text = parts[0].Text
	}
	prompt, _, attached := strings.Cut(text, "\n\n<pasted_content")
	labels, ok := pasteLabelsOnly(prompt)
	if !attached || !ok {
		return "", time.Time{}, false
	}
	return strings.Join(labels, ""), record.Timestamp, true
}
