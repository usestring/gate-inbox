package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

var errNoChoice = errors.New("nothing to choose")

// toolChooserFake answers ChooseTool with choose, and ChooseAccount with
// the CLI's own login.
type toolChooserFake struct {
	choose func(extension.ToolRequest) (string, error)
}

func (f toolChooserFake) ChooseAccount(context.Context, extension.AccountRequest) (string, error) {
	return "", nil
}

func (f toolChooserFake) ChooseTool(_ context.Context, req extension.ToolRequest) (string, error) {
	return f.choose(req)
}

func useToolChooser(t *testing.T, choose func(extension.ToolRequest) (string, error)) {
	t.Helper()
	fake := toolChooserFake{choose: choose}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
}

// chooseAutoAgent sets new_session_agent to auto as Settings would, for a
// test reading the launch's own status line without the one-time notice an
// unset choice adds to it.
func chooseAutoAgent(t *testing.T, m *Model) {
	t.Helper()
	if err := m.store.SetSetting(newSessionAgentSetting, newSessionAgentAuto); err != nil {
		t.Fatal(err)
	}
	m.newSessionAgent = newSessionAgentAuto
}

func TestAutoRouteStartsAnEnabledCLI(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the chooser")
	}
	msg := cmd()
	_, spawn := m.update(msg)
	m.applyCmd(t, spawn)
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 || rows[0].Tool != "ready-tool" {
		t.Fatalf("auto route launched %+v, want ready-tool (msg %+v, mode %v, error %q)", rows, msg, m.mode, m.errBar.text)
	}
}

func TestAutoRouteLaunchesInTheGroupSelectedWhenNWasPressed(t *testing.T) {
	m := buildModel(t)
	origin := filepath.Join(t.TempDir(), "origin-repo")
	groupAt(t, m, "origin", origin)
	groupAt(t, m, "elsewhere", filepath.Join(t.TempDir(), "elsewhere-repo"))
	m.selectGroupRow(t, "origin")
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the chooser")
	}
	m.selectGroupRow(t, "elsewhere")
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 || rows[0].Group != "origin" || rows[0].Cwd != origin {
		t.Fatalf("auto route launched %+v, want it in the origin group (error %q)", rows, m.errBar.text)
	}
}

func TestAutoRouteLaunchesFromAFocusedSession(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	m.mode = modeFocus
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the chooser from focus")
	}
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 || rows[0].Tool != "ready-tool" {
		t.Fatalf("auto route from focus launched %+v, want ready-tool (mode %v, error %q)", rows, m.mode, m.errBar.text)
	}
}

// useDefaultTool makes claude the settings default, so a fallback launch is
// told apart from ready-tool, the CLI the fake choosers pick.
func useDefaultTool(t *testing.T, m *Model, tool string) {
	t.Helper()
	if err := m.saveToolSetting(defaultToolSetting, tool); err != nil {
		t.Fatal(err)
	}
}

// onlySession is the one session a test launched, after leaving the focus the
// launch landed in.
func onlySession(t *testing.T, m *Model) store.Session {
	t.Helper()
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("launched %+v, want exactly one session (mode %v, error %q)", rows, m.mode, m.errBar.text)
	}
	return rows[0]
}

// The quick key in auto mode never opens the box, even when the chooser
// fails: the operator chose auto to stop being asked. It starts the default
// tool instead, on the list and from inside a focused session.
func TestQuickKeyInAutoLaunchesTheDefaultWhenTheChooserFails(t *testing.T) {
	for _, screen := range []string{"list", "focus"} {
		t.Run(screen, func(t *testing.T) {
			m := buildModel(t)
			groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
			useDefaultTool(t, m, "claude")
			if screen == "focus" {
				createSession(t, m, "in-here", t.TempDir(), "proj")
				if _, cmd := m.focusSelected(); m.mode != modeFocus {
					t.Fatalf("setup: mode %v, want focus", m.mode)
				} else if cmd != nil {
					m.applyCmd(t, cmd)
				}
			}
			before := len(m.sessions)
			m.newSessionAgent = newSessionAgentAuto
			useToolChooser(t, func(extension.ToolRequest) (string, error) { return "", errNoChoice })

			_, choose := m.handleKey(instantKey())
			if m.mode == modeAgentPick {
				t.Fatal("ctrl+j in auto opened the box before the chooser answered")
			}
			if choose == nil {
				t.Fatalf("ctrl+j in auto did not ask the chooser (mode %v, error %q)", m.mode, m.errBar.text)
			}
			_, launch := m.update(choose())
			if m.mode == modeAgentPick {
				t.Fatalf("a chooser error opened the box (status %q)", m.errBar.text)
			}
			if launch != nil {
				m.applyCmd(t, launch)
			}
			if want := "auto: no CLI chosen: nothing to choose; started claude"; m.errBar.text != want || !m.errBar.worked() {
				t.Fatalf("status bar = %q (worked %v), want %q", m.errBar.text, m.errBar.worked(), want)
			}
			var started []store.Session
			for _, sess := range m.sessions {
				if sess.Name != "in-here" {
					started = append(started, sess)
				}
			}
			if len(m.sessions) != before+1 || len(started) != 1 || started[0].Tool != "claude" || started[0].Group != "proj" {
				t.Fatalf("launched %+v, want one claude session in proj", started)
			}
		})
	}
}

func TestAutoRouteFallbackLaunchesInTheGroupSelectedWhenNWasPressed(t *testing.T) {
	m := buildModel(t)
	origin := filepath.Join(t.TempDir(), "origin-repo")
	groupAt(t, m, "origin", origin)
	groupAt(t, m, "elsewhere", filepath.Join(t.TempDir(), "elsewhere-repo"))
	m.selectGroupRow(t, "origin")
	useDefaultTool(t, m, "claude")
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "", errNoChoice })
	_, cmd := m.startNewSession()
	m.selectGroupRow(t, "elsewhere")
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if sess := onlySession(t, m); sess.Tool != "claude" || sess.Group != "origin" || sess.Cwd != origin {
		t.Fatalf("fallback launched %+v, want claude in the origin group", sess)
	}
}

