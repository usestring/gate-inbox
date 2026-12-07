package convo

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/usestring/gate-inbox/internal/band"
)

// renameCommand is how Claude Code records a /rename the user typed: the
// command's own name, ahead of an isMeta record carrying its body.
const renameCommand = "<command-name>/rename</command-name>"

// renameWord catches a rename asked for in plain words ("rename this to
// payments-retry"), which is as much the user's request as the command.
var renameWord = regexp.MustCompile(`(?i)\brenam(?:e|ed|es|ing)\b`)

// ClaudeRenameAsked reports whether the latest message the user typed into the
// Claude Code conversation at path asks to rename the session.
//
// A board that names sessions from conversation titles still takes a name
// the user asks for, and this is how it tells that request from an agent
// renaming itself. The transcript is the proof because the user's typing is
// the one thing in it no agent writes: a request the board typed (a naming
// prompt left in a pane from before naming moved onto the board) carries the
// board's tag, and another agent's message carries its wrapper, so neither
// counts as the user's latest message. A file that cannot be read proves
// nothing and reports false.
func ClaudeRenameAsked(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	// A skill's body and the request bodies Claude Code logs can outgrow the
	// tail window on their own, so widen it until it reaches a typed message
	// or has read the whole file.
	for window := int64(tailBytes); ; window *= 2 {
		raw, err := readTail(path, info.Size(), window)
		if err != nil {
			return false
		}
		partial := info.Size() > int64(len(raw))
		if asked, decided := renameAskedIn(raw, partial); decided || !partial {
			return asked
		}
	}
}

// promptRecord is a transcript record with the one flag only this reader
// needs: a compaction summary is written as a user message nobody typed.
type promptRecord struct {
	record
	IsCompactSummary bool `json:"isCompactSummary"`
}

// renameAskedIn reads raw back to the user's latest typed message and reports
// whether it asks for a rename, with decided false when raw holds none.
// partial drops the first line, which a window into a file cuts in half.
func renameAskedIn(raw []byte, partial bool) (asked, decided bool) {
	lines := bytes.Split(raw, []byte{'\n'})
	if partial && len(lines) > 0 {
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var rec promptRecord
		if json.Unmarshal(line, &rec) != nil || rec.Type != "user" || rec.IsSidechain || rec.IsMeta || rec.IsCompactSummary {
			continue
		}
		text, ok := leadingText(rec.Message.Content)
		if !ok {
			// A tool result: the turn the request started is still running.
			continue
		}
		text = strings.TrimSpace(text)
		if text == "" || strings.HasPrefix(text, interruptedPrefix) || band.Has(text) || band.Wrapped(text) {
			continue
		}
		if strings.HasPrefix(text, "<local-command-") {
			// The output a local command printed; its <command-name>
			// record, the user's typing, is earlier.
			continue
		}
		if strings.HasPrefix(text, "<command-name>") || strings.HasPrefix(text, "<command-message>") {
			return strings.Contains(text, renameCommand), true
		}
		return renameWord.MatchString(text), true
	}
	return false, false
}
