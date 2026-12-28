package adopt

import "testing"

// Outside tmux and with no UTF-8 locale, tmux prints a tab in a read as "_",
// and the scan, which splits its listing on tabs, found no pane at all.
func TestPanesAreFoundWithNoUTF8Locale(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")
	t.Setenv("LANG", "C")
	socket := paneServer(t, t.TempDir(), "cat")
	panes := Panes(socket)
	if len(panes) != 1 || panes[0].Session != "work" {
		t.Fatalf("Panes = %+v, want the one pane in session work", panes)
	}
}