// The chooser answered for the launch-account mode read when the key was
// pressed. A mode changed in settings meanwhile is asked about again, so the
// CLI does not start on an account the chooser was not asked about.
func TestAutoRouteAsksAgainAfterLaunchAccountsChanged(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	m.newSessionAgent = newSessionAgentAuto
	tool := m.cfg.Tools["ready-tool"]
	tool.AccountEnv = "SHARED_TOKEN"
	m.cfg.Tools["ready-tool"] = tool
	var asked []extension.ToolRequest
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		asked = append(asked, req)
		return "ready-tool", nil
	})
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the chooser")
	}
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	_, again := m.update(cmd())
	if again == nil || m.mode == modeAgentPick || len(m.sessionRows()) != 0 {
		t.Fatalf("launch-account change: asked again %v, mode %v, %d sessions; want a second question and nothing started", again != nil, m.mode, len(m.sessionRows()))
	}
	_, spawn := m.update(again())
	m.applyCmd(t, spawn)
	if len(asked) != 2 || asked[0].ChoosingAccounts || !asked[1].ChoosingAccounts {
		t.Fatalf("chooser was asked %+v, want a second time with the extension choosing accounts", asked)
	}
	if sess := onlySession(t, m); sess.Tool != "ready-tool" {
		t.Fatalf("launched %+v, want the second answer", sess)
	}
}

// A mode that changes again under the second question is not asked about a
// third time: the default tool starts, and the status bar says why.
func TestAutoRouteLaunchesTheDefaultWhenLaunchAccountsKeepChanging(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "claude")
	m.newSessionAgent = newSessionAgentAuto
	modes := []string{accounts.Extension, accounts.Own}
	calls := 0
	useToolChooser(t, func(extension.ToolRequest) (string, error) {
		if calls < len(modes) {
			if err := m.store.SetSetting(store.AccountRoutingSetting, modes[calls]); err != nil {
				t.Error(err)
			}
		}
		calls++
		return "ready-tool", nil
	})
	_, cmd := m.startNewSession()
	_, again := m.update(cmd())
	if again == nil {
		t.Fatalf("first change was not asked about again (mode %v, status %q)", m.mode, m.errBar.text)
	}
	_, third := m.update(again())
	if m.autoRouting || calls != 2 {
		t.Fatalf("second change asked the chooser %d times, routing %v; want two and no third", calls, m.autoRouting)
	}
	if third != nil {
		m.applyCmd(t, third)
	}
	if want := "auto: launch accounts changed again while the chooser answered; started claude"; m.errBar.text != want {
		t.Fatalf("status bar = %q, want %q", m.errBar.text, want)
	}
	if sess := onlySession(t, m); sess.Tool != "claude" {
		t.Fatalf("launched %+v, want the default tool", sess)
	}
}

// A group renamed or archived while the chooser answers is not recreated by
// the launch: the session starts at the top level, and the status bar says so.
func TestAutoRouteLaunchesAtTheTopLevelWhenTheGroupClosedWhileTheChooserAnswers(t *testing.T) {
	for _, change := range []struct {
		name  string
		apply func(*testing.T, *Model)
	}{
		{"renamed", func(t *testing.T, m *Model) {
			if err := m.store.RenameGroup("origin", "renamed"); err != nil {
				t.Fatal(err)
			}
			m.renameGroupLocally("origin", "renamed", m.groupPaths["origin"])
		}},
		{"archived", func(t *testing.T, m *Model) {
			if err := m.store.SetGroupArchived("origin", true); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, answer := range []struct {
			name, tool string
			err        error
			status     string
		}{
			{"chosen", "ready-tool", nil, "auto: started ready-tool at the top level, as origin closed"},
			{"none", "", errNoChoice, "auto: no CLI chosen: nothing to choose; started claude at the top level, as origin closed"},
		} {
			t.Run(change.name+"/"+answer.name, func(t *testing.T) {
				m := buildModel(t)
				groupAt(t, m, "origin", filepath.Join(t.TempDir(), "origin-repo"))
				useDefaultTool(t, m, "claude")
				chooseAutoAgent(t, m)
				useToolChooser(t, func(extension.ToolRequest) (string, error) { return answer.tool, answer.err })
				_, cmd := m.startNewSession()
				if cmd == nil {
					t.Fatal("auto route did not ask the chooser")
				}
				change.apply(t, m)
				_, spawn := m.update(cmd())
				m.applyCmd(t, spawn)
				if m.mode == modeAgentPick {
					t.Fatalf("%s group opened the box", change.name)
				}
				if m.errBar.text != answer.status {
					t.Fatalf("status bar = %q, want %q", m.errBar.text, answer.status)
				}
				want := answer.tool
				if want == "" {
					want = "claude"
				}
				if sess := onlySession(t, m); sess.Tool != want || sess.Group != "" {
					t.Fatalf("launched %+v, want %s at the top level", sess, want)
				}
				groups, err := m.store.Groups()
				if err != nil {
					t.Fatal(err)
				}
				for _, g := range groups {
					if g.Name == "origin" && !g.Archived {
						t.Fatal("the launch recreated the closed group")
					}
				}
			})
		}
	}
}

func TestAutoRouteAsksAgainWhenWorkStartsWhileTheChooserAnswers(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "claude")
	m.newSessionAgent = newSessionAgentAuto
	// The chooser takes ready-tool only while nothing is running on it.
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		if req.Active["ready-tool"] > 0 {
			return "", errNoChoice
		}
		return "ready-tool", nil
	})
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the chooser")
	}
	m.sessions = append(m.sessions, store.Session{ID: "busy", Tool: "ready-tool", Status: status.Working})
	_, again := m.update(cmd())
	if again == nil {
		t.Fatalf("new in-flight work did not ask the chooser again (mode %v, error %q)", m.mode, m.errBar.text)
	}
	_, spawn := m.update(again())
	m.applyCmd(t, spawn)
	for _, sess := range m.sessions {
		if sess.ID != "busy" && sess.Tool == "ready-tool" {
			t.Fatalf("auto route launched %+v on an answer given before the work started", sess)
		}
	}
	if want := "auto: no CLI chosen: nothing to choose; started claude"; m.mode == modeAgentPick || m.errBar.text != want {
		t.Fatalf("second answer left mode %v with status %q, want the default tool started and %q", m.mode, m.errBar.text, want)
	}
}

