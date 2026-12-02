package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

func TestRemotePollingStartsOnlyWithConfiguredHosts(t *testing.T) {
	m := buildModel(t)
	withoutHosts := len(m.Init()().(tea.BatchMsg))
	if len(m.remote.hosts) != 0 {
		t.Fatal("startup created remote host state without configured hosts")
	}
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker"}}
	if len(m.Init()().(tea.BatchMsg)) <= withoutHosts || !m.remote.hosts["worker"].pending {
		t.Fatal("startup did not schedule a poll on the board")
	}
	m.Update(remotePollResult{host: "worker", at: time.Now()})
	if _, cmd := m.Update(remoteBackgroundTick{}); cmd == nil || !m.remote.hosts["worker"].pending {
		t.Fatal("background tick did not schedule the next poll")
	}
	m.openRemoteSessions()
	if cmd := m.pollRemoteHosts(); cmd != nil {
		t.Fatal("opening the browser allowed another poll while startup's poll was pending")
	}
	m.Update(remotePollResult{host: "worker", at: time.Now()})
	m.Update(remoteBackgroundTick{})
	if m.remote.hosts["worker"].pending {
		t.Fatal("background tick polled while the browser was open")
	}
	m.Update(remotePollTick(m.remote.generation))
	if !m.remote.hosts["worker"].pending {
		t.Fatal("browser tick did not schedule a poll")
	}
}

func TestRemoteWaitingIndicatorAndSelectionUseCurrentVerifiedRows(t *testing.T) {
	m := dispatchModel()
	m.width, m.height = 40, 16
	m.cfg.Hosts = make(map[string]config.Host)
	m.remote.hosts = make(map[string]remoteHostState)
	now := time.Now()
	for _, tc := range []struct {
		host  string
		stale *bool
		age   time.Duration
		err   error
	}{
		{"a-cached", new(false), 0, errors.New("connection refused")},
		{"b-stale", new(true), 0, nil},
		{"c-older", nil, 0, nil},
		{"d-expired", new(false), time.Minute, nil},
		{"e-current", new(false), 25 * time.Second, nil},
		{"f-current", new(false), 0, nil},
	} {
		m.cfg.Hosts[tc.host] = config.Host{SSH: tc.host}
		m.Update(remotePollResult{host: tc.host, at: now.Add(-tc.age), snapshot: sessioncmd.HostSnapshot{
			StatusesStale: tc.stale,
			Sessions: []sessioncmd.HostSession{
				{ID: "idle", Status: "idle", Running: true},
				{ID: "ask", Status: "waiting", Running: true},
			},
		}})
		if tc.err != nil {
			m.Update(remotePollResult{host: tc.host, err: tc.err})
		}
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "2 waiting on other machines") {
		t.Fatalf("40-column board missed the count:\n%s", view)
	}
	m.width = 80
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "2 waiting on other machines · ^k remote sessions") {
		t.Fatalf("80-column board missed the count or the Quick actions hint:\n%s", view)
	}
	bindTestKey(t, m, keymap.RemoteSessions, "ctrl+g")
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "2 waiting on other machines · ^g") {
		t.Fatalf("board missed the configured Remote sessions binding:\n%s", view)
	}
	m.handleKey(key("ctrl+g"))
	if got := m.remote.selected; got != (remoteSessionKey{host: "e-current", id: "ask"}) {
		t.Fatalf("Remote sessions selected %+v, want the first verified waiting row", got)
	}
	m.handleRemoteSessionsKey(key("esc"))
	m.Update(remotePollResult{host: "e-current", at: now, snapshot: sessioncmd.HostSnapshot{StatusesStale: new(true)}})
	m.Update(remotePollResult{host: "f-current", at: now, snapshot: sessioncmd.HostSnapshot{StatusesStale: new(false)}})
	if view := ansi.Strip(m.View().Content); strings.Contains(view, "waiting on other machines") {
		t.Fatalf("board still shows a count without verified waiting rows:\n%s", view)
	}
}

func TestRemoteBrowserPreselectsWaitingOnItsFirstRefresh(t *testing.T) {
	for _, navigate := range []bool{false, true} {
		m := &Model{cfg: config.Config{Hosts: map[string]config.Host{"east": {SSH: "east"}, "west": {SSH: "west"}}}}
		m.openRemoteSessions()
		snapshot := sessioncmd.HostSnapshot{StatusesStale: new(false), Sessions: []sessioncmd.HostSession{{ID: "idle", Status: "idle"}}}
		m.applyRemoteSnapshot(remotePollResult{host: "east", at: time.Now(), snapshot: snapshot})
		want := remoteSessionKey{host: "west", id: "ask"}
		if navigate {
			m.handleRemoteSessionsKey(key("down"))
			want = remoteSessionKey{host: "east", id: "idle"}
		}
		snapshot.Sessions = []sessioncmd.HostSession{{ID: "ask", Status: "waiting"}}
		m.applyRemoteSnapshot(remotePollResult{host: "west", at: time.Now(), snapshot: snapshot})
		if got := m.remote.selected; got != want {
			t.Errorf("navigated = %t: selected %+v, want %+v", navigate, got, want)
		}
	}
}

func TestRemoteBackgroundErrorsStayQuiet(t *testing.T) {
	path := logToTemp(t)
	logging.Info("local log entry")
	m := dispatchModel()
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker"}}
	m.pollRemoteInBackground()
	m.errBar.text = "local message"
	for range 2 {
		m.Update(remotePollResult{host: "worker", err: errors.New("connection refused")})
		m.Update(remoteBackgroundTick{})
	}
	if log := readLog(t, path); m.errBar.text != "local message" || len(strings.Split(strings.TrimSpace(log), "\n")) != 1 || !strings.Contains(log, "local log entry") {
		t.Fatalf("background error changed the bar to %q or logged at info: %q", m.errBar.text, log)
	}
}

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
	m.pollRemoteHosts()
	m.applyRemoteSnapshot(remotePollResult{host: "worker", at: time.Now(), snapshot: sessioncmd.HostSnapshot{
		StatusesStale: new(false), Sessions: []sessioncmd.HostSession{{ID: "ask", Status: "waiting"}},
	}})
	m.finishRemoteLaunch(remoteLaunchedMsg{session: sessioncmd.HostSession{ID: "new-session"}})
	if m.mode != modeRemoteSessions || m.remote.selected != (remoteSessionKey{"worker", "new-session"}) {
		t.Fatalf("launch did not select the new worker session: %+v", m.remote.selected)
	}
}

func TestInboxZeroCountsVerifiedRemoteWaiting(t *testing.T) {
	m := drainedBoard(t)
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker"}}
	m.remote.hosts = make(map[string]remoteHostState)
	if frame := ansi.Strip(m.frame()); !strings.Contains(frame, "nothing needs you. start something?") {
		t.Fatalf("inbox zero without remote waiting lost its line:\n%s", frame)
	}
	m.Update(remotePollResult{host: "worker", at: time.Now(), snapshot: sessioncmd.HostSnapshot{
		StatusesStale: new(false),
		Sessions:      []sessioncmd.HostSession{{ID: "ask", Status: "waiting", Running: true}},
	}})
	if frame := ansi.Strip(m.frame()); strings.Contains(frame, "nothing needs you") || !strings.Contains(frame, "this machine is clear · 1 waiting on other machines") {
		t.Fatalf("inbox zero claimed nothing needs you while a remote session waits:\n%s", frame)
	}
}
