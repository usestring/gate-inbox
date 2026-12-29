package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// A query is a set of terms, every one of which must be found for a session
// to match, in any order and in any of the places the board looks: one word
// in the title and another in the transcript still match. Whitespace
// separates terms; double quotes keep a phrase, spaces included, as one
// term; Wildcard stands for any run of characters inside either. A term that
// is nothing but wildcards asks nothing and is dropped.
//
// A quote still open at the end of the query is a phrase running to the end,
// so typing `"collector ro` narrows toward the phrase being typed instead of
// emptying the list while the closing quote is missing.

// MaxTerms bounds a query; terms past it are dropped. A Mask is one bit per
// term.
const MaxTerms = 64

// Term is one thing a query asks for: a literal run of text, with Wildcard
// standing for any run of characters, already case-folded.
type Term struct {
	Text string
	// Phrase is a term the operator quoted. It matches the same way a word
	// does; the flag is for callers that treat words more loosely, such as
	// fuzzy name matching, which a phrase opts out of.
	Phrase bool
}

// Literal is the term's text without its wildcards.
func (t Term) Literal() string { return strings.ReplaceAll(t.Text, Wildcard, "") }

// Short is a term with fewer than MinQueryRunes literal runes.
func (t Term) Short() bool { return utf8.RuneCountInString(t.Literal()) < MinQueryRunes }

// Mask is a set of a query's terms, bit i standing for Terms[i].
type Mask uint64

// Query is a parsed query.
type Query struct {
	Terms []Term
}

// ParseQuery folds case and splits a query into its terms. Repeated terms
// are kept once.
func ParseQuery(query string) Query {
	query = strings.ToLower(query)
	var q Query
	seen := map[Term]bool{}
	add := func(text string, phrase bool) {
		if phrase {
			text = strings.TrimSpace(text)
		}
		if strings.Trim(text, Wildcard) == "" || len(q.Terms) == MaxTerms {
			return
		}
		t := Term{Text: text, Phrase: phrase}
		if !seen[t] {
			seen[t] = true
			q.Terms = append(q.Terms, t)
		}
	}
	var cur strings.Builder
	quoted := false
	flush := func() {
		add(cur.String(), quoted)
		cur.Reset()
	}
	for _, r := range query {
		switch {
		case r == '"':
			flush()
			quoted = !quoted
		case !quoted && unicode.IsSpace(r):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return q
}

// Full is the mask of every term: what a session must hold, across its
// sources, to match.
func (q Query) Full() Mask {
	if len(q.Terms) == MaxTerms {
		return ^Mask(0)
	}
	return Mask(1)<<len(q.Terms) - 1
}

// Empty is a query that asks for nothing, which matches everything.
func (q Query) Empty() bool { return len(q.Terms) == 0 }

// Indexable is a query the history index answers: at least one term long
// enough to be worth a scan. A query of short terms alone matches nearly
// every transcript and is left to the metadata filter, as a short query
// always was; a short term beside a long one is searched with it.
func (q Query) Indexable() bool {
	for _, t := range q.Terms {
		if !t.Short() {
			return true
		}
	}
	return false
}

// Mask is the terms text holds. text is matched as given; ParseQuery has
// folded the terms, and the caller folds the text.
func (q Query) Mask(text string) Mask {
	var m Mask
	if text == "" {
		return 0
	}
	for i, t := range q.Terms {
		if Match(text, t.Text) {
			m |= 1 << i
		}
	}
	return m
}

// Matches is whether text alone holds every term.
func (q Query) Matches(text string) bool { return q.Mask(text) == q.Full() }

// MatchQuery reports whether text holds every term of query, in any order.
// Both are folded by the caller as Match expects; the query is parsed here.
func MatchQuery(text, query string) bool { return ParseQuery(query).Matches(text) }

// implies is whether every text holding t also holds old: they are the same
// term, or old is a literal that sits inside one of t's wildcard-free
// segments.
func (t Term) implies(old Term) bool {
	if t.Text == old.Text {
		return true
	}
	if strings.Contains(old.Text, Wildcard) {
		return false
	}
	for _, seg := range strings.Split(t.Text, Wildcard) {
		if strings.Contains(seg, old.Text) {
			return true
		}
	}
	return false
}
