package ui

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/worklink"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

// A question dialog's title, option labels and descriptions link a short name the catalog alone
// knows, and leave plain one the catalog holds for two owners.
func TestLinkPaneRowsLinksCatalogNamesInADialog(t *testing.T) {
	dialog := []string{
		"  Ask · Merge gizmos#7?",
		"",
		"  │ gizmos#7 is green; sprockets#2 waits on it",
		"  ❯ 1. Merge gizmos#7",
		"       Squash gizmos#7 into main",
		"    2. Review sprockets#2 first",
		"       Leave gizmos#7 open",
	}
	ctx := worklink.Context{Known: map[string][]string{
		"gizmos":    {"example-org/gizmos"},
		"sprockets": {"example-org/sprockets", "other-org/sprockets"},
	}}
	got := linksIn(linkPaneRows(dialog, 60, ctx))
	if len(got) != 5 {
		t.Fatalf("%d links, want gizmos#7 in the title, body, label and both descriptions: %q", len(got), got)
	}
	for _, link := range got {
		if link != "gizmos#7 -> https://github.com/example-org/gizmos/issues/7" {
			t.Errorf("unexpected link %q", link)
		}
	}
}

// The dump carries the reference counts and the catalog's health, and nothing a session wrote.
func TestDumpCarriesWorkReferenceCounts(t *testing.T) {
	m := dispatchModel()
	m.work = worktracker.New(nil, nil, nil)
	m.work.Discover(worktracker.Session{ID: "gi_1", Text: "example-org/widgets#1 widgets#2 gizmos#3"})
	out := m.dumpState()
	at := strings.Index(out, "== work references")
	if at < 0 {
		t.Fatalf("no work references section:\n%s", out)
	}
	section := out[at:]
	for _, want := range []string{"references=3 sessions=1", "outcome: linked=2 ambiguous=0 unknown=1", "catalog: off"} {
		if !strings.Contains(section, want) {
			t.Errorf("section lacks %q:\n%s", want, section)
		}
	}
	for _, leak := range []string{"example-org", "widgets", "gizmos"} {
		if strings.Contains(section, leak) {
			t.Errorf("section names %q:\n%s", leak, section)
		}
	}
}
