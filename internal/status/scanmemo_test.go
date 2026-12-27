package status

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// withoutScanMemo is the same engine with the scan memo and the alternation
// sets off on every matcher it owns: the board as it read panes before
// either, and the reference the assertions below compare against. The single
// literals stay, as they were.
func withoutScanMemo(engine *Engine) *Engine {
	out := &Engine{tools: make(map[string]toolRules, len(engine.tools))}
	for name, tr := range engine.tools {
		copied := tr
		copied.rules = make([]rule, len(tr.rules))
		for i, r := range tr.rules {
			copied.rules[i] = rule{state: r.state, re: memoless(r.re)}
		}
		for _, field := range matcherFields(&copied) {
			*field = memoless(*field)
		}
		out.tools[name] = copied
	}
	return out
}

func memoless(m *matcher) *matcher {
	if m == nil {
		return nil
	}
	return &matcher{re: m.re, lit: m.lit, uncached: true}
}

func matcherFields(tr *toolRules) []**matcher {
	return []**matcher{
		&tr.activityCutoff, &tr.inputLine, &tr.turnEnd, &tr.chromeLine,
		&tr.blockedLine, &tr.trailingNote, &tr.arrowDialog, &tr.stepRow,
		&tr.stepEntry, &tr.busyLine, &tr.limitLine, &tr.limitMenu,
		&tr.errorLine, &tr.retryLine, &tr.scrolledLine, &tr.stashedLine,
		&tr.idleCompaction,
	}
}

// A matcher added to toolRules has to be added to matcherFields too, or the
// reference engine would keep its memo and compare the memo with itself.
func TestTheMemolessReferenceCoversEveryMatcher(t *testing.T) {
	want := 0
	typ := reflect.TypeFor[toolRules]()
	for i := range typ.NumField() {
		if typ.Field(i).Type == reflect.TypeFor[*matcher]() {
			want++
		}
	}
	if got := len(matcherFields(&toolRules{})); got != want {
		t.Fatalf("matcherFields lists %d matchers, toolRules has %d", got, want)
	}
}

// The memo's whole contract, at the primitive: whatever order texts arrive
// in, a full scan answers what the regexp answers for that text. The texts
// include copies of the same content at another address and texts that
// share a prefix, the two ways a key comparison could go wrong.
func TestAScanAnswersWhatTheRegexpDoesInAnyOrder(t *testing.T) {
	patterns := []string{`(?m)^❯`, `limit`, `(?m)^  ⎿  (?:You've|Your) [^\n]*$`, `x*`}
	var texts []string
	for _, frame := range fixtureFrames(t) {
		texts = append(texts, frame, strings.Clone(frame), frame[:len(frame)/2], frame+"\n❯ limit")
	}
	texts = append(texts, "", "❯", "limit\n❯ limit\n", "\n❯\n❯")
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	for _, pattern := range patterns {
		m := &matcher{re: regexp.MustCompile(pattern), lit: requiredLiteral(pattern)}
		for range 1500 {
			text := texts[rng.IntN(len(texts))]
			n := -1
			if rng.IntN(5) == 0 {
				n = rng.IntN(3)
			}
			if got, want := m.FindAllStringIndex(text, n), m.re.FindAllStringIndex(text, n); !reflect.DeepEqual(got, want) {
				t.Fatalf("pattern %q, n=%d, text of %d bytes: memo answered %v, regexp %v", pattern, n, len(text), got, want)
			}
		}
	}
}

// The memo has to be doing something: asking again about the same text, or
// the same content at another address, hands back the remembered result
// rather than scanning again. A count-limited scan is not remembered and
// leaves the full scan's memo alone.
func TestAScanOfTheTextJustScannedIsRemembered(t *testing.T) {
	m := &matcher{re: regexp.MustCompile(`(?m)^❯`)}
	pane := "one\n❯ two\nthree\n❯ four\n"
	first := m.FindAllStringIndex(pane, -1)
	if len(first) != 2 {
		t.Fatalf("found %v, want two cutoff rows", first)
	}
	if again := m.FindAllStringIndex(pane, -1); &again[0] != &first[0] {
		t.Fatal("the same text was scanned again instead of answered from the memo")
	}
	if copied := m.FindAllStringIndex(strings.Clone(pane), -1); &copied[0] != &first[0] {
		t.Fatal("the same content at another address was scanned again")
	}
	if limited := m.FindAllStringIndex(pane, 1); len(limited) != 1 || &limited[0] == &first[0] {
		t.Fatalf("a count-limited scan came from the full scan's memo: %v", limited)
	}
	if again := m.FindAllStringIndex(pane, -1); &again[0] != &first[0] {
		t.Fatal("a count-limited scan replaced the full scan's memo")
	}
	other := m.FindAllStringIndex("❯ other\n", -1)
	if len(other) != 1 || &other[0] == &first[0] {
		t.Fatalf("another text answered from the first text's memo: %v", other)
	}
	off := &matcher{re: m.re, uncached: true}
	if a, b := off.FindAllStringIndex(pane, -1), off.FindAllStringIndex(pane, -1); &a[0] == &b[0] {
		t.Fatal("a matcher with the memo off remembered a scan")
	}
}

