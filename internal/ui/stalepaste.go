package ui

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"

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

// staleComposerCopy reports whether a session's draft is a copy of prompts
// its conversation already took: every collapsed paste in it opens a prompt
// the transcript records as the user's. Claude Code numbers pastes once per
// conversation, so a label already in the transcript is that same paste
// back in the composer, not a new one. Those copies were what stuck: one
// session's composer showed two such labels for hours, and each Enter that
// reached it submitted the same two pastes again, six times in all. A label
// the transcript does not hold proves nothing and leaves the draft
// someone's.
func (p *poller) staleComposerCopy(sess store.Session, draft string) bool {
	labels, ok := pasteLabelsOnly(draft)
	if !ok || sess.AgentSessionID == "" {
		return false
	}
	path := convo.TranscriptFor(convo.ClaudeHome(), sess.AgentSessionID, sess.Cwd)
	if path == "" {
		return false
	}
	accepted := p.acceptedPasteLabels(path)
	for _, label := range labels {
		if !accepted[label] {
			return false
		}
	}
	return true
}

// acceptedLabels is what one transcript's prompts opened with, read up to
// offset. Transcripts only grow, so a later read starts where this one ended.
type acceptedLabels struct {
	offset int64
	labels map[string]bool
}

// acceptedPasteLabels is every paste label a transcript's user prompts open
// with. Only the prompt's own text counts, the part before Claude Code
// appends the pasted contents, so a label quoted inside pasted text is not
// taken for one the composer submitted.
func (p *poller) acceptedPasteLabels(path string) map[string]bool {
	p.mu.Lock()
	cached := p.pasteLabels[path]
	p.mu.Unlock()
	if cached.labels == nil {
		cached.labels = map[string]bool{}
	}
	f, err := os.Open(path)
	if err != nil {
		return cached.labels
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() < cached.offset {
		// Rewritten rather than appended to: read it again from the start.
		cached = acceptedLabels{labels: map[string]bool{}}
	}
	if _, err := f.Seek(cached.offset, io.SeekStart); err != nil {
		return cached.labels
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
		for _, label := range promptPasteLabels(line) {
			cached.labels[label] = true
		}
	}
	p.mu.Lock()
	if p.pasteLabels == nil {
		p.pasteLabels = map[string]acceptedLabels{}
	}
	p.pasteLabels[path] = cached
	p.mu.Unlock()
	return cached.labels
}

// promptPasteLabels reads the paste labels a transcript record's prompt
// opens with, for a record that is a user's prompt.
func promptPasteLabels(line []byte) []string {
	var record struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &record) != nil || record.Type != "user" || record.IsMeta {
		return nil
	}
	var text string
	if json.Unmarshal(record.Message.Content, &text) != nil {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(record.Message.Content, &parts) != nil || len(parts) == 0 || parts[0].Type != "text" {
			return nil
		}
		text = parts[0].Text
	}
	prompt, _, _ := strings.Cut(text, "<pasted_content")
	return pasteLabel.FindAllString(prompt, -1)
}
