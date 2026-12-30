package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The open search field puts its own keys on the footer, and a tap on the
// way out closes the field.
func TestSearchFooterNamesTheFieldsKeysAndTapsOut(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.width, m.height = phoneCols, phoneRows
	m.searching = true
	m.search = "al"
	m.lastFrame = m.frame()
	footer := ansi.Strip(m.viewFooter())
	for _, want := range []string{"Search", "↵ done", "esc close", "^u clear"} {
		if !strings.Contains(footer, want) {
			t.Errorf("search footer lacks %q:\n%s", want, footer)
		}
	}
	if !tapOn(t, m, "↵ done") {
		t.Fatalf("no done hint on the footer:\n%s", ansi.Strip(m.lastFrame))
	}
	if m.searching {
		t.Fatal("a tap on ↵ done left the field open")
	}
	if m.search != "al" {
		t.Fatalf("closing the field dropped the filter: %q", m.search)
	}
}
