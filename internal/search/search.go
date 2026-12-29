// Package search is the history half of the board filter: what every session
// on the board has said and done, held so a query can find the session that
// mentioned a hostname three hours ago as easily as the one showing it on
// screen now.
//
// Scope is the board, not the disk. The index holds one source per board row
// that has a conversation, and nothing else, so its size follows the number
// of sessions rather than the age of the machine. A row that leaves the board
// leaves the index on the next pass.
//
// The index is the sessions' searchable text in memory, case-folded once,
// and a query is a substring scan over it. That is the shape the numbers
// chose: on the operator's board — 55 sessions, 160MB of transcripts, 21MB
// of searchable text once tool results are capped — an FTS5 trigram index
// took 13s to build and 44MB on disk and answered in 5–17ms, while a scan of
// the same text answers in the same band and costs nothing to build beyond
// parsing the files (reallayout_bench_test.go keeps the comparison runnable).
// Real transcripts are code, paths and hashes, and their trigram cardinality
// is what the FTS index paid for; a scan pays per byte and nothing else.
//
// The transcripts are append-only files, so a refresh reads only what was
// appended since the last one, under a byte budget per pass. Steady state is
// one stat per source; a cold start over a fleet of long sessions is a run of
// budgeted passes that never blocks the UI, which searches metadata alone
// until the history catches up. Nothing persists: a restart rebuilds from the
// files in a couple of seconds.
package search