// A chooser that names a CLI the board cannot start -- turned off, or never
// installed -- gets the default tool started in its place.
func TestAutoRouteLaunchesTheDefaultWhenTheChosenCLIIsOff(t *testing.T) {
	for _, tc := range []struct {
		name, chosen string
		hide         bool
	}{
		{"turned off", "ready-tool", true},
		{"unknown", "ghost-cli", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
			useDefaultTool(t, m, "claude")
			m.newSessionAgent = newSessionAgentAuto
			useToolChooser(t, func(extension.ToolRequest) (string, error) { return tc.chosen, nil })
			_, cmd := m.startNewSession()
			if tc.hide {
				if err := m.saveToolSetting(hiddenToolsSetting, tc.chosen); err != nil {
					t.Fatal(err)
				}
			}
			_, spawn := m.update(cmd())
			m.applyCmd(t, spawn)
			if want := "auto: " + tc.chosen + " is turned off or not installed; started claude"; m.mode == modeAgentPick || m.errBar.text != want {
				t.Fatalf("mode %v, status bar %q, want %q", m.mode, m.errBar.text, want)
			}
			if sess := onlySession(t, m); sess.Tool != "claude" {
				t.Fatalf("launched %+v, want the default tool", sess)
			}
		})
	}
}

// With no CLI enabled at all there is nothing to start: the status bar says
// what to turn on, and the box, which would offer nothing either, stays shut.
func TestAutoRouteWithNoCLIEnabledSaysSoWithoutTheBox(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentAuto
	if err := m.saveToolSetting(hiddenToolsSetting, strings.Join(m.boxNames(), ",")); err != nil {
		t.Fatal(err)
	}
	useToolChooser(t, func(extension.ToolRequest) (string, error) {
		t.Error("the chooser was asked with nothing to choose from")
		return "", errNoChoice
	})
	_, cmd := m.startNewSession()
	if cmd != nil || m.autoRouting {
		t.Fatal("auto route asked the chooser with no CLI enabled")
	}
	if m.mode == modeAgentPick || len(m.sessionRows()) != 0 {
		t.Fatalf("no CLI enabled left mode %v with %d sessions, want neither the box nor a launch", m.mode, len(m.sessionRows()))
	}
	if m.errBar.text != m.noCLIText() || m.errBar.worked() {
		t.Fatalf("status bar = %q (worked %v), want the error %q", m.errBar.text, m.errBar.worked(), m.noCLIText())
	}
}

func TestAutoRouteNeverOffersAHiddenCLI(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentAuto
	if err := m.saveToolSetting(hiddenToolsSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		for _, c := range req.Candidates {
			if c.Name == "ready-tool" {
				t.Error("hidden CLI was offered to the chooser")
			}
		}
		return "", errNoChoice
	})
	_, cmd := m.startNewSession()
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if m.mode == modeAgentPick {
		t.Fatal("no choice opened the box")
	}
	if sess := onlySession(t, m); sess.Tool == "ready-tool" {
		t.Fatalf("fallback launched the hidden CLI: %+v", sess)
	}
}

// The chooser is told which CLIs take a named account and whether the
// extension is choosing accounts, which is what it needs to leave those CLIs
// out when their own login is not what the launch would run on.
func TestAutoRouteTellsTheChooserAboutAccounts(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentAuto
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	tool := m.cfg.Tools["ready-tool"]
	tool.AccountEnv = "SHARED_TOKEN"
	m.cfg.Tools["ready-tool"] = tool
	var got extension.ToolRequest
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		got = req
		return "", errNoChoice
	})
	_, cmd := m.startNewSession()
	m.update(cmd())
	if !got.ChoosingAccounts {
		t.Fatal("the chooser was not told the extension chooses accounts")
	}
	for _, c := range got.Candidates {
		if (c.Account != nil) != (c.Name == "ready-tool") {
			t.Fatalf("candidate %+v: only ready-tool takes an account", c)
		}
		if c.Name == "ready-tool" && c.Account.Env != "SHARED_TOKEN" {
			t.Fatalf("candidate %+v lost its account settings", c)
		}
	}
}

// A build whose extension chooses no CLI has nobody to ask: the quick key
// starts the default tool and says why, and settings does not offer auto.
func TestAutoWithNoChooserStartsTheDefaultTool(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "claude")
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	m.newSessionAgent = newSessionAgentAuto
	_, cmd := m.startNewSession()
	if m.mode == modeAgentPick || m.autoRouting {
		t.Fatalf("auto with no chooser: mode %v, routing %v", m.mode, m.autoRouting)
	}
	if cmd != nil {
		m.applyCmd(t, cmd)
	}
	if want := "auto: no extension chooses a CLI; started claude"; m.errBar.text != want || !m.errBar.worked() {
		t.Fatalf("status bar = %q (worked %v), want %q", m.errBar.text, m.errBar.worked(), want)
	}
	if sess := onlySession(t, m); sess.Tool != "claude" {
		t.Fatalf("launched %+v, want the default tool", sess)
	}
	m.settings.field = settingsFieldNewSessionAgent
	m.settings.newSessionAgent = newSessionAgentDefault
	m.cycleSetting(1)
	if m.settings.newSessionAgent == newSessionAgentAuto {
		t.Fatal("settings offered auto with no chooser")
	}
}

