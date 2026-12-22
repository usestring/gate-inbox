package dialog

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// dialogSpan is how far above its end a dialog's top edge is looked for.
// ReadScreen bounds a dialog it cannot place at the same reach, so a dialog
// taller than this is read from a row inside it either way.
const dialogSpan = 40

// TopRow is the pane row the dialog the tool is holding starts on, so a
// caller drawing the pane can keep the rows above it for something else --
// the board keeps the conversation above a waiting session's dialog rather
// than replacing it with the terminal. ok is false for a pane holding no
// dialog, or one whose top cannot be found, and callers then show the pane
// whole.
//
// Two edges are looked for, in the order the harnesses draw them. Claude
// Code, pi and antigravity rule off the call or the question the dialog asks
// about: the highest solid rule within dialogSpan rows of the end is the
// edge, since a rule drawn inside the dialog is below it. A transcript rule
// caught above it costs the caller a few rows of the conversation drawn
// twice, which is why the search stops at dialogSpan rather than running up
// the pane. Codex and opencode rule nothing: their dialog opens on a blank
// line under the transcript, so the screen's own first line, found from the
// bottom up, is the edge.
func TopRow(tool, pane string) (int, bool) {
	screen, ok := ReadScreenFor(tool, pane)
	if !ok || len(screen.Lines) == 0 {
		return 0, false
	}
	rows := strings.Split(strings.ReplaceAll(ansi.Strip(pane), "\r", ""), "\n")
	end := len(rows) - 1
	for end >= 0 && strings.TrimSpace(rows[end]) == "" {
		end--
	}
	top := -1
	for i := end; i >= 0 && end-i <= dialogSpan; i-- {
		if isRule(rows[i]) {
			top = i + 1
		}
	}
	if top >= 0 && top <= end {
		return top, true
	}
	first := strings.TrimSpace(screen.Lines[0])
	if first == "" {
		return 0, false
	}
	for i := end; i > 0; i-- {
		if strings.TrimSpace(rows[i]) == first && strings.TrimSpace(rows[i-1]) == "" {
			return i, true
		}
	}
	return 0, false
}
