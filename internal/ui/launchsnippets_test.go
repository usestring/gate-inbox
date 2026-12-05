package ui

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
)

func TestLaunchSnippetDeliversOnlyToANewSessionAndClosesMenu(t *testing.T) {
	for _, place := range []string{"list", "focus", "empty"} {
		t.Run(place, func(t *testing.T) {
			m := buildModel(t)
			if place != "empty" {
				createSession(t, m, "existing", t.TempDir(), "")
				m.selectSessionRow(t, "existing")
			}
			if place == "focus" {
				m.enterFocusOn(t, "existing")
			}
			prompt := "Review the working tree\nKeep the report concise"
			raw := `[{"key":"y","text":"Review the working tree\nKeep the report concise"}]`
			if err := os.WriteFile(snippets.LaunchPath(m.configDir()), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			m.snips = snippets.Set{Snippets: []snippets.Snippet{{Key: "y", Text: "yes"}}}
			before := len(m.sessions)
			press := func(msg tea.KeyPressMsg) {
				t.Helper()
				updated, _ := m.handleKey(msg)
				m = updated.(*Model)
			}
			press(menuTrigger())
			press(menuTrigger())
			if !m.quick.active || !m.quick.launch {
				t.Fatal("two leaders did not open launch snippets")
			}
			press(letter('y'))
			if m.quick.active || m.quick.launch {
				t.Fatal("a launch left the hotkey menu open")
			}
			if len(m.sessions) != before+1 {
				t.Fatalf("launch made %d sessions, want one: %s", len(m.sessions)-before, m.errBar.text)
			}
			sess, ok := m.selected()
			if !ok || sess.Name == "existing" || m.mode != modeFocus || !strings.Contains(sess.LaunchPrompt, prompt) {
				t.Fatalf("new pane did not receive the complete launch prompt: %+v, %s", sess, m.errBar.text)
			}
			if len(m.landings) != 0 {
				t.Fatal("a launch sent a snippet into an existing session")
			}
		})
	}
}

func TestLaunchMenuHonorsReboundLeader(t *testing.T) {
	m := buildModel(t)
	bindTestKey(t, m, keymap.QuickInput, "ctrl+g")
	for _, msg := range []tea.KeyPressMsg{key("ctrl+g"), key("ctrl+g"), key("ctrl+g")} {
		updated, _ := m.handleKey(msg)
		m = updated.(*Model)
	}
	if !m.quick.active || m.quick.launch {
		t.Fatal("the rebound leader did not return to ordinary snippets")
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.quick.active {
		t.Fatal("esc did not close the snippet menu")
	}
}

// writeLaunchSnippets replaces the model's launch file and reloads it, the
// same way writeSnippets does for the send menu's.
func writeLaunchSnippets(t testing.TB, m *Model, snips []snippets.Snippet) {
	t.Helper()
	encoded, err := json.MarshalIndent(snips, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snippets.LaunchPath(m.configDir()), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	m.loadLaunchSnippets()
	if len(m.launchSnips.Snippets) != len(snips) {
		t.Fatalf("loaded %d of %d launch snippets: %v", len(m.launchSnips.Snippets), len(snips), m.launchSnips.Problems)
	}
}

// The two menus are one glance apart over a focused session: the send menu
// holds the keys back and is banded red, the launch menu starts a session and
// is banded green. They never share a colour, which is the whole of what the
// banner has to say.
func TestTheLaunchMenuIsBandedGreenNotRed(t *testing.T) {
	m := buildModel(t)
	writeSnippets(t, m, []snippets.Snippet{{Key: "d", Text: "ship it now"}})
	writeLaunchSnippets(t, m, []snippets.Snippet{{Key: "1", Text: "clear disk space"}})
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	m.rebuildRows()
	m.enterFocusOn(t, "ask")

	band := func() (title, fill string) {
		t.Helper()
		for _, row := range m.contentLines(80, 20) {
			if row.bg != "" {
				return ansi.Strip(row.text), row.bg
			}
		}
		t.Fatal("the dock drew no band")
		return "", ""
	}
	leader := func() {
		t.Helper()
		updated, _ := m.handleFocusKey(menuTrigger())
		m = updated.(*Model)
	}

	leader()
	title, sendFill := band()
	if !strings.Contains(title, "HOTKEY MENU OPEN") {
		t.Fatalf("send menu banner = %q", title)
	}
	if sendFill != current.Errored {
		t.Fatalf("send menu band = %q, want the error red %q", sendFill, current.Errored)
	}

	leader()
	title, launchFill := band()
	if !strings.Contains(title, "LAUNCH SNIPPETS") {
		t.Fatalf("launch menu banner = %q", title)
	}
	if launchFill != current.Success {
		t.Fatalf("launch menu band = %q, want the success green %q", launchFill, current.Success)
	}
	if launchFill == sendFill {
		t.Fatal("the two menus share a band colour")
	}
}

// On the list the dock carries no band, so the launch menu is told apart by
// its keys, which render in the same green.
func TestTheListDockTintsLaunchKeysGreen(t *testing.T) {
	m := buildModel(t)
	writeSnippets(t, m, []snippets.Snippet{{Key: "d", Text: "ship it now"}})
	writeLaunchSnippets(t, m, []snippets.Snippet{{Key: "1", Text: "clear disk space"}})
	createSession(t, m, "ask", t.TempDir(), "")
	m.selectSessionRow(t, "ask")

	menued := func(leaders int, text string) string {
		t.Helper()
		updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
		m = updated.(*Model)
		for range leaders {
			updated, _ = m.handleKey(menuTrigger())
			m = updated.(*Model)
		}
		for _, row := range m.contentLines(80, 20) {
			if strings.Contains(ansi.Strip(row.text), text) {
				return row.text
			}
		}
		t.Fatalf("%q was not drawn", text)
		return ""
	}

	if line := menued(1, "ship it now"); strings.Contains(line, fgSeq(current.Success)) {
		t.Fatalf("send key row = %q, want the list's own ink rather than the success green", ansi.Strip(line))
	}
	if line := menued(2, "clear disk space"); !strings.Contains(line, fgSeq(current.Success)) {
		t.Fatalf("launch key row = %q, want it in the success green %q", ansi.Strip(line), current.Success)
	}
}