// Every auto outcome is in the log at info, so "why did that start?" has an
// answer after the status bar has moved on.
func TestAutoRouteLogsWhatItStartedAndWhy(t *testing.T) {
	path := logToTemp(t)
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "claude")
	m.newSessionAgent = newSessionAgentAuto
	answers := []error{errNoChoice, nil}
	useExplainingChooser(t, "rank 1: claude quota unread", func(extension.ToolRequest) (string, error) {
		err := answers[0]
		answers = answers[1:]
		if err != nil {
			return "", err
		}
		return "ready-tool", nil
	})
	for range 2 {
		_, cmd := m.startNewSession()
		if cmd == nil {
			t.Fatalf("auto route did not ask the chooser (mode %v, status %q)", m.mode, m.errBar.text)
		}
		_, launch := m.update(cmd())
		if launch != nil {
			m.applyCmd(t, launch)
		}
		m.leaveFocusForFixture(t)
	}
	body := readLog(t, path)
	for _, want := range []string{
		`msg="auto route fell back" tool=claude why="no CLI chosen" reason="rank 1: claude quota unread" group=proj`,
		`err="nothing to choose"`,
		`msg="auto route chose" tool=ready-tool reason="rank 1: claude quota unread" group=proj`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("log is missing %s:\n%s", want, body)
		}
	}
}

func typeInto(t *testing.T, m *Model, text string) {
	t.Helper()
	for _, r := range text {
		pressKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// n asks, until somebody says otherwise. The box is the default because the
// CLI is a decision rather than a setting somebody has to go and change; the
// modes below are for the operator who has made that decision once and does
// not want the question again.
func TestNAsksWhichAgentByDefault(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))

	pressKey(t, m, instantKey())

	if m.mode != modeAgentPick {
		t.Fatalf("n opened %v, want the agent box", m.mode)
	}
	if len(m.sessionRows()) != 0 {
		t.Fatal("n spawned before anybody answered which agent")
	}
}

// The box opens on the CLI the last spawn used, not on the settings default,
// so the common case is n then enter.
func TestAgentBoxOpensOnTheLastCLIUsed(t *testing.T) {
	m := buildModel(t)
	if err := m.saveToolSetting(defaultToolSetting, "claude"); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	if got := m.agentPick.input.Value(); got != "ready-tool" {
		t.Errorf("box opened on %q, want the last CLI used", got)
	}
	if got := m.agentPickName(); got != "ready-tool" {
		t.Errorf("selection = %q, want the last CLI used", got)
	}
}

// A CLI turned off since it was last used is not offered back: the box falls
// through to the settings default rather than opening on something that would
// refuse to launch.
func TestAgentBoxSkipsALastCLIThatIsNowHidden(t *testing.T) {
	m := buildModel(t)
	if err := m.saveToolSetting(defaultToolSetting, "claude"); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	if err := m.saveToolSetting(hiddenToolsSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	if got := m.agentPickName(); got != "claude" {
		t.Errorf("selection = %q, want the settings default once the last CLI is off", got)
	}
}

// The prefill is overridable in one keystroke. Typing over a box that opened
// on a value replaces it, the way every other field that opens on a value
// behaves -- not "ready-toolc".
func TestTypingReplacesTheWholePrefill(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	typeInto(t, m, "cl")
	if got := m.agentPick.input.Value(); got != "cl" {
		t.Fatalf("box = %q, want only what was typed", got)
	}
	if got := m.agentPickName(); got != "claude" {
		t.Fatalf("selection = %q, want the CLI the typing names", got)
	}
	// And a second character extends the filter rather than replacing again.
	typeInto(t, m, "a")
	if got := m.agentPick.input.Value(); got != "cla" {
		t.Fatalf("box = %q, want the filter extended", got)
	}
}

// Backspace on a prefill means "clear it", not "trim a character": the text
// reads as selected, so it goes whole.
func TestBackspaceClearsThePrefillWhole(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := m.agentPick.input.Value(); got != "" {
		t.Fatalf("box = %q, want the prefill gone whole", got)
	}
}

// Enter starts the CLI the box is showing, in the group under the cursor,
// with nothing else asked.
func TestAgentBoxSpawnsWhatWasTyped(t *testing.T) {
	m := buildModel(t)
	dir := filepath.Join(t.TempDir(), "sample-repo")
	groupAt(t, m, "proj", dir)

	pressKey(t, m, instantKey())
	typeInto(t, m, "ready-tool")
	pressKey(t, m, enterKey())

	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the one the box started (err %q)", len(rows), m.errBar.text)
	}
	if rows[0].Tool != "ready-tool" {
		t.Errorf("tool = %q, want the CLI that was typed", rows[0].Tool)
	}
	if rows[0].Group != "proj" || rows[0].Cwd != dir {
		t.Errorf("group = %q cwd = %q, want the group under the cursor", rows[0].Group, rows[0].Cwd)
	}
	last, err := m.store.Setting(lastToolSetting)
	if err != nil {
		t.Fatal(err)
	}
	if last != "ready-tool" {
		t.Errorf("last tool = %q, want the box to open on it next time", last)
	}
}

// A filter naming nothing refuses rather than launching whatever was
// selected before it was typed.
func TestAgentBoxRefusesAFilterThatMatchesNothing(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))

	pressKey(t, m, instantKey())
	typeInto(t, m, "zzz")
	pressKey(t, m, enterKey())

	if m.mode != modeAgentPick {
		t.Fatalf("mode = %v, want the box still open on a name that matches nothing", m.mode)
	}
	if len(m.sessionRows()) != 0 {
		t.Fatal("a filter matching nothing still launched something")
	}
	if !strings.Contains(m.errBar.text, "zzz") {
		t.Errorf("error = %q, want it to name what matched nothing", m.errBar.text)
	}
}

