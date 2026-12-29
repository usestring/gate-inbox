package ui

import (
	"strings"

	"github.com/junegunn/fzf/src/algo"
	"github.com/junegunn/fzf/src/util"

	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

func init() {
	algo.Init("default")
}

// fuzzyMetadataScore is fzf's score for a query whose every term fuzzily
// matches the row's name, tool, group or status, and false when one does not.
func fuzzyMetadataScore(sess store.Session, query string) (int, bool) {
	q := search.ParseQuery(query)
	if q.Empty() {
		return 0, false
	}
	mask, score := fuzzyMetadataTerms(sess, q)
	return score, mask == q.Full()
}

// fuzzyMetadataTerms is which of q's terms fuzzily match one of the row's
// name, tool, group or status, and the sum of each matched term's best fzf
// score. A quoted phrase or a term with a wildcard asks for exact text and is
// never matched fuzzily.
func fuzzyMetadataTerms(sess store.Session, q search.Query) (search.Mask, int) {
	fields := []util.Chars{
		util.ToChars([]byte(sess.Name)),
		util.ToChars([]byte(sess.Tool)),
		util.ToChars([]byte(sess.Group)),
		util.ToChars([]byte(sess.Status)),
	}
	if sess.Muted {
		fields = append(fields, util.ToChars([]byte(mutedStatusLabel)))
	}
	var mask search.Mask
	score := 0
	for i, term := range q.Terms {
		if term.Phrase || strings.Contains(term.Text, search.Wildcard) {
			continue
		}
		best := -1
		pattern := []rune(term.Text)
		for f := range fields {
			match, _ := algo.FuzzyMatchV2(false, false, true, &fields[f], pattern, false, nil)
			if match.Start >= 0 {
				best = max(best, match.Score)
			}
		}
		if best >= 0 {
			mask |= 1 << i
			score += best
		}
	}
	return mask, score
}