// paneReads is every Engine method that reads a whole pane, one closure per
// method so the tests below can call them in any order.
var paneReads = []struct {
	name string
	read func(e *Engine, tool, pane string) string
}{
	{"Match", func(e *Engine, tool, pane string) string { s, ok := e.Match(tool, pane); return fmt.Sprint(s, ok) }},
	{"RuleMatch", func(e *Engine, tool, pane string) string { s, ok := e.RuleMatch(tool, pane); return fmt.Sprint(s, ok) }},
	{"ActivityRegion", func(e *Engine, tool, pane string) string {
		r, ok := e.ActivityRegion(tool, pane)
		return fmt.Sprint(r, ok)
	}},
	{"ViewportDisplaced", func(e *Engine, tool, pane string) string { return fmt.Sprint(e.ViewportDisplaced(tool, pane)) }},
	{"LimitBanner", func(e *Engine, tool, pane string) string { return e.LimitBanner(tool, pane) }},
	{"CapacityBanner", func(e *Engine, tool, pane string) string { return e.CapacityBanner(tool, pane) }},
	{"TypingHold", func(e *Engine, tool, pane string) string { return e.TypingHold(tool, pane) }},
	{"DeliveryHold", func(e *Engine, tool, pane string) string { return e.DeliveryHold(tool, pane) }},
	{"BackgroundRest", func(e *Engine, tool, pane string) string {
		s, ok := e.BackgroundRest(tool, pane)
		return fmt.Sprint(s, ok)
	}},
	{"DialogOwnsArrows", func(e *Engine, tool, pane string) string { return fmt.Sprint(e.DialogOwnsArrows(tool, pane)) }},
	{"StashHeld", func(e *Engine, tool, pane string) string { return fmt.Sprint(e.StashHeld(tool, pane)) }},
	{"DialogStepIsFirst", func(e *Engine, tool, pane string) string {
		a, b := e.DialogStepIsFirst(tool, pane)
		return fmt.Sprint(a, b)
	}},
	{"DialogStepIsLast", func(e *Engine, tool, pane string) string {
		a, b := e.DialogStepIsLast(tool, pane)
		return fmt.Sprint(a, b)
	}},
	{"limitSignal", func(e *Engine, tool, pane string) string { return strings.Join(e.tools[tool].limitSignal(pane), "\n") }},
	{"endedOnError", func(e *Engine, tool, pane string) string { return fmt.Sprint(e.tools[tool].endedOnError(pane)) }},
	{"codexFailed", func(e *Engine, tool, pane string) string { return fmt.Sprint(codexFailed(e.tools[tool], pane)) }},
	{"matchScope", func(e *Engine, tool, pane string) string { return e.tools[tool].matchScope(pane) }},
}

// memoPanes is every captured pane in every form the board reads, plus forms
// that sit next to one another in a memo: the same content at another
// address, and the pane cut short.
func memoPanes(t testing.TB) []string {
	var panes []string
	for _, fx := range capturedPanes(t) {
		for _, variant := range []string{"raw", "strip"} {
			if pane, ok := fx.variants[variant]; ok {
				panes = append(panes, pane, strings.Clone(pane), pane[:len(pane)*2/3])
			}
		}
	}
	return panes
}

func engineTools(e *Engine) []string {
	tools := make([]string, 0, len(e.tools))
	for name := range e.tools {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	return tools
}

// The order a pass reads panes in is not the order anything promised: the
// UI reads the selected pane between the poller's reads of others, and the
// child sweep reads panes of its own. Every read, of any pane, as any tool,
// in a random order, answers what the engine without the memo answers.
func TestEveryPaneReadsTheSameWithTheMemoInAnyOrder(t *testing.T) {
	memo := defaultEngine(t)
	reference := withoutScanMemo(memo)
	panes := memoPanes(t)
	tools := engineTools(memo)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 1))
	steps := 20000
	if testing.Short() {
		steps = 4000
	}
	for range steps {
		read := paneReads[rng.IntN(len(paneReads))]
		tool := tools[rng.IntN(len(tools))]
		pane := panes[rng.IntN(len(panes))]
		if got, want := read.read(memo, tool, pane), read.read(reference, tool, pane); got != want {
			t.Fatalf("%s as %s on a %d-byte pane: %q with the memo, %q without it", read.name, tool, len(pane), got, want)
		}
	}
}

