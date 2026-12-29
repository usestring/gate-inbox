package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// termsModel is a board whose sessions hold different words in their name,
// title, pane and transcript, for queries whose terms come from more than
// one of them.
func termsModel(t *testing.T) *Model {
	t.Helper()
	m := &Model{width: 120, height: 30, collapsed: map[string]bool{}}
	m.sessions = []store.Session{
		{ID: "1", Name: "billing-api", Tool: "claude", Status: status.Idle},
		{ID: "2", Name: "web-ui", Tool: "claude", Status: status.Idle},
		{ID: "3", Name: "quiet", Tool: "claude", Status: status.Idle},
		{ID: "4", Name: "collector-staging", Tool: "claude", Status: status.Idle},
	}
	m.titles = map[string]string{"1": "Rotate the signing key"}
	m.searchText = map[string]string{"1": "warning: proxy timeout", "2": "proxy healthy"}

	dir := t.TempDir()
	var targets []search.Target
	for key, said := range map[string]string{
		"1": "we moved the collector to staging",
		"3": "the collector rollout to staging went fine",
	} {
		path := filepath.Join(dir, key+".jsonl")
		line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": said}})
		if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, search.Target{Key: key, Tool: search.ToolClaude, Path: path, AgentID: key})
	}
	index := search.New(search.Options{})
	t.Cleanup(func() { index.Close() })
	for {
		p, err := index.Refresh(targets, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if p.Done {
			break
		}
	}
	m.history = index
	m.rebuildRows()
	return m
}

func termsQuery(t *testing.T, m *Model, query string) []string {
	t.Helper()
	runHistoryQuery(t, m, query)
	return sessionNames(m)
}

// Each term may be found in a different place: the name, the title, the
// pane or the transcript, in any order. The badge names the furthest place
// the row needed.
func TestSearchTermsMayComeFromDifferentPlaces(t *testing.T) {
	m := termsModel(t)
	for _, c := range []struct {
		query string
		want  []string
		badge string
	}{
		{"staging billing", []string{"billing-api"}, "≡hist"},         // name + transcript
		{"proxy signing", []string{"billing-api"}, "≡pane"},           // title + pane
		{"signing proxy collector", []string{"billing-api"}, "≡hist"}, // title + pane + transcript
		{"key rotate", []string{"billing-api"}, ""},                   // the title, reversed
		{"rollout staging", []string{"quiet"}, ""},
		{"proxy staging absent", nil, ""},
	} {
		got := termsQuery(t, m, c.query)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%q: rows %v want %v", c.query, got, c.want)
			continue
		}
		if !slices.Contains(got, "billing-api") {
			continue
		}
		rows := railTextAt(m, 70)
		row := rows[lineWith(t, rows, "billing-api")]
		if c.badge == "" && strings.Contains(row, "≡") || c.badge != "" && !strings.Contains(row, c.badge) {
			t.Errorf("%q: billing-api row %q, want badge %q", c.query, row, c.badge)
		}
	}
}

// Quotes keep an exact phrase, an unclosed quote is the phrase being typed,
// and a field holding only a quote asks nothing and keeps every row.
func TestSearchQuotesKeepAPhrase(t *testing.T) {
	m := termsModel(t)
	all := termsQuery(t, m, "")
	for query, want := range map[string][]string{
		`"rotate the signing"`:           {"billing-api"},
		`"signing rotate"`:               nil,
		`"rotate th`:                     {"billing-api"},
		`"`:                              all,
		`"" `:                            all,
		`*`:                              all,
		`"collector rollout"`:            {"quiet"},
		`"collector to staging" "rotate`: {"billing-api"},
	} {
		if got := termsQuery(t, m, query); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: rows %v want %v", query, got, want)
		}
	}
}

// A short term beside a longer one still has to match; a lone short query
// matches the row's own fields and pane as it always did.
func TestSearchShortTermsInAMultiWordQuery(t *testing.T) {
	m := termsModel(t)
	for query, want := range map[string][]string{
		"ui proxy":     {"web-ui"},                                    // short name word, pane word
		"qz proxy":     nil,                                           // the short term is not dropped
		"to collector": {"collector-staging", "billing-api", "quiet"}, // "to" in name (fuzzy) or transcript
		"ui":           {"web-ui", "quiet"},                           // fuzzy as before: q-u-i-et
		"web":          {"web-ui"},
	} {
		if got := termsQuery(t, m, query); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: rows %v want %v", query, got, want)
		}
	}
}

// The title still ranks first: a row whose name holds every term comes
// before rows that needed their transcript.
func TestMultiWordRankKeepsTheTierOrder(t *testing.T) {
	m := termsModel(t)
	// billing-api and quiet each hold both words once, in one turn and not
	// as a phrase, so they tie and keep the board's order.
	if got := termsQuery(t, m, "staging collector"); fmt.Sprint(got) != "[collector-staging billing-api quiet]" &&
		fmt.Sprint(got) != "[collector-staging quiet billing-api]" {
		t.Fatalf("rows = %v", got)
	}
}

// Title-only search applies the same term rules to the name and generated
// title alone.
func TestTitleOnlySearchMatchesTermsInAnyOrder(t *testing.T) {
	m := termsModel(t)
	runHistoryQuery(t, m, "key rotate")
	m.handleSearchKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if !m.searchTitleOnly {
		t.Fatal("tab did not switch to title-only")
	}
	for query, want := range map[string][]string{
		"key rotate":        {"billing-api"},
		"billing signing":   {"billing-api"}, // name + title
		"signing proxy":     nil,             // the pane is out of scope
		"staging collector": {"collector-staging"},
		`"signing rotate"`:  nil,
	} {
		m.search = query
		m.rebuildRows()
		if got := sessionNames(m); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("title-only %q: rows %v want %v", query, got, want)
		}
	}
}

// The pane picker matches each term against the row's fields fuzzily or its
// fields and title literally, in any order.
func TestPanePickerMatchesTermsInAnyOrder(t *testing.T) {
	m := termsModel(t)
	m.openPanePicker()
	for query, want := range map[string][]string{
		"api rotate":     {"billing-api"},
		"rotate billing": {"billing-api"},
		"signing key":    {"billing-api"},
		"web rotate":     nil,
		"collector":      {"collector-staging"},
		`"billing-api"`:  {"billing-api"},
		`"web-ui" proxy`: nil,
	} {
		m.panePicker.input.SetValue(query)
		var got []string
		for _, e := range m.panePickMatches() {
			got = append(got, e.sess.Name)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("picker %q: %v want %v", query, got, want)
		}
	}
}

// Typing a query a character at a time lands on the same rows, in the same
// order, as typing it into a fresh board.
func TestTypingAMultiWordQueryMatchesAFreshBoard(t *testing.T) {
	typed := termsModel(t)
	for _, query := range []string{"signing proxy collector", `"collector rollout" staging`, "ui proxy"} {
		for i := 1; i <= len(query); i++ {
			prefix := query[:i]
			got := termsQuery(t, typed, prefix)
			want := termsQuery(t, termsModel(t), prefix)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%q: typed %v fresh %v", prefix, got, want)
			}
		}
	}
}
