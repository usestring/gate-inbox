package search

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// termFixture is a small board whose sessions mention the same few words in
// different orders, distances and blocks.
func termFixture(t *testing.T) (*Index, []Target) {
	t.Helper()
	x := openTest(t, Options{})
	dir := t.TempDir()
	var targets []Target
	write := func(name string, lines ...string) {
		path := filepath.Join(dir, name+".jsonl")
		writeLines(t, path, lines...)
		targets = append(targets, Target{Key: name, Tool: ToolClaude, Path: path})
	}
	// Far apart: more than a block of filler between the two words, so no
	// one block holds both.
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 400)
	var far []string
	far = append(far, userLine("the collector restarted"))
	for i := 0; i < (blockBytes/len(filler))+4; i++ {
		far = append(far, userLine(filler))
	}
	far = append(far, userLine("then the rollout paused"))
	write("far", far...)
	write("phrase", userLine("the collector rollout is stuck"))
	write("reversed", userLine("rollout of the new collector"))
	write("one", userLine("only the collector is here"))
	write("neither", userLine("nothing to see"))
	refreshAll(t, x, targets)
	return x, targets
}

// Words separated by whitespace match in any order and at any distance,
// across blocks, and each must be present somewhere.
func TestSearchMatchesEveryTermInAnyOrder(t *testing.T) {
	x, _ := termFixture(t)
	for query, want := range map[string][]string{
		"collector rollout":      {"far", "phrase", "reversed"},
		"rollout collector":      {"far", "phrase", "reversed"},
		"  rollout   collector ": {"far", "phrase", "reversed"},
		"collector":              {"far", "one", "phrase", "reversed"},
		"collector absentword":   nil,
	} {
		if got := hits(t, x, query); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: got %v want %v", query, got, want)
		}
	}
}

func TestParseQuery(t *testing.T) {
	for _, c := range []struct {
		query string
		want  string
	}{
		{"collector rollout", `[{collector false} {rollout false}]`},
		{"  Collector\tROLLOUT  ", `[{collector false} {rollout false}]`},
		{`"collector rollout" stuck`, `[{collector rollout true} {stuck false}]`},
		{`stuck "collector ro`, `[{stuck false} {collector ro true}]`}, // still being typed
		{`"`, `[]`},
		{`"" x`, `[{x false}]`},
		{`db-*-07 * ** proxy`, `[{db-*-07 false} {proxy false}]`}, // a bare wildcard asks nothing
		{`"db-* 07"`, `[{db-* 07 true}]`},
		{"proxy proxy", `[{proxy false}]`},
		{`a"b c"d`, `[{a false} {b c true} {d false}]`},
	} {
		if got := fmt.Sprint(ParseQuery(c.query).Terms); got != c.want {
			t.Errorf("ParseQuery(%q) = %s want %s", c.query, got, c.want)
		}
	}
	if q := ParseQuery("ci db"); q.Indexable() {
		t.Error("a query of short terms alone is left to the metadata filter")
	}
	if q := ParseQuery("ci proxy"); !q.Indexable() {
		t.Error("a short term beside a long one is searched")
	}
	if q := ParseQuery("ci"); q.Indexable() {
		t.Error("a lone short query is not indexed, as before")
	}
}

func TestQueryMaskMatchesTermsAnywhere(t *testing.T) {
	text := "fatal: could not resolve db-primary-07 behind the proxy"
	for query, want := range map[string]bool{
		"proxy resolve":          true,
		"proxy db-*-07":          true,
		`"resolve db-primary"`:   true,
		`"db-primary resolve"`:   false, // a phrase keeps its order
		`"resolve * 07"`:         false, // the spaces in a phrase are literal
		`"resolve db*07"`:        true,
		"proxy absent":           false,
		"*":                      true,
		"":                       true,
		`"could not`:             true, // an unclosed quote is a phrase to the end
		`"could not resolve  db`: false,
	} {
		if got := MatchQuery(text, query); got != want {
			t.Errorf("MatchQuery(%q) = %v want %v", query, got, want)
		}
	}
	q := ParseQuery("proxy absent resolve")
	if got := q.Mask(text); got != 0b101 {
		t.Errorf("mask = %b", got)
	}
}

func TestSearchPhrasesWildcardsAndShortTerms(t *testing.T) {
	x, _ := termFixture(t)
	for query, want := range map[string][]string{
		`"collector rollout"`:   {"phrase"},
		`"rollout collector"`:   nil,
		`"collector rollout`:    {"phrase"}, // still typing the closing quote
		`"collector ro`:         {"phrase"},
		`rollout "new collect"`: {"reversed"},
		"coll*tor roll*t":       {"far", "phrase", "reversed"},
		"roll*collector":        {"reversed"},
		"collector *":           {"far", "one", "phrase", "reversed"},
		// A short term beside a long one is searched, not dropped.
		"is collector":  {"one", "phrase"},
		"collector qz":  nil,
		"of collector":  {"reversed"},
		"collector the": {"far", "one", "phrase", "reversed"},
	} {
		if got := hits(t, x, query); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: got %v want %v", query, got, want)
		}
	}
	// Short terms alone are not the index's to answer.
	if _, ok, _ := x.Search("is of", 10); ok {
		t.Error(`"is of" answered`)
	}
}

