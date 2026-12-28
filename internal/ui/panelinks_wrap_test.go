package ui

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/worklink"
)

// The rows below are Claude Code's own wrapping, captured from narrow panes with the trailing
// blank rows dropped. A question, a message and the echoed prompt wrap by word and break only a
// word longer than the line; an option's label and description wrap by character.

var linkedText = regexp.MustCompile("\x1b]8;;([^\x1b]*)\x1b\\\\([^\x1b]*)\x1b]8;;\x1b\\\\")

// linksIn is every link drawn in rows, as "text -> address".
func linksIn(rows []string) []string {
	var out []string
	for _, row := range rows {
		for _, m := range linkedText.FindAllStringSubmatch(row, -1) {
			out = append(out, m[2]+" -> "+m[1])
		}
	}
	return out
}

const (
	widgetsIssue = "https://github.com/example-org/widgets/issues/"
)

// At 28 columns a question breaks "example-org/widgets#5198" inside its name and
// "example-organization-xy/widgets#43" one letter before its slash, and a description breaks
// after a slash. No half may link, and "y/widgets#43" must not teach widgets an owner.
func TestLinkPaneRowsKeepsHalvesOfABrokenWordPlain(t *testing.T) {
	rows := []string{
		"  Ask · Test",
		"",
		"  │ Merge example-org/widg",
		"  │ ets#5198 and",
		"  │ example-organization-x",
		"  │ y/widgets#43, then",
		"  │ widgets#7?",
		"  ❯ 1. Merge",
		"       Closes example-org/",
		"       widgets#5198",
		"    2. Skip",
		"       Leave it",
		"    3. Type something else",
	}
	if got := linksIn(linkPaneRows(rows, 28, worklink.Context{})); got != nil {
		t.Fatalf("linked %q", got)
	}

	// "y/widgets#43" is the tail of an owner nobody can read, and whole it names another owner
	// than the checkout's, so even the checkout cannot settle widgets#7.
	ctx := worklink.Context{Names: map[string]string{"widgets": "example-org/widgets"}}
	if got := linksIn(linkPaneRows(rows, 28, ctx)); got != nil {
		t.Fatalf("linked %q beside a cut owner", got)
	}

	// Any owner a seam cuts through is one nobody can read whole: the seam may join one word or
	// part two. So each cut widgets reference, "example-org/widg|ets#5198" too, keeps widgets#7
	// plain. With the cut words naming another repository, the reference that starts a row after
	// an ordinary word wrap links; the halves of the broken word still do not.
	rows = slices.Concat(rows[:2], []string{"  │ Merge example-org/gadg", "  │ ets#5198 and", "  │ and then"}, rows[6:8], rows[10:])
	got := linksIn(linkPaneRows(rows, 28, ctx))
	want := []string{"widgets#7 -> " + widgetsIssue + "7"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// At 30 columns the message and the question wrap whole references by word, so every one links,
// the ones that start a row included. The description wraps the same sentence by character, so
// every reference in it that touches a row's end or start is plain, "org/widgets#43" among them.
func TestLinkPaneRowsLinksWordWrappedReferencesAndNotCharacterWrappedHalves(t *testing.T) {
	message := []string{
		"● a example-org/widgets#43 bb",
		"  example-org/widgets#43 ccc",
		"  example-org/widgets#43 dddd",
		"  example-org/widgets#43 eeeee",
		"  example-org/widgets#43",
		"  ffffff",
		"  example-org/widgets#43 g",
		"  example-org/widgets#43",
	}
	if got := linksIn(linkPaneRows(message, 30, worklink.Context{})); len(got) != 7 {
		t.Fatalf("message: %d links, want 7: %q", len(got), got)
	}

	dialog := []string{
		"  Ask · Test",
		"",
		"  │ a example-org/widgets#43",
		"  │ bb",
		"  │ example-org/widgets#43",
		"  │ ccc",
		"  │ example-org/widgets#43",
		"  │ dddd",
		"  │ example-org/widgets#43",
		"  │ eeeee",
		"  │ example-org/widgets#43",
		"  │ ffffff",
		"  │ example-org/widgets#43 g",
		"  │ example-org/widgets#43",
		"  ❯ 1. Merge",
		"       a example-org/widgets",
		"       #43 bb example-org/wi",
		"       dgets#43 ccc example-",
		"       org/widgets#43 dddd e",
		"       xample-org/widgets#43",
		"       eeeee example-org/wi",
		"       dgets#43 ffffff examp",
		"       le-org/widgets#43 g e",
		"       xample-org/widgets#43",
		"    2. Skip",
		"       Leave it",
		"    3. Type something else",
	}
	got := linksIn(linkPaneRows(dialog, 30, worklink.Context{Repo: "example-org/widgets"}))
	if len(got) != 7 {
		t.Fatalf("dialog: %d links, want the question's 7: %q", len(got), got)
	}
	for _, link := range got {
		if !strings.HasPrefix(link, "example-org/widgets#43 -> ") {
			t.Errorf("a half of a broken word linked: %q", link)
		}
	}
}

// At 34 columns a message breaks the long repository name mid-word and a description breaks it
// before its hyphens; the short references that follow on whole rows still link.
func TestLinkPaneRowsAtThirtyFourColumns(t *testing.T) {
	rows := []string{
		"● Merge example-org/a-very-long-re",
		"  pository-name-for-wrapping#43",
		"  then example-org/widgets#5198",
		"  then widgets#5198 and #519898",
		"  now.",
		"",
		"  │ Merge",
		"  │ example-org/a-very-long-repo",
		"  │ sitory-name-for-wrapping#43",
		"  │ and",
		"  │ example-org/widgets#5198,",
		"  │ then widgets#5198 and",
		"  │ #519898?",
		"  ❯ 1. Merge widgets#5198",
		"       Closes example-org/a-very",
		"       -long-repository-name-for",
		"       -wrapping#43",
	}
	ctx := worklink.Context{
		Repo:  "example-org/widgets",
		Names: map[string]string{"pository-name-for-wrapping": "example-org/elsewhere", "sitory-name-for-wrapping": "example-org/elsewhere"},
	}
	got := linksIn(linkPaneRows(rows, 34, ctx))
	want := []string{
		"example-org/widgets#5198 -> " + widgetsIssue + "5198",
		"widgets#5198 -> " + widgetsIssue + "5198",
		"#519898 -> " + widgetsIssue + "519898",
		"example-org/widgets#5198 -> " + widgetsIssue + "5198",
		"widgets#5198 -> " + widgetsIssue + "5198",
		"#519898 -> " + widgetsIssue + "519898",
		"widgets#5198 -> " + widgetsIssue + "5198",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// A word wrapper that breaks "widgets#5198" inside its number leaves "widgets#51" ending one row
// and "98" starting the next; a character wrapper does the same to a short "widgets#77". Neither
// half links, and a split "repo#N" does not either.
func TestLinkPaneRowsKeepsASplitNumberPlain(t *testing.T) {
	ctx := worklink.Context{Repo: "example-org/widgets", Names: map[string]string{"widgets": "example-org/widgets"}}
	for name, rows := range map[string][]string{
		"word wrapped": {
			"  │ example-org/widgets#51",
			"  │ 98 then",
		},
		"character wrapped": {
			"       Merge it now widgets#7",
			"       7 then the rest of it.",
			"       goes here",
		},
		"hyphen break before a known name": {
			"       Merge it now my-",
			"       widgets#77 then the rest",
			"       of it",
		},
		"split before the number sign": {
			"       Merge it now, so widgets",
			"       #77 then the rest of it",
			"       goes here",
		},
	} {
		if got := linksIn(linkPaneRows(rows, 40, ctx)); got != nil {
			t.Errorf("%s: linked %q", name, got)
		}
	}
}
