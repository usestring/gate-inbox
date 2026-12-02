// Package band owns the tag that opens every message the manager types into
// a pane on its own account, so the agent reading it, and the transcript
// parser reading it back, can tell it from the user's own typing.
package band

import (
	"fmt"
	"regexp"
	"strings"
)

// Tag opens every message the manager sends on its own account.
const Tag = "[gate-inbox]"

// Has reports whether text opens with the tag, or with the numbered tag a
// coalesced turn gives each of its parts (see Numbered).
func Has(text string) bool {
	return strings.HasPrefix(text, Tag) || numbered.MatchString(text)
}

var numbered = regexp.MustCompile(`^\[gate-inbox \d+/\d+\]`)

// Numbered is the tag for part i of n in a coalesced turn: "[gate-inbox 1/2]".
// It takes the place of Tag on that part's header, so the count costs a few
// characters rather than a line of its own.
func Numbered(i, n int) string { return fmt.Sprintf("[gate-inbox %d/%d]", i, n) }