import (
	"bytes"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/tracing"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// MinQueryRunes is the shortest query the index answers, counted without the
// wildcard. Shorter queries match nearly everything and are left to the
// metadata filter, as they always were.
const MinQueryRunes = 3

// Wildcard stands for any run of characters in a query, in the index and in
// the board's own metadata and pane match alike, so "db-*-07" means one thing
// wherever it is typed.
const Wildcard = "*"

// DefaultSessionBytes bounds one session's searchable text; a session that
// grows past it keeps its newest turns. DefaultTotalBytes bounds the index,
// and past it the largest session gives up its oldest turns first. On the
// operator's board the whole searchable text of 55 sessions is 29MB and the
// largest session is under 4MB, so neither bound is reached in ordinary use;
// they exist so a runaway session or a huge board cannot grow the manager
// without limit.
const (
	DefaultSessionBytes = 64 << 20
	DefaultTotalBytes   = 512 << 20
)

// Options tunes an index. The zero value is the production shape.
type Options struct {
	// OpenCodeDB is opencode's own sqlite database, opened read-only when a
	// target names an opencode conversation. Empty disables opencode.
	OpenCodeDB string
	// Limits caps what one transcript line contributes; zero takes DefaultLimits.
	Limits Limits
	// SessionBytes caps one session's text; zero takes DefaultSessionBytes.
	SessionBytes int
	// TotalBytes caps the index; zero takes DefaultTotalBytes.
	TotalBytes int
	// PageHosts are the operator's own page hosts, whose shell publishes are
	// read as pages the session published alongside Claude artifacts.
	PageHosts []workspec.PageHost
}

// Index is the searchable text of the board's sessions. Refresh is for one
// goroutine at a time; Search may run concurrently with it from any goroutine.
type Index struct {
	limits       Limits
	sessionBytes int
	totalBytes   int

	opencodePath string
	opencode     opencodeReader

	hosts []workspec.PageHost

	// mu guards sessions: Refresh swaps and appends under the write lock,
	// briefly, after parsing outside it; Search holds the read lock for the
	// duration of one scan.
	mu       sync.RWMutex
	sessions map[string]*session
	total    int
	// hist counts every byte the index holds. A query anchors its scan on
	// the needle's rarest byte, so a word starting with a common letter is
	// not tested at every such letter in the text.
	hist [256]int64
	// scratch is the full-size filter a block is hashed into before it is
	// folded to the size it keeps. Filters are built under the write lock,
	// so one serves every session.
	scratch [bloomBits / 64]uint64

	// last is the previous query's terms and, for each, the sessions that
	// held it. A keystroke usually extends a term, and a session that lacks
	// the shorter term cannot hold the longer one, so the next scan for that
	// term covers its holders alone. Refresh drops it: new text can make a
	// fresh hit anywhere.
	lastMu sync.Mutex
	last   struct {
		terms   []Term
		holders []map[string]bool
	}
}

// session is one source: what the index remembers about the file, and the
// text it has read from it, lowercased, one line per line of each turn.
// stamp is what a refresh pass compares this session's file against.
func (s *session) stamp() stamp {
	return stamp{size: s.size, mtime: s.mtime, tail: s.tail, tailRead: s.tailRead}
}

type session struct {
	tool     string
	path     string
	size     int64
	mtime    int64
	tail     uint64
	tailRead bool
	indexed  int64
	cursor   opencodeCursor
	text     []byte
	turns    int
	// created is one line per pull request URL the session watched itself
	// open: a tool call that ran the PR-creating command, paired by id with
	// the result that printed the URL. Kept for the life of the entry rather
	// than trimmed with the text: a pull request opened three hours ago is
	// still this session's work. opening holds the ids of creating calls
	// whose result has not arrived yet. A false value identifies a poll,
	// whose output needs the wrapper's confirmation to establish creation.
	created []byte
	opening map[string]bool
	// published is one line per page the session published, "url\ttitle", by
	// the same pairing: a call to Claude Code's Artifact tool, and the result
	// that printed the page's address. A configured host's page adds a third
	// field, its key, and keeps one line per key. publishing holds the publish
	// calls whose result has not arrived yet, by call id.
	published  []byte
	publishing map[string]pendingPublish
	// blooms holds one trigram filter per blockBytes of text, so a query
	// skips every block that cannot contain it without reading the block.
	blooms []bloom
	// newlines[i] is how many turns end before byte i*newlineStep, so a
	// hit's distance from the newest turn is one lookup and a scan of at
	// most newlineStep bytes rather than a count to the end of the text.
	newlines []int32
}

// New creates an empty index.
func New(opts Options) *Index {
	x := &Index{limits: opts.Limits, sessionBytes: opts.SessionBytes, totalBytes: opts.TotalBytes,
		opencodePath: opts.OpenCodeDB, hosts: opts.PageHosts, sessions: map[string]*session{}}
	if x.limits == (Limits{}) {
		x.limits = DefaultLimits
	}
	if x.sessionBytes <= 0 {
		x.sessionBytes = DefaultSessionBytes
	}
	if x.totalBytes <= 0 {
		x.totalBytes = DefaultTotalBytes
	}
	return x
}

// Created is every pull request URL a session's history shows it opening
// itself, one per line, oldest first. Empty for a session the index does not
// hold or has not caught up on yet. Safe to call from any goroutine.
//
// Opening is the evidence, not mentioning: a session that discusses ten pull
// requests is working on none of them in particular, and a board that linked
// all ten would be wrong about nine. The pairing of call and result is what
// says the URL came back from the command that made it.
func (x *Index) Created(key string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	s := x.sessions[key]
	if s == nil {
		return ""
	}
	return string(s.created)
}

// Published is every page a session's history shows it publishing itself, one
// "url\ttitle" line each, oldest first; the title is empty when the call named
// none. A page on a configured host is "url\ttitle\tkey", its line carrying the
// latest address and title published under that key. Empty for a session the
// index does not hold or has not caught up on. Safe to call from any goroutine.
//
// As with Created, publishing is the evidence and mentioning is not: a
// session links pages other sessions published as readily as its own.
func (x *Index) Published(key string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	s := x.sessions[key]
	if s == nil {
		return ""
	}
	return string(s.published)
}

// Close releases the opencode connection, if one was opened.
func (x *Index) Close() error {
	return x.opencode.close()
}

// Hit is one session the query was found in, and how strongly.
type Hit struct {
	Key string
	// Terms is which of the query's terms (ParseQuery's order) the session's
	// history holds. Search answers only sessions holding all of them;
	// SearchTerms also answers those holding some, so the board can find the
	// rest in a row's title or pane.
	Terms Mask
	// Count is how many times the query occurs in the session's text, up to
	// maxHitsPerBlock per block: for a query of several terms, the count of
	// the scarcest one it holds.
	Count int
	// Score weights each occurrence by what wrote it and how recent it is:
	// one the operator typed in the newest turn counts a full point, the
	// same term in a tool's output a third of that, and either about half
	// as much recencyTurns turns back. A session that keeps talking about
	// the query outranks one that mentioned it once, a recent mention
	// outranks an old one, and what the operator said outranks what a tool
	// printed.
	//
	// A query of several terms scores each term that way, saturates each
	// below a point, and combines them by their harmonic mean times their
	// number, so the scarcest term bounds the sum and a word the session
	// repeats all day cannot carry a rare one. Above that, a session holding
	// every term in one turn outranks one that has them scattered, and one
	// holding them as a phrase or nearly outranks both.
	Score float64
}

const (
	// maxHitsPerBlock bounds what one block reports: a block is a few hundred
	// turns, and sixteen mentions in it already say "chatty" as loudly as
	// two hundred would, at a fraction of the scan.
	maxHitsPerBlock = 16
	recencyTurns    = 20.0
	// proximityWindow is how far from an occurrence of the scarcest term the
	// others are looked for, within its turn, when ranking how close
	// together a session holds them.
	proximityWindow = 4 << 10
	// phraseSlack is how many bytes may separate two terms that still read
	// as one phrase: a space, a hyphen, "a/b", "a, b".
	phraseSlack = 3
	// proximityAnchors bounds how many occurrences of the scarcest term are
	// tried as the centre of that look.
	proximityAnchors = 64
)

// Search is every board session whose history holds every term of query
// (see ParseQuery), in any order, best first. ok is false when no term is
// long enough for the index, which is not an error: the caller matches
// metadata alone, as it would with no index at all.
func (x *Index) Search(query string, limit int) (hits []Hit, ok bool, err error) {
	return x.search(query, limit, false)
}

// SearchTerms is Search, also answering the sessions that hold only some of
// the terms, each with the terms it holds; those that hold all of them come
// first. The board uses it to match a session whose title holds one word and
// whose transcript holds another.
func (x *Index) SearchTerms(query string, limit int) (hits []Hit, ok bool, err error) {
	return x.search(query, limit, true)
}

// search scans every candidate session for every term. The text was
// lowercased when the index read it and the query is lowercased here, the
// same fold the board applies to pane text. Sessions and blocks are scanned
// in parallel: the work is a substring search per block, and the blocks are
// independent.
func (x *Index) search(query string, limit int, partial bool) (hits []Hit, ok bool, err error) {
	// The operator is waiting on this one with their hands on the keyboard,
	// which is the whole reason it is a scan of memory rather than an index.
	// What the span may say about the query is how long it was, never what it
	// said: a filter is typed, and typing is the one thing that must not leave
	// this machine.
	scanned := 0
	q := ParseQuery(query)
	if tracing.Enabled() {
		started := time.Now()
		defer func() {
			tracing.Record("search.query", started, time.Now(), err,
				tracing.Attr{Key: "query.runes", Value: utf8.RuneCountInString(query)},
				tracing.Attr{Key: "query.terms", Value: len(q.Terms)},
				tracing.Attr{Key: "scanned", Value: scanned},
				tracing.Attr{Key: "hits", Value: len(hits)},
				tracing.Attr{Key: "answered", Value: ok})
		}()
	}
	if !q.Indexable() {
		return nil, false, nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	terms := make([][]needle, len(q.Terms))
	for i, t := range q.Terms {
		terms[i] = x.splitQuery(t.Text)
	}

	// Narrowing, per term: when a term of the last query sits inside one of
	// this query's terms, only the sessions that held it can hold this one.
	candidates := make([]map[string]*session, len(q.Terms))
	x.lastMu.Lock()
	for i, t := range q.Terms {
		candidates[i] = x.sessions
		for j, old := range x.last.terms {
			if held := x.last.holders[j]; t.implies(old) && len(held) < len(candidates[i]) {
				narrowed := make(map[string]*session, len(held))
				for key := range held {
					if s, ok := x.sessions[key]; ok {
						narrowed[key] = s
					}
				}
				candidates[i] = narrowed
			}
		}
	}
	x.lastMu.Unlock()
	// After the narrowing, because narrowing is the optimisation and the
	// number worth reporting is what this query actually had to read.
	seen := map[string]bool{}
	for _, c := range candidates {
		for key := range c {
			seen[key] = true
		}
	}
	scanned = len(seen)

	// Work is handed out in chunks rather than sessions so one long session
	// does not bound the query on a single core. A plain term may be split
	// at any point as long as the pieces overlap by its length; a wildcard
	// term's segments must be found in order across the whole session, so
	// it scans sessions whole. Each worker reports where it found its term,
	// and the positions score the session afterwards.
	type job struct {
		key  string
		term int
		text []byte
		base int
		// span is how much of text a match may start in: the block itself,
		// not the overlap the next job also covers.
		span int
	}
	jobs := make(chan job)
	positions := map[string][][]int{}
	var found sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < max(1, runtime.GOMAXPROCS(0)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if at := occurrences(j.text, terms[j.term], j.span, j.base); len(at) > 0 {
					found.Lock()
					per := positions[j.key]
					if per == nil {
						per = make([][]int, len(terms))
						positions[j.key] = per
					}
					per[j.term] = append(per[j.term], at...)
					found.Unlock()
				}
			}
		}()
	}
	for ti, parts := range terms {
		overlap := len(parts[0].needle) - 1
		for key, s := range candidates[ti] {
			text := s.text
			if len(parts) > 1 {
				// Every segment must appear somewhere in the session; ordering
				// is the scan's job.
				if s.mayHoldAll(parts) {
					jobs <- job{key, ti, text, 0, len(text)}
				}
				continue
			}
			for i, at := 0, 0; at < len(text); i, at = i+1, at+blockBytes {
				if s.blooms[i].mayHold(parts[0]) {
					end := min(len(text), at+blockBytes+overlap)
					jobs <- job{key, ti, text[at:end], at, min(blockBytes, len(text)-at)}
				}
			}
		}
	}
	close(jobs)
	wg.Wait()

	full := q.Full()
	holders := make([]map[string]bool, len(terms))
	for i := range holders {
		holders[i] = map[string]bool{}
	}
	for key, per := range positions {
		var mask Mask
		for i, at := range per {
			if len(at) > 0 {
				mask |= 1 << i
				holders[i][key] = true
			}
		}
		if !partial && mask != full {
			continue
		}
		hits = append(hits, x.sessions[key].score(key, terms, per, mask, full))
	}
	sort.Slice(hits, func(i, j int) bool {
		if fi, fj := hits[i].Terms == full, hits[j].Terms == full; fi != fj {
			return fi
		}
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Key < hits[j].Key
	})
	// Search calls can overlap; lastMu keeps a (terms, holders) pair whole.
	// A Refresh cannot overlap: it clears the cache under the write lock.
	x.lastMu.Lock()
	x.last.terms, x.last.holders = q.Terms, holders
	x.lastMu.Unlock()
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, true, nil
}