// The arrows move the selection and write it into the box, so what enter
// starts is always what the box says.
func TestArrowsWriteTheSelectionIntoTheBox(t *testing.T) {
	m := buildModel(t)
	m.openAgentPick()
	first := m.agentPickName()
	m.cycleAgentPick(1)
	second := m.agentPickName()
	if second == first {
		t.Fatal("the arrow did not move the selection")
	}
	if got := m.agentPick.input.Value(); got != second {
		t.Fatalf("box = %q, want the name the arrow selected (%q)", got, second)
	}
	// And the arrowed-to name is still one keystroke from being replaced.
	typeInto(t, m, "c")
	if got := m.agentPick.input.Value(); got != "c" {
		t.Fatalf("box = %q, want typing to replace an arrowed-to name too", got)
	}
}

// esc leaves without a session, and without moving the box's memory.
func TestEscLeavesTheAgentBoxWithoutSpawning(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))

	pressKey(t, m, instantKey())
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	if m.mode != modeList {
		t.Fatalf("mode = %v, want the list back", m.mode)
	}
	if len(m.sessionRows()) != 0 {
		t.Fatal("esc still spawned")
	}
}

// The card does not wrap a field value, so the alternatives are cut to what
// fits rather than run past the border on a narrow terminal.
func TestAgentBoxFitsANarrowTerminal(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 44, 30
	m.openAgentPick()
	for _, line := range strings.Split(ansi.Strip(m.viewAgentPick()), "\n") {
		if w := len([]rune(line)); w > m.width {
			t.Fatalf("a line ran %d columns past a %d-column terminal: %q", w-m.width, m.width, line)
		}
	}
}

// The prefill is a value, not a filter: the box opens showing the other CLIs,
// and the arrows move through all of them. Narrowing to the name it opened on
// would leave a prefilled box with no visible alternatives, which reads as a
// label rather than as a question, and arrows that appeared dead.
func TestThePrefillDoesNotNarrowTheBoxToItself(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	if got, want := len(m.agentPickMatches()), len(m.agentPick.names); got != want {
		t.Fatalf("matches on open = %d, want all %d CLIs", got, want)
	}
	card := ansi.Strip(m.viewAgentPick())
	if !strings.Contains(card, "claude") {
		t.Fatalf("the alternatives are not on the card it opens as:\n%s", card)
	}
	// The arrows have somewhere to go, which a list narrowed to the prefill
	// would not have given them.
	before := m.agentPickName()
	m.cycleAgentPick(1)
	if m.agentPickName() == before {
		t.Fatalf("the arrow could not leave %q", before)
	}
	// And typing does filter, so the box is still a search box.
	typeInto(t, m, "ready")
	if got := m.agentPickMatches(); len(got) != 1 || got[0] != "ready-tool" {
		t.Fatalf("typed matches = %v, want only ready-tool", got)
	}
}

// While the box holds a filter rather than a name, the card still says which
// CLI enter would start -- "co" on its own does not.
func TestTheCardNamesTheCLIAFilterResolvedTo(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 96, 13
	m.openAgentPick()
	typeInto(t, m, "quiet")
	if got := m.agentPickName(); got != "quietchat" {
		t.Fatalf("selection = %q, want quietchat", got)
	}
	card := ansi.Strip(m.viewAgentPick())
	if !strings.Contains(card, "quietchat") {
		t.Fatalf("the card never names the CLI the filter resolved to:\n%s", card)
	}
}

// Nothing is cut: names that run past the budget wrap onto a line of their
// own rather than dropping off the card.
func TestAgentPickRowsWrapInsteadOfCutting(t *testing.T) {
	names := []string{"aaaaaaaaaa", "bbbbbbbbbb", "cccccccccc"}
	rows := agentPickRows(names, "cccccccccc", nil, 12)
	if len(rows) != 3 {
		t.Fatalf("rows = %q, want one name per line at this width", rows)
	}
	joined := ansi.Strip(strings.Join(rows, "\n"))
	for _, name := range names {
		if !strings.Contains(joined, name) {
			t.Fatalf("rows = %q, missing %s", joined, name)
		}
	}
}

// The box offers the terminal beside the agents, and picking it opens the
// shell T would, not an agent.
func TestAgentBoxLaunchesATerminal(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	pressKey(t, m, instantKey())
	card := ansi.Strip(m.viewAgentPick())
	if !strings.Contains(card, "terminal") {
		t.Fatalf("card does not offer the terminal:\n%s", card)
	}
	typeInto(t, m, "term")
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 || !m.isShell(rows[0].Tool) {
		t.Fatalf("sessions = %+v, want one shell (err %q)", rows, m.errBar.text)
	}
}

// The saved order is the order the box offers, terminal included, and a CLI
// the order leaves out follows the ones it names.
func TestPickerFollowsTheSavedOrder(t *testing.T) {
	m := buildModel(t)
	if err := m.saveToolSetting(toolOrderSetting, "terminal,ready-tool,gone"); err != nil {
		t.Fatal(err)
	}
	names := m.pickerNames()
	if len(names) < 3 || names[0] != "terminal" || names[1] != "ready-tool" {
		t.Fatalf("picker = %v, want terminal then ready-tool first", names)
	}
	for _, name := range m.enabledToolNames() {
		if m.isShell(name) {
			t.Fatalf("enabledToolNames = %v, want agents only", m.enabledToolNames())
		}
	}
}

// Reordering in the CLIs panel is saved on the way out.
func TestCLIPanelReorderIsSaved(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	m.openCLIPicker()
	first := m.settings.cliNames[0]
	m.handleCLIPickerKey(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	if m.settings.cliNames[1] != first || m.settings.cliCursor != 1 {
		t.Fatalf("names = %v cursor %d, want %s moved down", m.settings.cliNames, m.settings.cliCursor, first)
	}
	m.handleCLIPickerKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if got := m.orderedToolNames(); got[1] != first {
		t.Fatalf("saved order = %v, want %s second", got, first)
	}
}

// The whole point of the setting: n starts an agent instead of asking which,
// and the one it starts is the one the last spawn used.
func TestNStartsTheLastCLIWhenTheBoxIsOff(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.newSessionAgent = newSessionAgentLast

	pressKey(t, m, instantKey())

	if m.mode == modeAgentPick {
		t.Fatal("n opened the box the setting turned off")
	}
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the one n made (err %q)", len(rows), m.errBar.text)
	}
	if rows[0].Tool != "ready-tool" {
		t.Errorf("spawned %q, want the CLI the last spawn used", rows[0].Tool)
	}
}

