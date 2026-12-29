package ui

import (
	"strings"

	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/store"
)

// Title search narrows the filter to what names a session: the name the
// operator or the namer gave it and the title generated for it. It leaves
// out the opening prompt a row falls back to, the pane, and the transcript,
// which together match almost any word a busy fleet has typed. Tab toggles
// it while the search field is open.

// matchesTitle is whether the session's name and generated title hold every
// term of query between them. query is already lowercased and trimmed.
func (m *Model) matchesTitle(sess store.Session, query string) bool {
	q := m.parseQuery(query)
	return m.titleTerms(sess, q) == q.Full()
}

// titleTerms is which of q's terms the session's name or generated title
// holds.
func (m *Model) titleTerms(sess store.Session, q search.Query) search.Mask {
	mask := q.Mask(strings.ToLower(sess.Name))
	if m.awaitingRename(sess) {
		return mask
	}
	if title := strings.TrimSpace(m.titles[sess.ID]); title != "" {
		mask |= q.Mask(strings.ToLower(title))
	}
	return mask
}

// searchMatches is whether the filter keeps a row for query, in whichever
// scope the search field is set to: every term must be found, each in any
// of the places that scope reads.
func (m *Model) searchMatches(sess store.Session, query string) bool {
	return m.termsFound(sess, query).matched()
}

// termSources is where a row holds a query's terms: each mask is the terms
// one place holds. A row matches when the places together hold every term,
// so one word may be in the title, another on the pane and a third in the
// transcript. A place after the one that completed the query is left
// unread, at zero.
type termSources struct {
	full search.Mask
	// title is the name and generated title; metadata adds what else the
	// row prints, literally or (fuzzy) fuzzily; pane is the screen; history
	// is the transcript, from the index's answer for the query on screen.
	title, metadata, fuzzy, pane, history search.Mask
	fuzzyScore                            int
	hit                                   search.Hit
	titleOnly                             bool
}

// parseQuery is search.ParseQuery, kept for the next row asking the same.
func (m *Model) parseQuery(query string) search.Query {
	if m.parsedQuery.raw != query {
		m.parsedQuery.raw, m.parsedQuery.terms = query, search.ParseQuery(query)
	}
	return m.parsedQuery.terms
}

// termsFound reads the row's places in tier order and stops at the first
// that completes the query, which every termSources question allows: each
// asks of the places in that order. The filter, the ranking and each badge
// ask per row per frame, and the fuzzy pass is the costly one.
func (m *Model) termsFound(sess store.Session, query string) termSources {
	q := m.parseQuery(query)
	src := termSources{full: q.Full(), title: m.titleTerms(sess, q), titleOnly: m.searchTitleOnly}
	if m.searchTitleOnly || src.title == src.full {
		return src
	}
	if src.metadata = literalMetadataTerms(sess, m.sessionSummary(sess), q); src.title|src.metadata == src.full {
		return src
	}
	if src.fuzzy, src.fuzzyScore = fuzzyMetadataTerms(sess, q); src.onRow() == src.full {
		return src
	}
	if src.pane = q.Mask(m.searchText[sess.ID]); src.onRow()|src.pane == src.full {
		return src
	}
	if hit, ok := m.historyHit(sess); ok {
		src.hit, src.history = hit, hit.Terms
	}
	return src
}

// onRow is the terms found on what the row prints.
func (s termSources) onRow() search.Mask { return s.title | s.metadata | s.fuzzy }

func (s termSources) matched() bool {
	if s.titleOnly {
		return s.title == s.full
	}
	return s.onRow()|s.pane|s.history == s.full
}

// needsPane is a row the query matches only because of its pane.
func (s termSources) needsPane() bool {
	return !s.titleOnly && s.onRow() != s.full && s.onRow()|s.pane == s.full
}

// needsHistory is a row the query matches only because of its transcript.
func (s termSources) needsHistory() bool {
	return !s.titleOnly && s.onRow()|s.pane != s.full && s.matched()
}