// occurrences is where the term starts in text, as absolute offsets, for
// starts inside the first span bytes. A single-segment term is found
// directly; a wildcard term is found segment by segment in order, and its
// occurrence is where its first segment starts.
func occurrences(text []byte, parts []needle, span, base int) []int {
	var at []int
	for from := 0; from < span && len(at) < maxHitsPerBlock; {
		start, _ := matchAt(text, parts, from)
		if start < 0 || start >= span {
			break
		}
		at = append(at, base+start)
		from = start + 1
	}
	return at
}

// matchAt is the first match of a term's segments, in order, starting at or
// after from: where its first segment starts and its last one ends, or -1.
func matchAt(text []byte, parts []needle, from int) (start, end int) {
	idx := indexRare(text[from:], parts[0])
	if idx < 0 {
		return -1, -1
	}
	start = from + idx
	end = start + len(parts[0].needle)
	for _, part := range parts[1:] {
		idx := indexRare(text[end:], part)
		if idx < 0 {
			return -1, -1
		}
		end += idx + len(part.needle)
	}
	return start, end
}

// termScore weights each occurrence by how many turns back from the
// session's newest text it sits and by what wrote it.
func (s *session) termScore(at []int) float64 {
	score := 0.0
	for _, pos := range at {
		ago := s.turns - s.turnsBefore(pos)
		score += s.kindAt(pos).Weight() / (1 + float64(ago)/recencyTurns)
	}
	return score
}

