package status

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"sync"
)

// A matcher is one configured pattern plus a plain string every match of it
// must contain, or failing that a few strings every match contains one of.
//
// The rules run about ten scans over the same pane text per session per pass,
// and at 55 sessions that was ~49ms of regex every two seconds -- on panes
// where almost every rule misses, because an ordinary working pane has no
// dialog in it at all. strings.Contains over the same 12.5 KB reads at
// 2,470 MB/s, some forty times faster than the quickest of those patterns, so
// asking the cheap question first turns a miss into 0.2µs and leaves a hit
// costing what it always did.
//
// The literal is derived from the pattern rather than written beside it,
// because the patterns are the user's: a tool's rules come out of the config
// file and a literal maintained by hand would go stale the first time
// somebody edited one. A pattern with no literal that is certainly required
// -- an alternation, a character class, anything case-folded -- gets no
// prefilter and runs exactly as before. That asymmetry is the safety
// argument: a wrong literal silently stops a status from ever matching, and a
// missing one only costs time.
//
// An alternation gets a set instead: anyOf, one literal from each branch, so a
// text holding none of them holds no match. It is what the limit and error
// banners needed. Each is an alternation of every wording the tool has used,
// so none had a literal, and the banner checks scanned every pane for them
// several times a pass on panes that almost never show one.
type matcher struct {
	re    *regexp.Regexp
	lit   string
	anyOf []string

	// uncached turns off the scan memo below, so a test can build the engine
	// the way it ran before the memo existed and compare against it.
	uncached bool
	// The memo: the last text FindAllStringIndex scanned in full, and what it
	// found there. See FindAllStringIndex.
	mu      sync.Mutex
	scanned bool
	text    string
	found   [][]int
}

// compiled holds every matcher this process has built, by pattern. A matcher's
// pattern never changes once built, a *regexp.Regexp is safe for concurrent
// use and the scan memo takes a lock, so every engine built from the same
// config shares one. Engines are built per
// call on the board's read paths (each BoardRead, each resting-status check),
// and compiling the built-in tools' rules afresh cost about 4ms and 840KB a
// time. The patterns come from config.toml, so the set stays as small as the
// config is.
var compiled sync.Map // pattern -> *matcher

func newMatcher(pattern string) (*matcher, error) {
	if m, ok := compiled.Load(pattern); ok {
		return m.(*matcher), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	built := &matcher{re: re, lit: requiredLiteral(pattern)}
	if built.lit == "" {
		built.anyOf = requiredAnyOf(pattern)
	}
	m, _ := compiled.LoadOrStore(pattern, built)
	return m.(*matcher), nil
}

// excludes reports whether s certainly holds no match: it lacks the literal
// every match contains, or every one of the literals each match contains one
// of. False says nothing either way, and is all a pattern with neither says.
func (m *matcher) excludes(s string) bool {
	if m.lit != "" {
		return !strings.Contains(s, m.lit)
	}
	for _, lit := range m.anyOf {
		if strings.Contains(s, lit) {
			return false
		}
	}
	return m.anyOf != nil
}

// gated reports whether excludes can ever say true.
func (m *matcher) gated() bool { return m.lit != "" || m.anyOf != nil }

// String is the pattern itself, so a failure message names what did not
// match rather than a pointer.
func (m *matcher) String() string { return m.re.String() }

func (m *matcher) MatchString(s string) bool {
	if m.excludes(s) {
		return false
	}
	return m.re.MatchString(s)
}

func (m *matcher) FindStringIndex(s string) []int {
	if m.excludes(s) {
		return nil
	}
	return m.re.FindStringIndex(s)
}

// FindAllStringIndex is regexp's, and a full scan (n < 0) of the text this
// matcher scanned last is answered from that scan.
//
// One pane is cut at its activity cutoff about seven times a pass: the poller
// asks for the region, then Match asks for it again for every limit, error
// and busy signal and for the turn's scope, and every ask scans the whole pane
// for the last cutoff row. The limit checks scan the whole pane for the same
// banner twice as well. Every one of those asks is about the pane the
// previous one asked about, so one remembered scan per matcher serves them,
// and the board reads one pane through to the end before it starts the next.
//
// The memo is the text and its result, so the answer is the regexp's for that
// exact text whoever asks: a pane that has not changed since it was scanned
// compares equal, and the comparison is free when it is the same string. Any
// other text is scanned and becomes the remembered one, which bounds the memo
// to one pane per matcher. A scan with a count is never remembered.
//
// The result is shared by everyone who asks for the same text, so a caller
// must not write into it.
func (m *matcher) FindAllStringIndex(s string, n int) [][]int {
	if m.excludes(s) {
		return nil
	}
	if n >= 0 || m.uncached {
		return m.re.FindAllStringIndex(s, n)
	}
	m.mu.Lock()
	if m.scanned && m.text == s {
		found := m.found
		m.mu.Unlock()
		return found
	}
	m.mu.Unlock()
	// Scanned outside the lock: the poller and the UI read through the same
	// matchers, and neither should wait on the other's scan.
	found := m.re.FindAllStringIndex(s, n)
	m.mu.Lock()
	m.scanned, m.text, m.found = true, s, found
	m.mu.Unlock()
	return found
}

// requiredLiteral returns a string that appears verbatim in every string the
// pattern matches, or "" when the pattern implies none.
//
// It is deliberately timid. Every operator it does not understand answers ""
// rather than a guess, and the only thing it ever returns is a run of literal
// runes the match cannot avoid passing through.
func requiredLiteral(pattern string) string {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return ""
	}
	return longestRequired(parsed.Simplify())
}