// The memo is shared by every goroutine that reads a pane, so it is read
// here by several at once, each in its own random order, against answers
// worked out beforehand by the engine without it. Run under -race this is
// also the lock's test.
func TestThePaneReadsAgreeWhenGoroutinesShareTheMemo(t *testing.T) {
	memo := defaultEngine(t)
	reference := withoutScanMemo(memo)
	panes := memoPanes(t)
	tools := engineTools(memo)
	type ask struct{ read, tool, pane int }
	var asks []ask
	answers := map[ask]string{}
	for p := range panes {
		for tl := range tools {
			for r := range paneReads {
				if (p+tl+r)%7 != 0 {
					continue
				}
				a := ask{r, tl, p}
				asks = append(asks, a)
				answers[a] = paneReads[r].read(reference, tools[tl], panes[p])
			}
		}
	}
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(seed, uint64(g)))
			for range 1500 {
				a := asks[rng.IntN(len(asks))]
				if got := paneReads[a.read].read(memo, tools[a.tool], panes[a.pane]); got != answers[a] {
					t.Errorf("%s as %s on pane %d: %q with the memo shared, %q without it",
						paneReads[a.read].name, tools[a.tool], a.pane, got, answers[a])
					return
				}
			}
		})
	}
	wg.Wait()
}

// The poller's reads of one pane in a pass, in the order it makes them: the
// search excerpt's region, then deriveCleanPaneStatus (displacement, the
// region again, Match) and settleBackground. "now" is the board with the scan
// memo and the alternation sets, "before" is the board without either.
func BenchmarkOnePassOfReadsPerPane(b *testing.B) {
	memo := defaultEngine(b)
	scan := withoutScanMemo(memo)
	var panes []paneFixture
	for _, fx := range capturedPanes(b) {
		if _, ok := fx.variants["strip"]; ok {
			panes = append(panes, fx)
		}
	}
	run := func(b *testing.B, e *Engine) {
		for b.Loop() {
			for _, fx := range panes {
				pane := fx.variants["strip"]
				e.ActivityRegion(fx.tool, pane)
				e.ViewportDisplaced(fx.tool, pane)
				e.ActivityRegion(fx.tool, pane)
				e.Match(fx.tool, pane)
				e.BackgroundRest(fx.tool, pane)
			}
		}
	}
	b.Run("now", func(b *testing.B) { run(b, memo) })
	b.Run("before", func(b *testing.B) { run(b, scan) })
}

// A narrow pane can break a banner inside the very words the prefilter looks
// for ("You've hit" over "  your usage limit"), so no row holds the literal
// and only the rows joined back up do. The gate in newestLimit reads the
// joined words, so it still lets that banner through, and finds it where the
// engine without any prefilter does.
func TestABannerWrappedInsideItsLiteralIsStillFound(t *testing.T) {
	gated := defaultEngine(t)
	bare := withoutPrefilters(gated)
	cases := map[string][]string{
		"wrapped inside the literal": {"⏺ Done.", "", "You've hit", "  your usage limit · resets 3pm"},
		"wrapped after the literal":  {"⏺ Done.", "", "You've hit your", "  usage limit · resets 3pm"},
		"wrapped twice":              {"⏺ Done.", "", "You've", "  hit your usage", "  limit · resets 3pm"},
		"no banner":                  {"⏺ Done.", "", "You've hit", "  a snag"},
	}
	for name, lines := range cases {
		tr, ref := gated.tools["claude"], bare.tools["claude"]
		start, end, found := tr.newestLimit(lines)
		wantStart, wantEnd, wantFound := ref.newestLimit(lines)
		if start != wantStart || end != wantEnd || found != wantFound {
			t.Errorf("%s: newestLimit = %d,%d,%v with the prefilter, %d,%d,%v without it", name, start, end, found, wantStart, wantEnd, wantFound)
		}
		if found != (name != "no banner") {
			t.Errorf("%s: found = %v", name, found)
		}
	}
}
