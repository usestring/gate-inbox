package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

func TestRemoteSessionSelectionStaysOnItsHost(t *testing.T) {
	m := &Model{cfg: config.Config{Hosts: map[string]config.Host{
		"east": {SSH: "east"},
		"west": {SSH: "west"},
	}}}
	m.openRemoteSessions()
	snapshot := sessioncmd.HostSnapshot{
		Sessions: []sessioncmd.HostSession{{ID: "same-id", Name: "build", Status: "waiting", Running: true}},
		Matched:  1,
	}
	now := time.Now()
	m.applyRemoteSnapshot(remotePollResult{host: "west", snapshot: snapshot, at: now})
	m.applyRemoteSnapshot(remotePollResult{host: "east", snapshot: snapshot, at: now})
	if got := m.remote.selected; got != (remoteSessionKey{host: "west", id: "same-id"}) {
		t.Fatalf("selection moved to %+v when another host reported the same ID", got)
	}
	m.applyRemoteSnapshot(remotePollResult{host: "west", err: errors.New("connection refused")})
	if cmd := m.attachRemoteSession(); cmd != nil || !strings.Contains(m.errBar.text, "west") {
		t.Fatalf("selecting an offline host was accepted: %q", m.errBar.text)
	}
	if rows := m.remoteRows(); len(rows) != 4 || !strings.Contains(rows[3].label, "stale") {
		t.Fatalf("offline host lost its cached row: %+v", rows)
	}
	m.handleRemoteSessionsKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.remote.selected.host; got != "east" {
		t.Fatalf("up selected %q, want east", got)
	}
	if cmd := m.attachRemoteSession(); cmd == nil {
		t.Fatal("live session on the reachable host could not be attached")
	}
	m.applyRemoteSnapshot(remotePollResult{host: "east", snapshot: sessioncmd.HostSnapshot{}, at: now})
	if cmd := m.attachRemoteSession(); cmd != nil || !strings.Contains(m.errBar.text, "no longer listed") {
		t.Fatalf("a removed row could be attached: %q", m.errBar.text)
	}
}

func TestRemoteBrowserOpensFromAnEmptyLocalInbox(t *testing.T) {
	m := &Model{
		mode: modeCleared,
		cfg:  config.Config{Hosts: map[string]config.Host{"worker": {SSH: "worker"}}},
	}

	m.handleKey(key("ctrl+k"))
	if m.mode != modeQuickActions {
		t.Fatalf("quick actions left the board in %v", m.mode)
	}
	m.actions.input.SetValue("remote sessions")
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeRemoteSessions || !m.remote.hosts["worker"].pending {
		t.Fatalf("selecting remote sessions left the board in %v", m.mode)
	}
}

func TestNewSessionPicksOnlyLaunchConfiguredHosts(t *testing.T) {
	m := &Model{mode: modeCleared, width: 90, height: 28, hooks: hooks.NewManager(t.TempDir()), cfg: config.Config{Hosts: map[string]config.Host{
		"browse": {SSH: "browse"},
		"worker": {SSH: "worker", LaunchTokenFile: "worker-token"},
	}}}
	m.handleKey(key("ctrl+n"))
	if m.mode != modeRemoteLaunch {
		t.Fatalf("starting a session from the cleared inbox opened mode %d", m.mode)
	}
	shown := m.viewRemoteLaunch()
	if !strings.Contains(shown, "worker") || !strings.Contains(shown, "This machine") || strings.Contains(shown, "browse") {
		t.Fatalf("launch picker showed %q", shown)
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if _, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Fatal("choosing a worker did not request its launch options")
	}
	m.applyRemoteLaunchOptions(remoteLaunchOptionsMsg{options: sessioncmd.HostLaunchOptions{
		Directory: "/tmp/worker-project", Tools: []string{"worker-cli"},
	}})
	if !strings.Contains(m.viewRemoteLaunch(), "worker-cli") {
		t.Fatal("remote form did not show the worker's CLI")
	}
	if _, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Fatal("submitting the form did not start a launch request")
	}
	if _, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("a second Enter started a duplicate request")
	}
	m.finishRemoteLaunch(remoteLaunchedMsg{err: errors.New("refused")})
	if m.mode != modeRemoteLaunch || m.errBar.text != "refused" {
		t.Fatal("remote launch rejection discarded the form")
	}
	m.finishRemoteLaunch(remoteLaunchedMsg{session: sessioncmd.HostSession{ID: "new-session"}})
	if m.mode != modeRemoteSessions || m.remote.selected != (remoteSessionKey{"worker", "new-session"}) {
		t.Fatalf("launch did not select the new worker session: %+v", m.remote.selected)
	}
}
