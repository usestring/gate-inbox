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

// The infixes of the tag pair around a board notice's body
// (<gi-notice-NONCE>) and an extension message's (<gi-ext-NONCE>). Another
// agent's message has none: <gi-NONCE>.
const (
	NoticeInfix    = "notice-"
	ExtensionInfix = "ext-"
)

// Wrapped reports whether text carries a body the manager wrapped on its own
// account: another agent's message, a board notice or an extension message,
// in today's tag pair or in the fences each replaced, which transcripts from
// before the switch still hold.
func Wrapped(text string) bool {
	if anyTag.MatchString(text) {
		return true
	}
	for _, fence := range legacyFences {
		if strings.Contains(text, fence) {
			return true
		}
	}
	return false
}

var (
	anyTag       = regexp.MustCompile(`<gi-(?:` + NoticeInfix + `|` + ExtensionInfix + `)?[A-Z2-7]{8}>`)
	legacyFences = []string{"----CROSS-SESSION-MESSAGE-", "----GATE-INBOX-NOTICE-", "----EXTENSION-MESSAGE-"}
)