// score is a session's rank for its occurrences of each term. A one-term
// query is scored as the index always scored a query. See Hit.Score for
// several.
func (s *session) score(key string, terms [][]needle, per [][]int, mask, full Mask) Hit {
	hit := Hit{Key: key, Terms: mask}
	if len(per) == 1 {
		hit.Count = len(per[0])
		hit.Score = s.termScore(per[0])
		return hit
	}
	// Each term's score is saturated to below one point however often it
	// appears, and the terms are combined by their harmonic mean, which the
	// scarcest of them bounds: a word the session repeats all day cannot
	// make up for the rare word it barely holds.
	held, inverse := 0, 0.0
	for _, at := range per {
		if len(at) == 0 {
			continue
		}
		if hit.Count == 0 || len(at) < hit.Count {
			hit.Count = len(at)
		}
		t := s.termScore(at)
		held++
		inverse += (t + 1) / t
	}
	if held > 0 {
		hit.Score = float64(held*held) / inverse
	}
	if mask == full {
		hit.Score += float64(s.proximity(terms, per) * len(per))
	}
	return hit
}

// proximity is how close together the session holds every term: 2 when
// some turn holds them as a phrase (each within phraseSlack bytes of the
// next, in any order), 1 when some turn holds them all, 0 when no turn does.
// It looks around the occurrences of the scarcest term, which the scan has
// already found, for the others.
func (s *session) proximity(terms [][]needle, per [][]int) int {
	anchor := 0
	for i, at := range per {
		if len(at) < len(per[anchor]) {
			anchor = i
		}
	}
	at := append([]int(nil), per[anchor]...)
	sort.Ints(at)
	if len(at) > proximityAnchors {
		at = at[len(at)-proximityAnchors:]
	}
	best := 0
	for _, pos := range at {
		lo, hi := s.turnAround(pos)
		window := s.text[lo:hi]
		_, aEnd := matchAt(window, terms[anchor], pos-lo)
		if aEnd < 0 {
			continue
		}
		spanLo, spanHi, lengths := pos-lo, aEnd, aEnd-(pos-lo)
		all := true
		for i, parts := range terms {
			if i == anchor {
				continue
			}
			// The occurrence nearest the anchor's. Matches come left to
			// right, so past the anchor each is further than the last.
			bestDist, bLo, bHi := -1, 0, 0
			for from := 0; from < len(window); {
				start, end := matchAt(window, parts, from)
				if start < 0 || bestDist >= 0 && start-aEnd >= bestDist {
					break
				}
				dist := max(0, start-aEnd, (pos-lo)-end)
				if bestDist < 0 || dist < bestDist {
					bestDist, bLo, bHi = dist, start, end
				}
				from = start + 1
			}
			if bestDist < 0 {
				all = false
				break
			}
			spanLo, spanHi, lengths = min(spanLo, bLo), max(spanHi, bHi), lengths+bHi-bLo
		}
		if !all {
			continue
		}
		best = max(best, 1)
		if spanHi-spanLo-lengths <= phraseSlack*(len(terms)-1) {
			return 2
		}
	}
	return best
}