// The other automatic answer is the settings default, which is the one that
// does not move when a one-off spawn runs something else.
func TestNStartsTheDefaultToolWhenTheBoxIsOff(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	if err := m.saveToolSetting(defaultToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetSetting(lastToolSetting, "quietchat"); err != nil {
		t.Fatal(err)
	}
	m.newSessionAgent = newSessionAgentDefault

	pressKey(t, m, instantKey())

	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the one n made (err %q)", len(rows), m.errBar.text)
	}
	if rows[0].Tool != "ready-tool" {
		t.Errorf("spawned %q, want the settings default rather than the last CLI used", rows[0].Tool)
	}
}

// A CLI turned off in settings is not launched behind anybody's back just
// because nobody is being asked any more: the automatic answer falls through
// the same way the box does.
func TestTheAutomaticAnswerSkipsAHiddenCLI(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	if err := m.saveToolSetting(hiddenToolsSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	if err := m.saveToolSetting(defaultToolSetting, "quietchat"); err != nil {
		t.Fatal(err)
	}
	m.newSessionAgent = newSessionAgentLast

	pressKey(t, m, instantKey())

	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the one n made (err %q)", len(rows), m.errBar.text)
	}
	if rows[0].Tool != "quietchat" {
		t.Errorf("spawned %q, want the settings default: the last CLI used is turned off", rows[0].Tool)
	}
}

// ctrl+alt+n is what makes turning the box off safe: the full form still asks,
// so a spawn that wants a different CLI is one key away rather than a trip
// through settings.
func TestTheFormStillAsksWhenTheBoxIsOff(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	m.newSessionAgent = newSessionAgentLast

	pressKey(t, m, advancedKey())

	if m.mode != modeForm {
		t.Fatalf("ctrl+alt+n opened %v, want the form (err %q)", m.mode, m.errBar.text)
	}
	if len(m.sessionRows()) != 0 {
		t.Fatal("ctrl+alt+n spawned instead of asking")
	}
}

// A stored mode the build no longer has is not a reason to stop asking.
func TestNewSessionAgentFallsBackToAsking(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(newSessionAgentSetting, "whatever-it-was"); err != nil {
		t.Fatal(err)
	}
	if got := storedNewSessionAgent(m.store); got != newSessionAgentAsk {
		t.Errorf("stored mode = %q, want %q", got, newSessionAgentAsk)
	}
}

// The setting is reachable and it sticks: cycling the row and closing the
// card is the whole interaction.
func TestSettingsCyclesTheNewSessionAgent(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	if m.settings.newSessionAgent != newSessionAgentAsk {
		t.Fatalf("settings opened on %q, want %q", m.settings.newSessionAgent, newSessionAgentAsk)
	}
	for i := 0; i < settingsFieldNewSessionAgent; i++ {
		m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if m.settings.field != settingsFieldNewSessionAgent {
		t.Fatalf("stepping down reached field %d, want the new session agent row", m.settings.field)
	}
	m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyRight})
	m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	if m.newSessionAgent != newSessionAgentLast {
		t.Errorf("mode = %q, want %q", m.newSessionAgent, newSessionAgentLast)
	}
	if got := storedNewSessionAgent(m.store); got != newSessionAgentLast {
		t.Errorf("stored mode = %q, want %q", got, newSessionAgentLast)
	}
}

func TestSettingsCanSelectAutoRouting(t *testing.T) {
	m := buildModel(t)
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "", errNoChoice })
	m.openSettings()
	for i := 0; i < settingsFieldNewSessionAgent; i++ {
		m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	for range 3 {
		m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyRight})
	}
	if m.settings.newSessionAgent != newSessionAgentAuto {
		t.Fatalf("settings selected %q, want auto", m.settings.newSessionAgent)
	}
	m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := storedNewSessionAgent(m.store); got != newSessionAgentAuto {
		t.Fatalf("saved mode %q, want auto", got)
	}
}

// The card has to name the setting, or it is a behaviour change nobody can
// find.
func TestSettingsShowsTheNewSessionAgentRow(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	out := ansi.Strip(m.viewSettings())
	if !strings.Contains(out, "new session agent") {
		t.Errorf("settings card missing the new session agent row: %q", out)
	}
	if !strings.Contains(out, newSessionAgentAsk) {
		t.Errorf("settings card missing the current mode: %q", out)
	}
}

// quotaChooserFake is a chooser that also reports each CLI's quota.
type quotaChooserFake struct {
	toolChooserFake
	quotas map[string]string
}

func (f quotaChooserFake) ToolQuotaSummaries(context.Context, []string) map[string]string {
	return f.quotas
}

// The box lists what quota each CLI has left and marks the one auto would
// start, so the operator choosing by hand sees what the chooser sees.
func TestAgentBoxListsQuotaAndMarksTheRecommendedCLI(t *testing.T) {
	m := buildModel(t)
	fake := quotaChooserFake{
		toolChooserFake: toolChooserFake{choose: func(extension.ToolRequest) (string, error) { return "ready-tool", nil }},
		quotas:          map[string]string{"ready-tool": "5h 62% left, resets 1h30m"},
	}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
	m.openAgentPick()
	cmd := m.agentPickQuotaCmd()
	if cmd == nil {
		t.Fatal("the box did not ask the chooser for quota")
	}
	m.update(cmd())
	view := ansi.Strip(m.viewAgentPick())
	if !strings.Contains(view, "ready-tool (auto)") || !strings.Contains(view, "5h 62% left, resets 1h30m") {
		t.Fatalf("box does not list the quota and recommendation:\n%s", view)
	}
	if strings.Contains(view, "quota unread") {
		t.Fatalf("a CLI the chooser could not read got a quota row:\n%s", view)
	}
}

