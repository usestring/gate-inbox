package ui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
)

// promptWrap is the opening block's prompts as last wrapped to the rail. An
// agent launched by another agent opens with a brief of a few kilobytes, and
// every frame flattened and wrapped all of it to keep four rows, though the
// prompt seldom changes after the session starts. The wrap reads nothing but
// the prompts and the room, so both are the key; the styles are applied per
// frame, after it, so a theme switch needs no key of its own.
type promptWrap struct {
	// opening is a copy, so a prompt written into the slice the caller passed
	// cannot change the key under the memo.
	opening []string
	room    int
	wrapped [][]string
}

// rows is each opening prompt the block has rows for, wrapped to room
// columns. The first prompt takes whatever rows there are and says it was
// cut, since it is the one the block exists for; a later one that does not
// fit is left for the transcript.
func (w *promptWrap) rows(opening []string, room int) [][]string {
	if w.room == room && slices.Equal(w.opening, opening) {
		return w.wrapped
	}
	var out [][]string
	budget := promptBlockRows
	for i, prompt := range opening {
		if i >= firstPromptRows || budget <= 0 {
			break
		}
		wrapped := strings.Split(ansi.Wordwrap(promptPlain(prompt), room, ""), "\n")
		if len(wrapped) > budget {
			if i > 0 {
				break
			}
			wrapped = wrapped[:budget]
			last := wrapped[len(wrapped)-1]
			wrapped[len(wrapped)-1] = textfmt.TruncateWidth(last, max(textfmt.Width(last)-1, 1), "…")
		}
		out = append(out, wrapped)
		budget -= len(wrapped)
	}
	*w = promptWrap{opening: slices.Clone(opening), room: room, wrapped: out}
	return out
}