func longestRequired(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		// A case-folded literal is not a literal: "ERROR:" matches the
		// pattern and contains none of "error:". Nothing is extracted from
		// one at all, rather than the caseless runes inside it, because a
		// literal worth gating on is one long enough to be rare.
		if re.Flags&syntax.FoldCase != 0 {
			return ""
		}
		return string(re.Rune)
	case syntax.OpCapture, syntax.OpPlus:
		// One repetition at minimum, so whatever the body requires, the whole
		// requires.
		return longestRequired(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return longestRequired(re.Sub[0])
		}
		return ""
	case syntax.OpConcat:
		// Every piece of a concatenation is passed through, so any piece's
		// requirement is the whole's. The longest is taken because a longer
		// literal is the rarer one, and rarity is the entire point.
		best := ""
		for _, sub := range re.Sub {
			if lit := longestRequired(sub); len(lit) > len(best) {
				best = lit
			}
		}
		return best
	}
	// Alternations, character classes, optional groups, anchors and anything
	// else: a match can reach the end without any particular byte. An
	// alternation whose branches share a literal would be extractable in
	// principle; it is not extracted here, because "in principle" is how a
	// status stops matching.
	return ""
}

// maxAnyOf is the most literals an alternation's set may hold. Each one is a
// scan of the text when none is there, so past a handful the set stops being
// cheaper than the pattern it stands in front of.
const maxAnyOf = 16

// requiredAnyOf returns strings at least one of which appears verbatim in
// every string the pattern matches, or nil when the pattern implies none.
//
// It is as timid as requiredLiteral and walks the pattern the same way, with
// one more operator understood: a match of an alternation is a match of one
// of its branches, so it contains one of the strings some branch requires,
// and the union of the branches' sets is the alternation's. A branch with no
// set leaves the alternation with none, because a match can go through that
// branch.
func requiredAnyOf(pattern string) []string {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	return anyRequired(parsed.Simplify())
}

func anyRequired(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 || len(re.Rune) == 0 {
			return nil
		}
		return []string{string(re.Rune)}
	case syntax.OpCapture, syntax.OpPlus:
		return anyRequired(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return anyRequired(re.Sub[0])
		}
		return nil
	case syntax.OpConcat:
		// Every piece is passed through, so any piece's set is the whole's.
		// The rarest is taken: the one whose shortest literal is longest.
		var best []string
		for _, sub := range re.Sub {
			if set := anyRequired(sub); set != nil && rarer(set, best) {
				best = set
			}
		}
		return best
	case syntax.OpAlternate:
		var union []string
		for _, sub := range re.Sub {
			set := anyRequired(sub)
			if set == nil {
				return nil
			}
			for _, lit := range set {
				if !slices.Contains(union, lit) {
					union = append(union, lit)
				}
			}
		}
		if len(union) > maxAnyOf {
			return nil
		}
		return union
	}
	return nil
}

// rarer reports whether set a gates better than set b: its shortest literal
// is longer, or as long with fewer literals to look for.
func rarer(a, b []string) bool {
	if b == nil {
		return true
	}
	shortest := func(set []string) int {
		n := len(set[0])
		for _, lit := range set[1:] {
			n = min(n, len(lit))
		}
		return n
	}
	if sa, sb := shortest(a), shortest(b); sa != sb {
		return sa > sb
	}
	return len(a) < len(b)
}