// A recommended CLI with no reading still shows, marked unread, so the mark
// is never missing.
func TestAgentBoxMarksAnUnreadRecommendation(t *testing.T) {
	rows := agentPickQuotaRows([]string{"claude", "codex"}, map[string]string{"claude": "5h 10% left"}, "codex", "", 80)
	got := ansi.Strip(strings.Join(rows, "\n"))
	if !strings.Contains(got, "claude  5h 10% left") || !strings.Contains(got, "codex (auto)  quota unread") {
		t.Fatalf("rows = %q", got)
	}
}

// A build with no chooser shows the box as it always was.
func TestAgentBoxWithNoChooserListsNoQuota(t *testing.T) {
	m := buildModel(t)
	m.openAgentPick()
	if cmd := m.agentPickQuotaCmd(); cmd != nil {
		t.Fatal("asked for quota with no chooser")
	}
	if view := ansi.Strip(m.viewAgentPick()); strings.Contains(view, "recommended") {
		t.Fatalf("box lists a recommendation with no chooser:\n%s", view)
	}
}

func TestAgentBoxIgnoresQuotaFromEarlierOpening(t *testing.T) {
	for _, staleFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("staleFirst=%t", staleFirst), func(t *testing.T) {
			m := buildModel(t)
			fake := quotaChooserFake{
				toolChooserFake: toolChooserFake{choose: func(extension.ToolRequest) (string, error) { return "ready-tool", nil }},
				quotas:          map[string]string{"ready-tool": "5h 10% left"},
			}
			t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
			m.openAgentPick()
			oldCmd := m.agentPickQuotaCmd()
			m.handleAgentPickKey(tea.KeyPressMsg{Code: tea.KeyEscape})
			m.openAgentPick()
			oldMsg := oldCmd()
			fake.quotas = map[string]string{"ready-tool": "5h 80% left"}
			fake.choose = func(extension.ToolRequest) (string, error) { return "claude", nil }
			currentMsg := m.agentPickQuotaCmd()()
			if staleFirst {
				m.update(oldMsg)
				if len(m.agentPick.quotas) != 0 || m.agentPick.recommended != "" {
					t.Fatal("earlier opening populated the reopened picker")
				}
			}
			m.update(currentMsg)
			if !staleFirst {
				m.update(oldMsg)
			}
			if got := m.agentPick.quotas["ready-tool"]; got != "5h 80% left" {
				t.Fatalf("quota = %q, want current opening's quota", got)
			}
			if got := m.agentPick.recommended; got != "claude" {
				t.Fatalf("recommendation = %q, want current opening's choice", got)
			}
		})
	}
}

// The box opens on the last CLI used, then moves to auto's pick when the
// chooser answers, so n then enter starts what auto would.
func TestAgentBoxMovesToTheRecommendedCLI(t *testing.T) {
	m := buildModel(t)
	fake := quotaChooserFake{toolChooserFake: toolChooserFake{choose: func(extension.ToolRequest) (string, error) { return "ready-tool", nil }}}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
	m.openAgentPick()
	if got := m.agentPickName(); got == "ready-tool" {
		t.Fatal("test needs the box to open on another CLI")
	}
	m.update(m.agentPickQuotaCmd()())
	if got := m.agentPickName(); got != "ready-tool" {
		t.Fatalf("selection = %q, want the recommended CLI", got)
	}
	if got := m.agentPick.input.Value(); got != "ready-tool" {
		t.Fatalf("box shows %q, want the recommended CLI", got)
	}
}

// A recommendation that lands after the operator has started choosing leaves
// their choice alone.
func TestAgentBoxKeepsTheOperatorsChoiceOverALateRecommendation(t *testing.T) {
	m := buildModel(t)
	fake := quotaChooserFake{toolChooserFake: toolChooserFake{choose: func(extension.ToolRequest) (string, error) { return "ready-tool", nil }}}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
	m.openAgentPick()
	cmd := m.agentPickQuotaCmd()
	m.handleAgentPickKey(tea.KeyPressMsg{Code: tea.KeyTab})
	chosen := m.agentPickName()
	m.update(cmd())
	if got := m.agentPickName(); got != chosen {
		t.Fatalf("selection = %q, want the operator's %q", got, chosen)
	}
	if m.agentPick.recommended != "ready-tool" {
		t.Fatalf("recommendation = %q, still want it marked", m.agentPick.recommended)
	}
}

// explainingChooserFake is a chooser that gives the reason for its answer.
type explainingChooserFake struct {
	toolChooserFake
	reason string
}

func (f explainingChooserFake) ExplainToolChoice(_ context.Context, req extension.ToolRequest) (string, string, error) {
	name, err := f.choose(req)
	return name, f.reason, err
}

func useExplainingChooser(t *testing.T, reason string, choose func(extension.ToolRequest) (string, error)) {
	t.Helper()
	fake := explainingChooserFake{toolChooserFake: toolChooserFake{choose: choose}, reason: reason}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
}

