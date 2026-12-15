package ui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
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
	if rows := m.remoteRows(); len(rows) != 4 || !strings.HasPrefix(rows[3].label, "cached · ") {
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

func TestRemoteBrowserMarksStoppedWorkerStatusesStaleAndKeepsAttach(t *testing.T) {
	m := &Model{cfg: config.Config{Hosts: map[string]config.Host{"worker": {SSH: "worker"}}}}
	m.openRemoteSessions()
	now := time.Now()
	snapshot := sessioncmd.HostSnapshot{
		Sessions:      []sessioncmd.HostSession{{ID: "build", Name: "build", Status: "waiting", Running: true}},
		Matched:       1,
		StatusesStale: new(true),
	}
	m.applyRemoteSnapshot(remotePollResult{host: "worker", snapshot: snapshot, at: now})
	rows := m.remoteRows()
	if len(rows) != 2 || rows[0].label != "statuses stale · worker · connected" ||
		rows[1].label != "stale status · worker · waiting · build" {
		t.Fatalf("stopped worker rows = %+v", rows)
	}
	if cmd := m.attachRemoteSession(); cmd == nil {
		t.Fatalf("a live pane should remain attachable: %q", m.errBar.text)
	}

	snapshot.StatusesStale = new(false)
	snapshot.Sessions[0].Status = "finished"
	m.applyRemoteSnapshot(remotePollResult{host: "worker", snapshot: snapshot, at: now})
	rows = m.remoteRows()
	if len(rows) != 2 || rows[0].label != "worker · connected" || rows[1].label != "worker · finished · build" {
		t.Fatalf("restarted worker rows = %+v", rows)
	}
}

func TestRemoteBrowserShowsStaleStatusInNarrowTerminal(t *testing.T) {
	const worker = "ubuntu-development-arm64"
	m := &Model{
		cfg:    config.Config{Hosts: map[string]config.Host{worker: {SSH: worker}}},
		width:  40,
		height: 16,
	}
	m.openRemoteSessions()
	m.applyRemoteSnapshot(remotePollResult{
		host: worker,
		snapshot: sessioncmd.HostSnapshot{
			Sessions:      []sessioncmd.HostSession{{ID: "build", Status: "waiting", Running: true}},
			Matched:       1,
			StatusesStale: new(true),
		},
		at: time.Now(),
	})
	if view := m.viewRemoteSessions(); !strings.Contains(view, "statuses stale") || !strings.Contains(view, "stale status") {
		t.Fatalf("narrow remote browser hid the warnings:\n%s", view)
	}
}

func TestRemoteBrowserCanAttachWhenWorkerDoesNotReportStatusAge(t *testing.T) {
	m := &Model{cfg: config.Config{Hosts: map[string]config.Host{"worker": {SSH: "worker"}}}}
	m.openRemoteSessions()
	m.applyRemoteSnapshot(remotePollResult{
		host: "worker",
		snapshot: sessioncmd.HostSnapshot{
			Sessions: []sessioncmd.HostSession{{ID: "build", Name: "build", Status: "waiting", Running: true}},
			Matched:  1,
		},
		at: time.Now(),
	})
	rows := m.remoteRows()
	if len(rows) != 2 || rows[0].label != "status age unknown · worker · connected" ||
		rows[1].label != "unverified · worker · waiting · build" {
		t.Fatalf("older worker rows = %+v", rows)
	}
	if cmd := m.attachRemoteSession(); cmd == nil {
		t.Fatalf("a live pane should remain attachable: %q", m.errBar.text)
	}
}

// TestNewSessionCardOffersTheDestinationWithEverythingElse is the whole
// launch on one card: the worker is a row among the selectors, not a card of
// its own that has to be answered before they are drawn.
func TestNewSessionCardOffersTheDestinationWithEverythingElse(t *testing.T) {
	m := buildModel(t)
	m.cfg.Hosts = map[string]config.Host{
		"browse": {SSH: "browse"},
		"worker": {SSH: "worker", LaunchTokenFile: "worker-token"},
	}
	m.width, m.height = 90, 28
	m.mode = modeCleared
	m.handleKey(key("ctrl+j"))
	if m.mode != modeForm {
		t.Fatalf("starting a session from the cleared inbox opened mode %d", m.mode)
	}
	shown := ansi.Strip(m.viewForm())
	if !strings.Contains(shown, "where") || !strings.Contains(shown, "This machine") {
		t.Fatalf("the card does not offer a destination:\n%s", shown)
	}
	if strings.Contains(shown, "browse") {
		t.Fatalf("a host with no launch grant was offered:\n%s", shown)
	}

	// Stepping to the worker asks it what it can launch, and asks nothing
	// of this machine's PATH: the worker lists its own CLIs.
	m.missingTools = map[string]bool{"worker-cli": true}
	if cmd := m.cycleHost(1); cmd == nil || m.form.host != "worker" || !m.form.hostLoading {
		t.Fatalf("stepping to the worker did not request its options: host=%q loading=%v", m.form.host, m.form.hostLoading)
	}
	if cmd := m.submitFormOnHost(); cmd != nil || !strings.Contains(m.errBar.text, "worker") {
		t.Fatalf("submitting before the worker answered was accepted: %q", m.errBar.text)
	}
	m.applyFormHostOptions(formHostOptionsMsg{host: "worker", pick: "claude", options: sessioncmd.HostLaunchOptions{
		Directory: "/tmp/worker-project", Tools: []string{"worker-cli", "claude"},
	}})
	shown = ansi.Strip(m.viewForm())
	if !strings.Contains(shown, "worker-cli") || !strings.Contains(shown, "/tmp/worker-project") {
		t.Fatalf("the card does not show what the worker will launch:\n%s", shown)
	}
	// The rows a worker answers for itself are not offered at all.
	for _, label := range []string{"perms", "children", "group", "dir"} {
		if strings.Contains(shown, label+" ") {
			t.Fatalf("the card still asks %q on a worker:\n%s", label, shown)
		}
	}
	if got := m.selectedToolName(); got != "claude" {
		t.Fatalf("the worker's list did not keep the CLI the operator had picked: %q", got)
	}
	if got := m.formToolMatches(); len(got) != 2 || got[0] != "worker-cli" {
		t.Fatalf("the worker's CLIs were filtered by this machine's PATH: %v", got)
	}

	if cmd := m.submitFormOnHost(); cmd == nil {
		t.Fatal("the card did not ask the worker to launch")
	}
	if cmd := m.submitFormOnHost(); cmd != nil {
		t.Fatal("a second submit sent a duplicate launch")
	}
	m.finishRemoteLaunch(remoteLaunchedMsg{host: "worker", err: errors.New("refused")})
	if m.mode != modeForm || m.errBar.text != "refused" {
		t.Fatal("a refused launch discarded the card")
	}
	m.finishRemoteLaunch(remoteLaunchedMsg{host: "worker", session: sessioncmd.HostSession{ID: "new-session"}})
	if m.mode != modeRemoteSessions || m.remote.selected != (remoteSessionKey{"worker", "new-session"}) {
		t.Fatalf("launch did not select the new worker session: %+v", m.remote.selected)
	}
}

// TestNewSessionCardKeepsThisMachineOnTheWayBack checks the card steps home:
// the local rows and the local CLI selection come back, and an answer from the
// worker it left no longer lands on it.
func TestNewSessionCardKeepsThisMachineOnTheWayBack(t *testing.T) {
	m := buildModel(t)
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.openForm()
	home, at := m.form.toolNames, m.form.toolIndex
	m.cycleHost(1)
	m.cycleHost(1)
	if m.form.host != "" || !slices.Equal(m.form.toolNames, home) || m.form.toolIndex != at {
		t.Fatalf("stepping home lost this machine's CLI selection: host=%q tools=%v at %d", m.form.host, m.form.toolNames, m.form.toolIndex)
	}
	m.applyFormHostOptions(formHostOptionsMsg{host: "worker", options: sessioncmd.HostLaunchOptions{Tools: []string{"worker-cli"}}})
	if !slices.Equal(m.form.toolNames, home) || m.form.hostOptions != nil {
		t.Fatalf("an answer from the worker the card left landed on it: %v", m.form.toolNames)
	}
}

// TestNewSessionCardOpensOnTheSuggestedHost checks the card moves its where row
// to placement's pick and labels it, that the operator can still step back to
// this machine, and that a pick arriving after they moved the row, or for a
// card since reopened, moves nothing.
func TestNewSessionCardOpensOnTheSuggestedHost(t *testing.T) {
	m := buildModel(t)
	m.autoPlacement = true
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.openForm()
	gen := m.form.prompt.gen
	if m.formSuggestHostCmd() == nil {
		t.Fatal("a card offering a worker asked placement nothing")
	}
	if cmd := m.applyFormHostSuggestion(formHostSuggestionMsg{gen: gen, host: "worker"}); cmd == nil || m.form.host != "worker" {
		t.Fatalf("the card did not move to the suggested worker: host=%q", m.form.host)
	}
	m.applyFormHostOptions(formHostOptionsMsg{host: "worker", options: sessioncmd.HostLaunchOptions{Directory: "/w", Tools: []string{"claude"}}})
	if shown := ansi.Strip(m.viewHostField()); !strings.Contains(shown, "worker") || !strings.Contains(shown, "suggested") {
		t.Fatalf("the suggested worker is not labelled:\n%s", shown)
	}
	m.cycleHost(-1)
	if m.form.host != "" || strings.Contains(ansi.Strip(m.viewHostField()), "suggested") {
		t.Fatalf("stepping back did not reach an unlabelled This machine: host=%q", m.form.host)
	}

	// The operator stepped first: the pick labels the row it names but moves nothing.
	m.openForm()
	m.cycleHost(1)
	m.cycleHost(1)
	if cmd := m.applyFormHostSuggestion(formHostSuggestionMsg{gen: m.form.prompt.gen, host: "worker"}); cmd != nil || m.form.host != "" {
		t.Fatalf("a late suggestion overrode the operator's choice: host=%q", m.form.host)
	}

	// A pick for an earlier card is dropped.
	m.openForm()
	if cmd := m.applyFormHostSuggestion(formHostSuggestionMsg{gen: gen, host: "worker"}); cmd != nil || m.form.host != "" || m.form.hostSuggested {
		t.Fatal("a suggestion for a closed card landed on a new one")
	}

	// This machine as the pick is labelled where the row already is.
	m.applyFormHostSuggestion(formHostSuggestionMsg{gen: m.form.prompt.gen})
	if shown := ansi.Strip(m.viewHostField()); !strings.Contains(shown, "This machine") || !strings.Contains(shown, "suggested") {
		t.Fatalf("this machine as the pick is not labelled:\n%s", shown)
	}
}

// TestNewSessionCardAsksNoSuggestionWhileAutoPlacementIsOff checks the
// experiment's default: the card still offers a destination and stepping it
// to a worker by hand still works, but placement is never asked and a
// suggestion arriving anyway moves and labels nothing.
func TestNewSessionCardAsksNoSuggestionWhileAutoPlacementIsOff(t *testing.T) {
	m := buildModel(t)
	if m.autoPlacement {
		t.Fatal("a fresh board has automatic placement on")
	}
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.openForm()
	if !m.formShowsHost() {
		t.Fatal("the card offers no destination to pick by hand while automatic placement is off")
	}
	if m.formSuggestHostCmd() != nil {
		t.Fatal("the card asked placement for a suggestion while automatic placement is off")
	}
	gen := m.form.prompt.gen
	if cmd := m.applyFormHostSuggestion(formHostSuggestionMsg{gen: gen, host: "worker"}); cmd != nil || m.form.host != "" || m.form.hostSuggested {
		t.Fatalf("a suggestion landed while automatic placement is off: host=%q suggested=%v", m.form.host, m.form.hostSuggested)
	}
	m.cycleHost(1)
	if m.form.host != "worker" {
		t.Fatalf("stepping the destination to a worker by hand did not take while automatic placement is off: host=%q", m.form.host)
	}
}

// TestNewSessionCardAsksNoDestinationWithoutAWorker keeps the card a board
// with no worker has always had.
func TestNewSessionCardAsksNoDestinationWithoutAWorker(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	if m.formShowsHost() {
		t.Fatal("the card offers a destination on a board with no worker")
	}
	if shown := ansi.Strip(m.viewForm()); strings.Contains(shown, "This machine") {
		t.Fatalf("the card drew a destination row:\n%s", shown)
	}
}
