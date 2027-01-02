package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worktracker"
)

// These drive each one-time notice through the path that raises it on a
// running board, so a notice that never reaches the screen fails here.

const autoAgentNoticeWords = "new session agent lets you pick"

// n with auto opens the holding box, the chooser answers, the launch starts
// from the box and lands: the notice is on the status bar after the landing's
// own lines, once.
func TestTheAutomaticAgentNoticeShowsWhenAnAutoLaunchLands(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	launch := func() {
		t.Helper()
		_, cmd := m.startNewSession()
		if cmd == nil || m.mode != modePlacing {
			t.Fatalf("auto route did not wait in the holding box (mode %v)", m.mode)
		}
		_, spawn := m.update(cmd())
		m.applyCmd(t, spawn)
	}
	launch()
	if !strings.Contains(m.errBar.text, autoAgentNoticeWords) {
		t.Fatalf("status after the auto launch = %q, want the automatic agent notice", m.errBar.text)
	}
	m.leaveFocusForFixture(t)
	m.errBar.text = ""
	launch()
	if strings.Contains(m.errBar.text, autoAgentNoticeWords) {
		t.Fatalf("the notice came back on the second auto launch: %q", m.errBar.text)
	}
}

// The same through a worker: placement sends the launch there from the box,
// and the notice follows the worker's own "started" line.
func TestTheAutomaticAgentNoticeShowsWhenAWorkerLaunchLands(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentAuto
	m.autoPlacement = true
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.snap.CPUOK, m.snap.CPUPercent = true, 0
	m.sessions = []store.Session{{ID: "resting", Tool: "claude", Status: status.Idle}}
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "claude-hooked", nil })
	fakeAutoHost(t, m.hooks.ConfigDir(), `{"tools":["claude","claude-hooked"],"live_agents":0,"cpu_percent":65}`, "")

	_, choose := m.handleKey(ctrlJ())
	if choose == nil || m.mode != modePlacing {
		t.Fatalf("ctrl+j did not wait in the holding box (mode %v)", m.mode)
	}
	_, launch := m.update(choose())
	if launch == nil {
		t.Fatalf("expected a worker launch, message = %q", m.errBar.text)
	}
	m.update(launch())
	if !strings.HasPrefix(m.errBar.text, "auto: started claude-hooked on worker · ") || !strings.Contains(m.errBar.text, autoAgentNoticeWords) {
		t.Fatalf("status after the worker launch = %q, want its own line with the automatic agent notice", m.errBar.text)
	}
}

// An operator who chose auto in Settings gets no notice.
func TestAnAutoLaunchTheOperatorChoseShowsNoNotice(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	if err := m.store.SetSetting(newSessionAgentSetting, newSessionAgentAuto); err != nil {
		t.Fatal(err)
	}
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "ready-tool", nil })
	_, cmd := m.startNewSession()
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if strings.Contains(m.errBar.text, autoAgentNoticeWords) {
		t.Fatalf("status = %q, want no notice for a set setting", m.errBar.text)
	}
}

const outsidePanesNoticeWords = "outside panes sets what happens"

// A pane adopted while the board runs carries the outside panes hint on its
// toast the first time only, and never once the operator set the mode.
func TestTheOutsidePanesNoticeRidesTheFirstAdoptToast(t *testing.T) {
	m := buildModel(t)
	m.adoptFirstDone = true
	m.update(adoptedMsg{taken: 1, ids: []string{"byhand"}})
	if !strings.Contains(m.errBar.text, outsidePanesNoticeWords) {
		t.Fatalf("first adopt toast = %q, want the outside panes hint", m.errBar.text)
	}
	m.update(adoptedMsg{taken: 1, ids: []string{"byhand-2"}})
	if strings.Contains(m.errBar.text, outsidePanesNoticeWords) {
		t.Fatalf("second adopt toast = %q, the hint came back", m.errBar.text)
	}

	set := buildModel(t)
	set.adoptFirstDone = true
	if err := set.store.SetSetting(outsidePanesSetting, string(paneAdopt)); err != nil {
		t.Fatal(err)
	}
	set.update(adoptedMsg{taken: 1, ids: []string{"byhand"}})
	if strings.Contains(set.errBar.text, outsidePanesNoticeWords) {
		t.Fatalf("toast with the mode set = %q, want no hint", set.errBar.text)
	}
}

const prFeedbackNoticeWords = "passed back to that session"

// A work refresh whose PR carries a merge conflict raises the PR feedback
// notice when it lands; a refresh with nothing to pass back does not.
func TestThePRFeedbackNoticeShowsWhenARefreshCarriesFeedback(t *testing.T) {
	for _, tt := range []struct {
		name     string
		feedback *forge.PRFeedbackSnapshot
		want     bool
	}{
		{name: "merge conflict", feedback: &forge.PRFeedbackSnapshot{Mergeability: "CONFLICTING"}, want: true},
		{name: "nothing to pass back", feedback: &forge.PRFeedbackSnapshot{Mergeability: "MERGEABLE"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "fixer", t.TempDir(), "")
			sess := sessionNamed(t, m, "fixer")
			url := "https://github.com/example-org/sample-repo/pull/12"
			if err := m.store.RecordOpenedPRs(sess.ID, []string{url}, time.Now()); err != nil {
				t.Fatal(err)
			}
			// Wired the way the board wires its tracker at start.
			m.work = worktracker.New(fakeGit{}, fakePRs{prs: map[string]forge.PR{
				"pr:example-org/sample-repo#12": {Repo: "example-org/sample-repo", Number: 12, URL: url,
					State: forge.PROpen, Mergeable: true, Feedback: tt.feedback},
			}, health: forge.Health{OK: true}}, fakeTickets{health: forge.Health{OK: true}})
			m.work.OnPRRefresh = func(map[string]forge.PR) {}
			m.watchPRFeedback()
			m.errBar.text = ""
			m.update(m.refreshWork()())
			if got := strings.Contains(m.errBar.text, prFeedbackNoticeWords); got != tt.want {
				t.Fatalf("status after the refresh = %q, notice shown = %v, want %v", m.errBar.text, got, tt.want)
			}
		})
	}
}

const hibernateNoticeWords = "to free memory"

// A hibernate pass that stopped sessions raises its notice once; an operator
// who set the sensitivity never sees it.
func TestTheHibernateNoticeShowsWhenAPassHibernates(t *testing.T) {
	m := buildModel(t)
	m.update(hibernateSettledMsg{swept: true})
	if strings.Contains(m.errBar.text, hibernateNoticeWords) {
		t.Fatalf("a pass that hibernated nothing said %q", m.errBar.text)
	}
	m.update(hibernateSettledMsg{swept: true, hibernated: 2})
	if !strings.Contains(m.errBar.text, "Hibernated 2 idle sessions "+hibernateNoticeWords) {
		t.Fatalf("status after the pass = %q, want the hibernate notice", m.errBar.text)
	}
	m.errBar.text = ""
	m.update(hibernateSettledMsg{swept: true, hibernated: 1})
	if m.errBar.text != "" {
		t.Fatalf("the notice came back: %q", m.errBar.text)
	}

	set := buildModel(t)
	if err := set.store.SetSetting(hibernateSensitivitySetting, "medium"); err != nil {
		t.Fatal(err)
	}
	set.update(hibernateSettledMsg{swept: true, hibernated: 2})
	if strings.Contains(set.errBar.text, hibernateNoticeWords) {
		t.Fatalf("status with the sensitivity set = %q, want no notice", set.errBar.text)
	}
}