// SearchTerms says which terms each session holds, so a term the history
// lacks can be found in the row's title or pane instead.
func TestSearchTermsReportsWhichTermsEachSessionHolds(t *testing.T) {
	x, _ := termFixture(t)
	got, ok, err := x.SearchTerms("rollout collector absentword", 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	masks := map[string]Mask{}
	for _, h := range got {
		masks[h.Key] = h.Terms
	}
	want := map[string]Mask{"far": 0b011, "phrase": 0b011, "reversed": 0b011, "one": 0b010}
	if fmt.Sprint(masks) != fmt.Sprint(want) {
		t.Fatalf("masks = %v want %v", masks, want)
	}
	// Full matches lead.
	full, _, _ := x.SearchTerms("rollout collector", 0)
	if len(full) != 4 || full[len(full)-1].Key != "one" || full[0].Terms != 0b11 {
		t.Fatalf("full matches first: %+v", full)
	}
}

// Typing a query one character at a time, with the narrowing cache in play
// at every step, answers each prefix exactly as a fresh index does.
func TestTypingAQueryMatchesAskingItFresh(t *testing.T) {
	typed, targets := termFixture(t)
	for _, query := range []string{
		`rollout collector`,
		`"collector rollout" is`,
		`coll*tor "roll`,
		`collector -x`,
	} {
		for i := 1; i <= len(query); i++ {
			prefix := query[:i]
			fresh := openTest(t, Options{})
			refreshAll(t, fresh, targets)
			got, gotOK, _ := typed.SearchTerms(prefix, 0)
			want, wantOK, _ := fresh.SearchTerms(prefix, 0)
			if gotOK != wantOK || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%q: typed %v %+v, fresh %v %+v", prefix, gotOK, got, wantOK, want)
			}
		}
		// Backspacing is not a narrowing and widens again.
		for i := len(query) - 1; i >= 1; i-- {
			prefix := query[:i]
			fresh := openTest(t, Options{})
			refreshAll(t, fresh, targets)
			got, _, _ := typed.SearchTerms(prefix, 0)
			want, _, _ := fresh.SearchTerms(prefix, 0)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("backspace %q: typed %+v, fresh %+v", prefix, got, want)
			}
		}
	}
}

// Within the history, a session holding the words as a phrase outranks one
// holding them in one turn, which outranks one holding them in different
// turns, however much more often the scattered one says them; and a word the
// session repeats endlessly does not outweigh the rarer word beside it.
func TestMultiWordRankingPrefersCloseTermsAndBalancedCounts(t *testing.T) {
	x := openTest(t, Options{})
	dir := t.TempDir()
	var targets []Target
	write := func(name string, lines ...string) {
		path := filepath.Join(dir, name+".jsonl")
		writeLines(t, path, lines...)
		targets = append(targets, Target{Key: name, Tool: ToolClaude, Path: path})
	}
	var scattered []string
	for i := 0; i < 10; i++ {
		scattered = append(scattered, userLine("the zebra"), userLine("a quagga"))
	}
	write("scattered", scattered...)
	write("sameturn", userLine("quagga herds graze beside the zebra"))
	// One turn, two paragraphs: the second is a continuation line, and still
	// the same turn.
	write("paragraphs", userLine("quagga herds graze\n\nand later, the zebra"))
	write("phrase", userLine("old note: zebra-quagga hybrid"))
	refreshAll(t, x, targets)
	var order []string
	for _, h := range ranked(t, x, "quagga zebra") {
		order = append(order, h.Key)
	}
	// paragraphs and sameturn tie, and a tie falls to the key.
	if fmt.Sprint(order) != "[phrase paragraphs sameturn scattered]" {
		t.Fatalf("proximity rank = %v", order)
	}

	x = openTest(t, Options{})
	dir = t.TempDir()
	targets = nil
	noisy := []string{userLine("one canary mention")}
	for i := 0; i < 20; i++ {
		noisy = append(noisy, userLine("deploy log line"))
	}
	write("noisy", noisy...)
	write("balanced", userLine("canary went fine"), userLine("deploy again"), userLine("canary rollback"), userLine("canary again"))
	refreshAll(t, x, targets)
	order = nil
	for _, h := range ranked(t, x, "deploy canary") {
		order = append(order, h.Key)
	}
	// Neither holds the two in one turn. Summed raw, noisy's twenty recent
	// deploys would win; balanced holds the rarer word three times to
	// noisy's once, and wins.
	if fmt.Sprint(order) != "[balanced noisy]" {
		t.Fatalf("common-word rank = %v", order)
	}
}

// A one-word query scores exactly as before: its Score is the plain sum of
// occurrence weights.
func TestOneWordScoreIsUnchanged(t *testing.T) {
	x, _ := termFixture(t)
	for _, h := range ranked(t, x, "collector") {
		s := x.sessions[h.Key]
		var at []int
		for from := 0; ; {
			i := strings.Index(string(s.text[from:]), "collector")
			if i < 0 {
				break
			}
			at = append(at, from+i)
			from += i + 1
		}
		if want := s.termScore(at); h.Score != want || h.Count != len(at) {
			t.Errorf("%s: score %v count %d, want %v %d", h.Key, h.Score, h.Count, want, len(at))
		}
	}
}