// An auto start says on the status bar why the chooser picked that CLI.
func TestAutoRouteReportsTheChoosersReason(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	chooseAutoAgent(t, m)
	useExplainingChooser(t, "rank 1: ready-tool has quota above its reserve", func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	_, cmd := m.startNewSession()
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if !m.errBar.worked() || m.errBar.text != "auto: rank 1: ready-tool has quota above its reserve; started ready-tool" {
		t.Fatalf("status bar = %q (worked %v)", m.errBar.text, m.errBar.worked())
	}
}

// When auto chooses nothing, the default tool it starts instead comes with
// the chooser's reason for choosing nothing, as a status rather than an
// error: nothing failed that the operator has to act on.
func TestAutoRouteFallbackGivesTheChoosersReason(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "ready-tool")
	m.newSessionAgent = newSessionAgentAuto
	useExplainingChooser(t, "rank 1: claude quota unread", func(extension.ToolRequest) (string, error) { return "", errNoChoice })
	_, cmd := m.startNewSession()
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if want := "auto: rank 1: claude quota unread; started ready-tool"; m.mode == modeAgentPick || m.errBar.text != want || !m.errBar.worked() {
		t.Fatalf("mode %v, status bar %q (worked %v), want %q", m.mode, m.errBar.text, m.errBar.worked(), want)
	}
	if sess := onlySession(t, m); sess.Tool != "ready-tool" {
		t.Fatalf("launched %+v, want the default tool", sess)
	}
}

// The box gives the chooser's reason in place of the generic one, and
// gives it even when the chooser picked nothing.
func TestAgentBoxShowsTheChoosersReason(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choose func(extension.ToolRequest) (string, error)
		reason string
	}{
		{"picked", func(extension.ToolRequest) (string, error) { return "ready-tool", nil }, "rank 1: ready-tool has quota above its reserve"},
		{"none", func(extension.ToolRequest) (string, error) { return "", errNoChoice }, "rank 1: claude quota unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			useExplainingChooser(t, tc.reason, tc.choose)
			m.openAgentPick()
			m.update(m.agentPickQuotaCmd()())
			view := ansi.Strip(m.viewAgentPick())
			// The reason wraps inside the box, so it is read as words.
			words := strings.Join(strings.Fields(strings.ReplaceAll(view, "│", " ")), " ")
			if !strings.Contains(words, "(auto): "+tc.reason) || strings.Contains(view, "most quota left before reset") {
				t.Fatalf("box does not give the chooser's reason:\n%s", view)
			}
		})
	}
}

// The pick key asks whatever new_session_agent says (every mode, on both
// screens, is TestCtrlNOpensTheBoxWhateverTheSettingSays). The box it opens
// still starts on what the setting would have spawned.
func TestPickKeyAsksWhateverTheSettingSpawns(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentLast
	if err := m.store.SetSetting(lastToolSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}

	pressKey(t, m, pickKey())

	if m.mode != modeAgentPick {
		t.Fatalf("the pick key opened %v, want the agent box", m.mode)
	}
	if got := m.agentPickName(); got != "ready-tool" {
		t.Errorf("selection = %q, want the last CLI used", got)
	}
}

// A CLI turned off in settings is still an option the board knows, so the box
// draws it, grayed, rather than dropping it: a name that disappears reads as
// the CLI having gone from the board. It just cannot be picked, arrowed onto or
// started.
func TestTheBoxDrawsAHiddenCLIAsADisabledOption(t *testing.T) {
	m := buildModel(t)
	if err := m.saveToolSetting(defaultToolSetting, "claude"); err != nil {
		t.Fatal(err)
	}
	if err := m.saveToolSetting(hiddenToolsSetting, "ready-tool"); err != nil {
		t.Fatal(err)
	}
	m.openAgentPick()
	if m.mode != modeAgentPick {
		t.Fatalf("the box did not open: %q", m.errBar.text)
	}
	if !slices.Contains(m.agentPickShown(), "ready-tool") {
		t.Fatalf("box draws %v, want the hidden CLI still among them", m.agentPickShown())
	}
	if !m.agentPickDisabled()["ready-tool"] {
		t.Error("the hidden CLI is not drawn as disabled")
	}
	if frame := ansi.Strip(m.viewAgentPick()); !strings.Contains(frame, "ready-tool") {
		t.Errorf("the card does not draw the hidden CLI:\n%s", frame)
	}
	if rows := agentPickWindow(m.agentPickShown(), m.agentPickName(), m.agentPickDisabled(), 200, 100); !strings.Contains(strings.Join(rows, "\n"), missingToolStyle.Render("ready-tool")) {
		t.Errorf("the hidden CLI is not drawn in the disabled style: %q", rows)
	}
	if slices.Contains(m.agentPickMatches(), "ready-tool") {
		t.Error("the hidden CLI is still a match the arrows and enter can land on")
	}
	for range len(m.agentPick.names) + 1 {
		m.cycleAgentPick(1)
		if m.agentPickName() == "ready-tool" {
			t.Fatal("an arrow key landed on the CLI turned off in settings")
		}
	}

	// Handed the hidden name anyway, the box says why rather than starting it.
	m.setAgentPick("ready-tool")
	if _, _ = m.submitAgentPick(); m.mode != modeAgentPick {
		t.Fatalf("a hidden CLI closed the box: mode %v", m.mode)
	}
	if !strings.Contains(m.errBar.text, "turned off in settings") {
		t.Fatalf("the refusal does not say the CLI is turned off: %q", m.errBar.text)
	}
	if rows := m.sessionRows(); len(rows) != 0 {
		t.Fatalf("the hidden CLI was started: %d sessions", len(rows))
	}
}

// Unset, the quick key starts an agent without asking when the build can
// choose one, and asks when it cannot. A stored choice wins either way.
func TestNewSessionAgentDefaultsToAutoOnlyWhereABuildCanChoose(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	if got := storedNewSessionAgent(st); got != newSessionAgentAsk {
		t.Fatalf("with nothing to choose, unset reads %q, want %q", got, newSessionAgentAsk)
	}
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "claude", nil })
	if got := storedNewSessionAgent(st); got != newSessionAgentAuto {
		t.Fatalf("with a chooser, unset reads %q, want %q", got, newSessionAgentAuto)
	}
	if err := st.SetSetting(newSessionAgentSetting, newSessionAgentAsk); err != nil {
		t.Fatal(err)
	}
	if got := storedNewSessionAgent(st); got != newSessionAgentAsk {
		t.Fatalf("a stored ask read as %q", got)
	}
}
