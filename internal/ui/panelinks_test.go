package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worklink"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

func link(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }

const widgets43 = "https://github.com/example-org/widgets/issues/43"

func TestLinkPaneRowsWrapsReferencesWithoutMovingCells(t *testing.T) {
	rows := []string{
		"  Merge example-org/widgets#43 and widgets#74?",
		"\x1b[1m❯ 1. widgets#43\x1b[0m  merge it",
		"plain row with no reference",
	}
	got := linkPaneRows(rows, 80, worklink.Context{})
	want := []string{
		"  Merge " + link(widgets43, "example-org/widgets#43") + " and " + link("https://github.com/example-org/widgets/issues/74", "widgets#74") + "?",
		"\x1b[1m❯ 1. " + link(widgets43, "widgets#43") + "\x1b[0m  merge it",
		"plain row with no reference",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d:\n got %q\nwant %q", i, got[i], want[i])
		}
		if textfmt.Width(got[i]) != textfmt.Width(rows[i]) || ansi.Strip(got[i]) != ansi.Strip(rows[i]) {
			t.Errorf("row %d changed its cells", i)
		}
	}
}

func TestLinkPaneRowsKeepsColourInsideTheReference(t *testing.T) {
	row := "see \x1b[36mexample-org/\x1b[1mwidgets#43\x1b[0m now"
	got := linkPaneRows([]string{row}, 80, worklink.Context{})[0]
	want := "see \x1b[36m" + link(widgets43, "example-org/\x1b[1mwidgets#43") + "\x1b[0m now"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestLinkPaneRowsFollowsAReferenceTheWidthWrapped(t *testing.T) {
	// The pane is 20 cells wide and wrapped "example-org/widgets#43" after "example-or".
	rows := []string{"merge it  example-or", "g/widgets#43 now"}
	got := linkPaneRows(rows, 20, worklink.Context{})
	if got[0] != "merge it  "+link(widgets43, "example-or") {
		t.Errorf("first half: %q", got[0])
	}
	if got[1] != link(widgets43, "g/widgets#43")+" now" {
		t.Errorf("second half: %q", got[1])
	}

	// A row that ends short of the width ended a line, so nothing joins it to the next.
	short := linkPaneRows([]string{"merge it example-org/", "widgets#43"}, 30, worklink.Context{})
	if strings.Contains(short[0], "\x1b]8;") || strings.Contains(short[1], "\x1b]8;") {
		t.Errorf("joined rows the program ended: %q", short)
	}
}

func TestLinkPaneRowsLeavesTheProgramsOwnLinksAlone(t *testing.T) {
	own := link("https://example.com/elsewhere", "widgets#43")
	rows := []string{"example-org/widgets#1 and " + own}
	got := linkPaneRows(rows, 80, worklink.Context{})[0]
	if strings.Count(got, "\x1b]8;;https://") != 2 || !strings.HasSuffix(got, own) {
		t.Fatalf("got %q", got)
	}
}

func TestLinkPaneRowsLeavesUnplacedReferencesPlain(t *testing.T) {
	rows := []string{"#12 and widgets#3 and color #fff and https://example.com/a#4"}
	if got := linkPaneRows(rows, 80, worklink.Context{}); got[0] != rows[0] {
		t.Fatalf("got %q", got[0])
	}
}

func TestPreviewLineClosesALinkTheTruncationCut(t *testing.T) {
	row := "ab " + link(widgets43, "example-org/widgets#43")
	got := previewLine(row, 8)
	if !strings.HasSuffix(got, "\x1b]8;;\x1b\\") {
		t.Fatalf("an open link reaches past the column: %q", got)
	}
	if textfmt.Width(got) != 8 {
		t.Fatalf("width %d, want 8", textfmt.Width(got))
	}
}

// The preview and a focused session draw the same capture through previewLines, and the
// session's checkout names the repository a short reference means.
func TestPreviewLinksReferencesFromTheSessionsCheckout(t *testing.T) {
	m := &Model{
		width: 100, height: 30, collapsed: map[string]bool{},
		work: worktracker.New(fakeGit{remote: "https://github.com/example-org/widgets.git"},
			fakePRs{health: forge.Health{OK: true}}, fakeTickets{health: forge.Health{OK: true}}),
		sessions: []store.Session{{
			ID: "s1", Name: "work", Tool: "claude", Status: status.Waiting,
			Cwd: "/repo", CreatedAt: time.Now().Add(-time.Minute),
		}},
	}
	m.rebuildRows()
	m.runWork(t)
	m.preview = "Merge widgets#43 and #44?\n"
	var found []string
	for _, line := range m.previewLines(60, 10, "") {
		if strings.Contains(line.text, "\x1b]8;;") {
			found = append(found, line.text)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one linked row, got %q", found)
	}
	for _, want := range []string{link(widgets43, "widgets#43"), link("https://github.com/example-org/widgets/issues/44", "#44")} {
		if !strings.Contains(found[0], want) {
			t.Errorf("row %q lacks %q", found[0], want)
		}
	}
}

// A busy pane changes every capture, so the memo misses and every row is read again. This is the
// cost of that pass over a full screen with references on it.
func BenchmarkLinkPaneRows(b *testing.B) {
	rows := make([]string, 60)
	for i := range rows {
		rows[i] = "\x1b[38;5;231m  │ some agent output that runs most of the way across the pane\x1b[39m"
		if i%10 == 0 {
			rows[i] = "  │ merge \x1b[1mexample-org/widgets#43\x1b[0m and widgets#74 before #12 lands"
		}
	}
	ctx := worklink.Context{Repo: "example-org/widgets"}
	b.ReportAllocs()
	for b.Loop() {
		linkPaneRows(rows, 140, ctx)
	}
}

// A string escape hides what it holds until its terminator, and an escape with intermediate
// bytes runs to its final byte, so neither's contents are text to link; cutting a link into one
// would end it early and show what it hid.
func TestLinkPaneRowsReadsEscapesWhole(t *testing.T) {
	ctx := worklink.Context{Repo: "example-org/widgets"}
	for _, tc := range []struct{ row, want string }{
		{"\x1bX#1\x1b\\ #2", "#2"},
		{"\x1bP#1\x1b\\ #2", "#2"},
		{"\x1b_#1\x1b\\ #2", "#2"},
		{"\x1b #1 #2", "#2"},
		{"\x1b(B#3", "#3"},
	} {
		got := linksIn(linkPaneRows([]string{tc.row}, 80, ctx))
		if len(got) != 1 || !strings.HasPrefix(got[0], tc.want+" -> ") {
			t.Errorf("%q: got %q, want only %s", tc.row, got, tc.want)
		}
	}
}