// turnAround is the turn holding offset pos, clipped to proximityWindow
// bytes either side of it. A turn runs on past its first line through every
// line marked as its continuation, so a reply's later paragraphs are the
// same turn as its first.
func (s *session) turnAround(pos int) (lo, hi int) {
	floor, ceil := max(0, pos-proximityWindow), min(len(s.text), pos+proximityWindow)
	lo = bytes.LastIndexByte(s.text[:pos], '\n') + 1
	for lo > floor && lo < len(s.text) && s.text[lo]&continuation != 0 {
		lo = bytes.LastIndexByte(s.text[:lo-1], '\n') + 1
	}
	hi = pos
	for hi < ceil {
		nl := bytes.IndexByte(s.text[hi:ceil], '\n')
		if nl < 0 {
			hi = ceil
			break
		}
		hi += nl
		if hi+1 >= len(s.text) || s.text[hi+1]&continuation == 0 {
			break
		}
		hi++
	}
	return max(lo, floor), hi
}

// kindAt is what wrote the line an offset falls in: the byte the line
// starts with, continuation bit aside.
func (s *session) kindAt(pos int) Kind {
	start := bytes.LastIndexByte(s.text[:pos], '\n') + 1
	if start >= len(s.text) {
		return KindAssistant
	}
	return Kind(s.text[start] &^ continuation)
}

