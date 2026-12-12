package ui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
)

func ctrlN() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl} }

// ctrlJ is new_session's default, the quick key. A terminal without the kitty
// keyboard protocol sends it as a bare line feed, which reads as ctrl+j.
func ctrlJ() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl} }

// formKey is new_session_form's default, the key a box hands to the list.
func formKey() tea.KeyPressMsg { return key("ctrl+alt+n") }

func TestCtrlNOpensTheFormFromABoxOverTheList(t *testing.T) {
	for name, open := range map[string]func(*Model){
		"settings":      (*Model).openSettings,
		"help":          (*Model).openHelp,
		"quick actions": (*Model).openQuickActions,
	} {
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			open(m)
			m.handleKey(formKey())
			if m.mode != modeForm {
				t.Fatalf("ctrl+alt+n from %s left mode %v, want the new-session form (error %q)", name, m.mode, m.errBar.text)
			}
		})
	}
}

func TestCtrlNInAFocusedSessionOpensTheCLIBox(t *testing.T) {
	m := enterDrain(t, drainFleet(t))
	m.newSessionAgent = newSessionAgentAsk
	m.handleKey(ctrlN())
	if m.mode != modeAgentPick {
		t.Fatalf("ctrl+n in a focused session left mode %v, want the CLI box (error %q)", m.mode, m.errBar.text)
	}
}

// ctrl+n is new_session_pick: it asks which agent whatever new_session_agent
// says, on the list and from inside a focused session, and starts nothing on
// its own. ctrl+j is the key that follows the setting.
func TestCtrlNOpensTheBoxWhateverTheSettingSays(t *testing.T) {
	for _, screen := range []string{"list", "focus"} {
		for _, agent := range newSessionAgentModes {
			t.Run(screen+"/"+agent, func(t *testing.T) {
				m := buildModel(t)
				if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
					t.Fatal(err)
				}
				// A chooser that would answer at once, so auto has every
				// chance to start something instead of asking.
				useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
				if screen == "focus" {
					createSession(t, m, "in-here", t.TempDir(), "")
					if _, cmd := m.focusSelected(); m.mode != modeFocus {
						t.Fatalf("setup: mode %v, want focus", m.mode)
					} else if cmd != nil {
						m.applyCmd(t, cmd)
					}
				}
				before := len(m.sessions)
				m.newSessionAgent = agent

				_, cmd := m.handleKey(ctrlN())

				if m.mode != modeAgentPick {
					t.Fatalf("ctrl+n with new_session_agent=%s on the %s left mode %v, want the CLI box (error %q)", agent, screen, m.mode, m.errBar.text)
				}
				if m.autoRouting {
					t.Fatal("ctrl+n asked the chooser to start a CLI instead of asking the operator")
				}
				if cmd != nil {
					m.applyCmd(t, cmd)
				}
				if len(m.sessions) != before {
					t.Fatalf("ctrl+n started %d sessions, want none until the box is answered", len(m.sessions)-before)
				}
			})
		}
	}
}

func TestCtrlNIsBoundWhileTheKeyMapWaitsForAKey(t *testing.T) {
	m := buildModel(t)
	m.openHelp()
	m.help.capturing = true
	m.handleKey(formKey())
	if m.mode != modeHelp {
		t.Fatalf("ctrl+alt+n during a rebind left mode %v, want the key map still waiting", m.mode)
	}
}

func TestQuickNewSessionMoreOptionsKeepsTheSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     tea.KeyPressMsg
		rebound bool
	}{
		{name: "default", key: formKey()},
		{name: "rebound", key: key("ctrl+alt+b"), rebound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			dir := filepath.Join(t.TempDir(), "project")
			groupAt(t, m, "project", dir)
			groupAt(t, m, "other", filepath.Join(t.TempDir(), "other"))
			m.selectGroupRow(t, "project")
			if tc.rebound {
				writeKeys(t, m, "[list]\nnew_session_form = [\"ctrl+alt+b\"]\n")
				if len(m.keyProblems) != 0 {
					t.Fatalf("rebinding more options: %v", m.keyProblems)
				}
			}
			pressKey(t, m, pickKey())
			typeInto(t, m, "ready-tool")
			view := ansi.Strip(m.viewAgentPick())
			for _, hint := range []string{"↵ start", m.fullCap(keymap.ContextList, keymap.NewSessionForm) + " more options"} {
				if !strings.Contains(view, hint) {
					t.Fatalf("quick picker is missing %q:\n%s", hint, view)
				}
			}
			pressKey(t, m, tc.key)
			if m.mode != modeForm || m.selectedToolName() != "ready-tool" || m.selectedGroupPath() != "project" || m.form.dir.Value() != dir {
				t.Fatalf("more options: mode=%v tool=%q group=%q dir=%q", m.mode, m.selectedToolName(), m.selectedGroupPath(), m.form.dir.Value())
			}
			if len(m.sessionRows()) != 0 {
				t.Fatal("opening more options launched a session")
			}
			if !strings.Contains(ansi.Strip(m.viewForm()), "F2 worktrees") {
				t.Fatal("worktree picker hint is missing from the full form")
			}
		})
	}
}

// A board with a worker to launch on sends its new-session keys to the form,
// whose destination row is where a worker is picked. The always-ask key asks a
// different question -- which agent -- and that is the box, so it still opens
// the box; its more options key reaches the form for the launch that wants a
// destination.
func TestTheAlwaysAskKeyOpensTheBoxOnABoardWithAWorker(t *testing.T) {
	m := buildModel(t)
	m.cfg.Hosts = map[string]config.Host{"devbox": {SSH: "devbox", LaunchTokenFile: "devbox.token"}}
	if len(m.launchHostNames()) == 0 {
		t.Fatal("the fixture worker did not register as a launch host")
	}

	m.handleKey(ctrlN())

	if m.mode != modeAgentPick {
		t.Fatalf("ctrl+n left mode %v, want the CLI box (error %q)", m.mode, m.errBar.text)
	}

	// The quick key keeps the form, which is the card with the destination
	// row on it.
	other := buildModel(t)
	other.cfg.Hosts = m.cfg.Hosts
	other.handleKey(ctrlJ())
	if other.mode != modeForm {
		t.Fatalf("ctrl+j left mode %v, want the form with its destination row", other.mode)
	}
}
