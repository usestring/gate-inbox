package ui

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
)

// toolDeciderFake answers DecideTool with decide.
type toolDeciderFake struct {
	decide func(extension.ToolRequest) (extension.ToolDecision, error)
}

func (f toolDeciderFake) DecideTool(_ context.Context, req extension.ToolRequest) (extension.ToolDecision, error) {
	return f.decide(req)
}

func useToolDecider(t *testing.T, decide func(extension.ToolRequest) (extension.ToolDecision, error)) {
	t.Helper()
	fake := toolDeciderFake{decide: decide}
	t.Cleanup(accounts.UseToolDeciders(func() []extension.ToolDecider { return []extension.ToolDecider{fake} }))
}

// A build that adds a decider takes auto's choice from it, not from its
// account chooser, and the status bar says why.
func TestAutoRouteAsksTheDeciderBeforeTheChooser(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	useDefaultTool(t, m, "claude")
	m.newSessionAgent = newSessionAgentAuto
	useToolChooser(t, func(extension.ToolRequest) (string, error) { return "claude", nil })
	var asked []string
	useToolDecider(t, func(req extension.ToolRequest) (extension.ToolDecision, error) {
		for _, candidate := range req.Candidates {
			asked = append(asked, candidate.Name)
		}
		return extension.ToolDecision{Name: "ready-tool", Reason: "ready-tool would leave ~40% unused at reset in 31h"}, nil
	})
	_, cmd := m.startNewSession()
	if cmd == nil {
		t.Fatal("auto route did not ask the decider")
	}
	_, spawn := m.update(cmd())
	m.applyCmd(t, spawn)
	if want := "auto: ready-tool would leave ~40% unused at reset in 31h; started ready-tool"; m.errBar.text != want {
		t.Fatalf("status bar = %q, want %q", m.errBar.text, want)
	}
	if sess := onlySession(t, m); sess.Tool != "ready-tool" {
		t.Fatalf("launched %+v, want the decider's ready-tool", sess)
	}
	if !slices.Contains(asked, "ready-tool") || !slices.Contains(asked, "claude") {
		t.Fatalf("decider asked about %v, want every enabled CLI", asked)
	}
}

// A decider that cannot answer, or decides on nothing, leaves auto to start
// the default tool with the decider's reason, never the box.
func TestAutoFallsBackToTheDefaultWhenTheDeciderCannotDecide(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision extension.ToolDecision
		err      error
		want     string
	}{
		{"unavailable", extension.ToolDecision{Reason: "decision endpoint unavailable"}, errors.New("connection refused"),
			"auto: decision endpoint unavailable; started claude"},
		{"error only", extension.ToolDecision{}, errors.New("connection refused"),
			"auto: no CLI chosen: connection refused; started claude"},
		{"nothing eligible", extension.ToolDecision{Reason: "no CLI has quota a new session can use"}, nil,
			"auto: no CLI has quota a new session can use; started claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
			useDefaultTool(t, m, "claude")
			m.newSessionAgent = newSessionAgentAuto
			useToolDecider(t, func(extension.ToolRequest) (extension.ToolDecision, error) { return tc.decision, tc.err })
			_, cmd := m.startNewSession()
			if cmd == nil {
				t.Fatal("auto route did not ask the decider")
			}
			_, spawn := m.update(cmd())
			m.applyCmd(t, spawn)
			if m.mode == modeAgentPick {
				t.Fatal("auto opened the box")
			}
			if m.errBar.text != tc.want {
				t.Fatalf("status bar = %q, want %q", m.errBar.text, tc.want)
			}
			if sess := onlySession(t, m); sess.Tool != "claude" {
				t.Fatalf("launched %+v, want the default tool", sess)
			}
		})
	}
}

// A decider alone, with no account chooser, is enough for settings to offer
// auto.
func TestSettingsOffersAutoWithADeciderAndNoChooser(t *testing.T) {
	m := buildModel(t)
	useToolDecider(t, func(extension.ToolRequest) (extension.ToolDecision, error) { return extension.ToolDecision{}, nil })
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
}

// The box marks the decider's pick and lists its note under a CLI the
// chooser reports no quota for; the chooser's own line wins where it has one.
func TestAgentBoxShowsTheDecidersPickAndNotes(t *testing.T) {
	m := buildModel(t)
	fake := quotaChooserFake{
		toolChooserFake: toolChooserFake{choose: func(extension.ToolRequest) (string, error) { return "claude", nil }},
		quotas:          map[string]string{"claude": "5h 62% left, resets 1h30m"},
	}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return fake, nil }))
	useToolDecider(t, func(extension.ToolRequest) (extension.ToolDecision, error) {
		return extension.ToolDecision{Name: "ready-tool", Reason: "ready-tool would leave ~40% unused at reset in 31h",
			Notes: map[string]string{"ready-tool": "weekly 40% idle at reset", "claude": "would leave ~5% unused",
				"not-a-candidate": "ignored"}}, nil
	})
	m.openAgentPick()
	cmd := m.agentPickQuotaCmd()
	if cmd == nil {
		t.Fatal("the box did not ask the decider")
	}
	m.update(cmd())
	view := ansi.Strip(m.viewAgentPick())
	for _, want := range []string{"ready-tool (auto)", "weekly 40% idle at reset", "5h 62% left, resets 1h30m"} {
		if !strings.Contains(view, want) {
			t.Fatalf("box is missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "~5% unused") || strings.Contains(view, "ignored") {
		t.Fatalf("a note replaced the chooser's line or named no candidate:\n%s", view)
	}
}