// turnsBefore is how many turns end before byte offset pos.
func (s *session) turnsBefore(pos int) int {
	seg := pos / newlineStep
	if seg >= len(s.newlines) {
		seg = len(s.newlines) - 1
	}
	if seg < 0 {
		return 0
	}
	return int(s.newlines[seg]) + turnStarts(s.text, seg*newlineStep, pos)
}

// Match reports whether text contains one term, with Wildcard standing for
// any run of characters; whitespace in it is literal. The board matches a
// whole query through Query.Mask, which applies Match to each term, so a
// term means the same thing there as in the index. Both arguments are
// matched as given; the caller folds case.
func Match(text, query string) bool {
	at := 0
	for _, part := range strings.Split(query, Wildcard) {
		idx := strings.Index(text[at:], part)
		if idx < 0 {
			return false
		}
		at += idx + len(part)
	}
	return true
}

// needle is one wildcard-free segment of a term: its bytes, the offset of
// its rarest byte (chosen against the index's histogram once per query),
// and the bloom bits of its leading trigrams.
type needle struct {
	needle []byte
	anchor int
	bits   []uint32
}

// splitQuery is a term's segments. A wildcard at either end, or two in a
// row, asks for nothing a substring search does not already allow, so the
// segments it would leave empty are dropped; ParseQuery has already dropped
// a term with no segment at all.
func (x *Index) splitQuery(term string) []needle {
	var parts []needle
	for _, part := range strings.Split(term, Wildcard) {
		if part == "" {
			continue
		}
		n := needle{needle: []byte(part)}
		for i, b := range n.needle {
			if x.hist[b] < x.hist[n.needle[n.anchor]] {
				n.anchor = i
			}
		}
		head := n.needle[:min(len(n.needle), bloomTail)]
		for i := 0; i+3 <= len(head); i++ {
			n.bits = append(n.bits, trigramBit(head[i], head[i+1], head[i+2]))
		}
		parts = append(parts, n)
	}
	return parts
}

// indexRare is bytes.Index anchored on the needle's rarest byte. bytes.Index
// anchors on the first byte, which for "terraform" means stopping at every
// t in the text and comparing; anchoring on the m instead runs IndexByte,
// which is a SIMD sweep, over nearly the whole text between candidates.
func indexRare(text []byte, n needle) int {
	if len(n.needle) == 0 {
		return 0
	}
	if len(n.needle) == 1 {
		return bytes.IndexByte(text, n.needle[0])
	}
	rare := n.needle[n.anchor]
	// The anchor byte cannot sit before offset anchor, nor so late that the
	// needle's tail overruns the text.
	for i := n.anchor; i+len(n.needle)-n.anchor <= len(text); {
		j := bytes.IndexByte(text[i:], rare)
		if j < 0 {
			return -1
		}
		start := i + j - n.anchor
		if start+len(n.needle) <= len(text) && bytes.Equal(text[start:start+len(n.needle)], n.needle) {
			return start
		}
		i += j + 1
	}
	return -1
}

// Stats is the index's size, for the settings view and the benchmarks.
type Stats struct {
	Sources int
	Turns   int
	// Bytes is the text held in memory, which is what the budgets bound;
	// Filters is the block filters beside it, each folded to what its
	// block holds: a few percent of Bytes on real transcripts.
	Bytes   int64
	Filters int64
}

// Stats counts what the index holds.
func (x *Index) Stats() Stats {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var st Stats
	for _, s := range x.sessions {
		st.Sources++
		st.Turns += s.turns
		st.Bytes += int64(len(s.text))
		for _, f := range s.blooms {
			st.Filters += int64(len(f.words)) * 8
		}
	}
	return st
}
