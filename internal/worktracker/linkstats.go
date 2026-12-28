package worktracker

import (
	"fmt"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/worklink"
)

// LinkStats is how the work references in the board's sessions resolved, for the operator to
// read locally (it goes in `gate-inbox dump`). It holds counts only: no repository name, no
// reference text and no address, and it is sent nowhere.
//
// A reference is counted once per session, by its written text, at the outcome it last had:
// "widgets#7" written forty times in one session is one, and it moves from unknown to linked
// when the catalog learns the name rather than counting twice. Sessions the board has dropped
// keep their counts.
type LinkStats struct {
	// Sessions is how many sessions have had a reference counted, dropped ones included.
	Sessions int
	// References is how many distinct references were counted; each By array sums to it.
	References int
	ByForm     [4]int // indexed by worklink.Form
	BySource   [6]int // indexed by worklink.Source
	ByOutcome  [5]int // indexed by worklink.Outcome
	Catalog    CatalogHealth
}

// CatalogHealth is the repository catalog's state, as the tracker last read it from the store.
type CatalogHealth struct {
	// On is whether this board keeps a catalog at all: false with GitHub switched off or a
	// store that cannot hold one.
	On bool
	// SignedIn is whether gh has said which account it is signed in as.
	SignedIn bool
	// Repos is how many repositories the catalog places, forks' parents included.
	Repos int
	// CompleteAt is when the last complete listing finished; zero for never.
	CompleteAt time.Time
	// ListedAt is when the last listing of any kind wrote; Partial is whether it was incomplete.
	ListedAt time.Time
	Partial  bool
	// NextAt is the earliest the next listing may start.
	NextAt time.Time
	// FailedAt is when this process's last listing failed and wrote nothing; zero for never.
	FailedAt time.Time
	// Listing is whether this process is listing now.
	Listing bool
}

// refsPerSession bounds the distinct references remembered for one session, so a session
// printing generated text cannot grow the tally without limit. References past it go uncounted.
const refsPerSession = 1024

// refClass is what one reference came to.
type refClass struct {
	form    worklink.Form
	source  worklink.Source
	outcome worklink.Outcome
}

// linkTally is the counts behind LinkStats. Guarded by Tracker.mu.
type linkTally struct {
	// live is, per session, each distinct reference's written text, lowercased, and its class.
	live map[string]map[string]refClass
	// gone is the counts of sessions the board has dropped.
	gone        LinkStats
	goneSession int
}

func (s *LinkStats) add(c refClass) {
	s.References++
	if int(c.form) < len(s.ByForm) {
		s.ByForm[c.form]++
	}
	if int(c.source) < len(s.BySource) {
		s.BySource[c.source]++
	}
	if int(c.outcome) < len(s.ByOutcome) {
		s.ByOutcome[c.outcome]++
	}
}

// countRefsLocked records refs, resolved from text, against a session. Called with t.mu held.
func (t *Tracker) countRefsLocked(id, text string, refs []worklink.Reference) {
	if len(refs) == 0 {
		return
	}
	if t.tally.live == nil {
		t.tally.live = map[string]map[string]refClass{}
	}
	seen := t.tally.live[id]
	if seen == nil {
		seen = map[string]refClass{}
		t.tally.live[id] = seen
	}
	for _, ref := range refs {
		if ref.Start < 0 || ref.End > len(text) || ref.Start >= ref.End {
			continue
		}
		key := strings.ToLower(text[ref.Start:ref.End])
		if _, ok := seen[key]; !ok && len(seen) >= refsPerSession {
			continue
		}
		seen[key] = refClass{form: ref.Form(text), source: ref.Source, outcome: ref.Outcome}
	}
}

// retireRefsLocked folds a dropped session's references into the kept counts. Called with t.mu
// held.
func (t *Tracker) retireRefsLocked(id string) {
	seen, ok := t.tally.live[id]
	if !ok {
		return
	}
	for _, c := range seen {
		t.tally.gone.add(c)
	}
	t.tally.goneSession++
	delete(t.tally.live, id)
}

// LinkStats is the counts so far and the catalog's health. It reads memory only, so the event
// loop may call it.
func (t *Tracker) LinkStats() LinkStats {
	t.mu.RLock()
	stats := t.tally.gone
	stats.Sessions = t.tally.goneSession + len(t.tally.live)
	for _, seen := range t.tally.live {
		for _, c := range seen {
			stats.add(c)
		}
	}
	c := t.catalog
	t.mu.RUnlock()
	if c != nil {
		if h := c.health.Load(); h != nil {
			stats.Catalog = *h
		}
		stats.Catalog.On = true
		stats.Catalog.Listing = c.listing.Load()
	}
	return stats
}

// Format is the stats as the dump prints them. now dates the ages.
func (s LinkStats) Format(now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "references=%d sessions=%d (each distinct reference once per session, at its latest outcome)\n",
		s.References, s.Sessions)
	row := func(label string, counts []int, name func(int) string) {
		b.WriteString(label)
		for i, n := range counts {
			fmt.Fprintf(&b, " %s=%d", name(i), n)
		}
		b.WriteByte('\n')
	}
	row("form:   ", s.ByForm[:], func(i int) string { return worklink.Form(i).String() })
	row("source: ", s.BySource[:], func(i int) string { return worklink.Source(i).String() })
	row("outcome:", s.ByOutcome[:], func(i int) string { return worklink.Outcome(i).String() })

	h := s.Catalog
	if !h.On {
		b.WriteString("catalog: off (GitHub switched off, or no store that keeps one)\n")
		return b.String()
	}
	ago := func(at time.Time) string {
		if at.IsZero() {
			return "never"
		}
		return now.Sub(at).Round(time.Second).String() + " ago"
	}
	until := func(at time.Time) string {
		if at.IsZero() || !at.After(now) {
			return "now"
		}
		return "in " + at.Sub(now).Round(time.Second).String()
	}
	fmt.Fprintf(&b, "catalog: signedIn=%v repos=%d lastComplete=%s lastListing=%s partial=%v next=%s lastFailed=%s listing=%v\n",
		h.SignedIn, h.Repos, ago(h.CompleteAt), ago(h.ListedAt), h.Partial, until(h.NextAt), ago(h.FailedAt), h.Listing)
	return b.String()
}
