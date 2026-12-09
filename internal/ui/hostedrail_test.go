package ui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// hostedRailModel is the ordinary shot model plus one linked worker whose
// sessions belong in the rail -- shown because this board launches on it,
// with no rail setting of its own -- a second host that is only browsed, and
// a third that launches but turned the rail off.
func hostedRailModel() *Model {
	m := shotModel()
	off := false
	m.cfg.Hosts = map[string]config.Host{
		"devbox":      {SSH: "devbox", LaunchTokenFile: "devbox.token"},
		"browse-only": {SSH: "browse-only"},
		"opted-out":   {SSH: "opted-out", LaunchTokenFile: "opted-out.token", Rail: &off},
	}
	m.hosted = hostedRail{hosts: map[string]hostedHostState{
		"devbox": {snapshot: sessioncmd.HostSnapshot{
			Matched: 2,
			Sessions: []sessioncmd.HostSession{
				{ID: "a1b2c3d4", Name: "relay-index", Status: status.Working, Running: true},
				{ID: "ffee0011", Name: "atlas-retro", Status: status.Finished, Running: false},
			},
		}},
	}}
	m.buildTree()
	return m
}

// hostedCursor parks the cursor on the hosted row for name and fails when
// the tree does not have one.
func hostedCursor(t *testing.T, m *Model, name string) treeRow {
	t.Helper()
	for i, entry := range m.rows {
		if entry.isHosted() && !entry.hostHead && entry.sess.Name == name {
			m.cursor = i
			return entry
		}
	}
	t.Fatalf("no hosted row named %q in %d rows", name, len(m.rows))
	return treeRow{}
}

func TestRailDrawsOnlyHostsThatOptIn(t *testing.T) {
	m := hostedRailModel()
	if got := strings.Join(m.railHostNames(), ","); got != "devbox" {
		t.Fatalf("rail hosts = %q, want only the host whose config opts in", got)
	}
	var hosted []treeRow
	for _, entry := range m.rows {
		if entry.isHosted() && !entry.hostHead {
			hosted = append(hosted, entry)
		}
	}
	if len(hosted) != 2 {
		t.Fatalf("drew %d hosted rows, want the worker's 2", len(hosted))
	}
	// The worker's rows come after every row this board owns: the rail's
	// own tree is what a reader scans first.
	last := m.rows[len(m.rows)-1]
	if !last.isHosted() {
		t.Fatalf("last row %q is not hosted; the tree should sit above the workers", last.sess.Name)
	}
	// Sorted by name within the host, and the host is what the row says.
	if got := hosted[0].sess.Name; got != "atlas-retro" {
		t.Errorf("first hosted row = %q, want atlas-retro", got)
	}
	for _, entry := range hosted {
		if entry.host != "devbox" {
			t.Errorf("%q is tagged %q, want devbox", entry.sess.Name, entry.host)
		}
	}
}

func TestHostedRowReadsADeadWorkerSessionAsDead(t *testing.T) {
	m := hostedRailModel()
	// atlas-retro's own board saved "finished", but its tmux is gone: the
	// row has to say what is true of it now.
	entry := hostedCursor(t, m, "atlas-retro")
	if entry.sess.Status != status.Dead {
		t.Fatalf("status = %q, want %q for a session whose pane is gone", entry.sess.Status, status.Dead)
	}
}

// A hosted row carries another board's session ID. Nothing on this board may
// resolve that into one of its own, so both the cursor's session and the
// selected session have to come back empty.
func TestHostedRowNeverResolvesToALocalSession(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "relay-index")
	if got := m.railSessionID(); got != "" {
		t.Errorf("railSessionID = %q, want empty on a hosted row", got)
	}
	if sess, ok := m.selected(); ok {
		t.Errorf("selected() = %q, want no local session on a hosted row", sess.ID)
	}
}

// The only list action a hosted row answers is attaching. Everything else is
// refused by name rather than run against an ID this board does not own.
func TestHostedRowRefusesSessionActionsAndAttaches(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "relay-index")

	for _, action := range []keymap.Action{keymap.Archive, keymap.Revive, keymap.Restart, keymap.Mute} {
		m.errBar.text = ""
		model, cmd, answered := m.hostedRowAction(action)
		if !answered || cmd != nil || model != m {
			t.Errorf("%v was not refused on a hosted row", action)
			continue
		}
		if !strings.Contains(m.errBar.text, "devbox") {
			t.Errorf("%v refusal %q does not name the host", action, m.errBar.text)
		}
		if m.confirm.action != "" {
			t.Errorf("%v opened a confirmation for a row this board cannot act on", action)
		}
	}

	m.errBar.text = ""
	if _, cmd, answered := m.hostedRowAction(keymap.Attach); !answered || cmd == nil {
		t.Fatalf("attach on a hosted row did not start the worker's tmux client")
	}
	if m.errBar.text != "" {
		t.Errorf("attach was refused: %q", m.errBar.text)
	}
}

// Moving the cursor over a hosted row is not an action on it, so the rail
// stays walkable: the refusal list is about acting, not about reading.
func TestHostedRowLetsTheCursorThrough(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "relay-index")
	if _, cmd, answered := m.hostedRowAction(keymap.CursorDown); answered || cmd != nil {
		t.Fatalf("cursor movement was answered as a refusal on a hosted row")
	}
}

// A failed poll keeps the rows the last good pass drew, and says on the row
// that the reading is stale rather than dropping a session out of sight.
func TestHostedPollFailureKeepsTheLastRowsAndMarksThemStale(t *testing.T) {
	m := hostedRailModel()
	err := errors.New("ssh: connect to host devbox port 22: no route to host")
	m.applyHostedResult(hostedPollResult{host: "devbox", err: err})
	if got := len(m.hostedRows()); got != 3 {
		t.Fatalf("rows after a failed pass = %d, want the header and the 2 the last good pass drew", got)
	}
	entry := hostedCursor(t, m, "relay-index")
	line := m.renderHostedEntry(entry, false, 80, "", "", "", "")
	if !strings.Contains(line, "stale") {
		t.Errorf("a stale row does not say so: %q", line)
	}
	if !strings.Contains(line, "devbox") {
		t.Errorf("a hosted row does not name its host: %q", line)
	}
}

// The quick actions palette runs an action by name through the same switch a
// key reaches, so the refusal has to be at the head of that switch rather
// than in the key handler.
func TestQuickActionsRefuseAHostedRow(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "relay-index")
	m.errBar.text = ""
	m.runListAction(keymap.Archive, tea.KeyPressMsg{})
	if m.errBar.text == "" {
		t.Fatalf("an archive picked from the palette ran against a hosted row")
	}
}

func TestHostedAttachRefreshesTheHostOnReturn(t *testing.T) {
	m := hostedRailModel()
	if cmd := m.finishHostedAttach(hostedAttachDone{host: "devbox"}); cmd == nil {
		t.Fatalf("returning from a hosted attach did not refresh the host")
	}
}

// hostHeadCursor parks the cursor on host's header row.
func hostHeadCursor(t *testing.T, m *Model, host string) treeRow {
	t.Helper()
	for i, entry := range m.rows {
		if entry.hostHead && entry.host == host {
			m.cursor = i
			return entry
		}
	}
	t.Fatalf("no header for host %q in %d rows", host, len(m.rows))
	return treeRow{}
}

// withFoldStore gives the model a scratch store, since a fold is persisted.
func withFoldStore(t *testing.T, m *Model) {
	t.Helper()
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	m.store = st
}

// A host with a launch token shows in the rail without a rail setting; an
// explicit setting wins either way, and a browse-only host is not polled.
func TestHostRailDefaultFollowsTheLaunchToken(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name string
		host config.Host
		want bool
	}{
		{"launch token, no setting", config.Host{LaunchTokenFile: "devbox.token"}, true},
		{"launch token, rail off", config.Host{LaunchTokenFile: "devbox.token", Rail: &off}, false},
		{"browse only, no setting", config.Host{}, false},
		{"browse only, rail on", config.Host{Rail: &on}, true},
	} {
		if got := tc.host.ShowsInRail(); got != tc.want {
			t.Errorf("%s: ShowsInRail = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Each host gets a header above its rows, naming it and counting the
// sessions running there, and every row under it names the host too.
func TestHostedHeaderNamesTheHostAndCountsRunningSessions(t *testing.T) {
	m := hostedRailModel()
	m.hosted.hosts["devbox"] = hostedHostState{at: time.Now(), snapshot: m.hosted.hosts["devbox"].snapshot}
	m.buildTree()
	head := hostHeadCursor(t, m, "devbox")
	if head.isSession() {
		t.Fatalf("a host header reads as a session row")
	}
	line := m.renderHostedEntry(head, false, 80, "", "", "", "")
	for _, want := range []string{"▾", "devbox", "1 running"} {
		if !strings.Contains(line, want) {
			t.Errorf("header %q is missing %q", line, want)
		}
	}
	for _, entry := range m.rows {
		if !entry.isHosted() || entry.hostHead {
			continue
		}
		if entry.depth != 1 {
			t.Errorf("%q sits at depth %d, want 1 under its host", entry.sess.Name, entry.depth)
		}
		row := m.renderHostedEntry(entry, false, 80, "", "", "", "")
		if !strings.Contains(row, "devbox") {
			t.Errorf("hosted row %q does not name its host", row)
		}
	}
}

// Folding a host hides its rows and keeps its header, count included; the
// fold is persisted with the group folds.
func TestHostedHeaderFoldsAndKeepsItsCount(t *testing.T) {
	m := hostedRailModel()
	withFoldStore(t, m)
	m.hosted.hosts["devbox"] = hostedHostState{at: time.Now(), snapshot: m.hosted.hosts["devbox"].snapshot}
	m.buildTree()
	head := hostHeadCursor(t, m, "devbox")
	if _, _, answered := m.hostedRowAction(keymap.Open); !answered {
		t.Fatalf("↵ on a host header was not answered")
	}
	if got := len(m.hostedRows()); got != 1 {
		t.Fatalf("folded host drew %d rows, want only its header", got)
	}
	if !m.hostFolded("devbox") {
		t.Fatalf("fold was not recorded in the collapsed set")
	}
	if raw, _ := m.store.Setting(collapsedSetting); !strings.Contains(raw, hostedFoldPrefix+"devbox") {
		t.Errorf("fold was not persisted: %q", raw)
	}
	line := m.renderHostedEntry(head, false, 80, "", "", "", "")
	if !strings.Contains(line, "▸") || !strings.Contains(line, "1 running") {
		t.Errorf("folded header %q lost its marker or count", line)
	}
	hostHeadCursor(t, m, "devbox")
	m.hostedRowAction(keymap.StepIn)
	if got := len(m.hostedRows()); got != 3 {
		t.Fatalf("unfolded host drew %d rows, want the header and its 2", got)
	}
}

// The header is drawn before the first answer and when the host cannot be
// reached at all, so a watched host never silently drops out of the rail.
func TestHostedHeaderShowsAHostWithNoSnapshot(t *testing.T) {
	m := hostedRailModel()
	m.hosted = hostedRail{}
	m.buildTree()
	head := hostHeadCursor(t, m, "devbox")
	if line := m.renderHostedEntry(head, false, 80, "", "", "", ""); !strings.Contains(line, "connecting") {
		t.Errorf("header before the first poll = %q, want it to say it is connecting", line)
	}
	m.applyHostedResult(hostedPollResult{host: "devbox", err: errors.New("no route to host")})
	head = hostHeadCursor(t, m, "devbox")
	if line := m.renderHostedEntry(head, false, 80, "", "", "", ""); !strings.Contains(line, "unreachable") {
		t.Errorf("header for a host never reached = %q, want unreachable", line)
	}
}

// ↵ on a hosted row attaches, as it does in the remote browser, and a
// session action on the header is refused rather than aimed at nothing.
func TestHostedEnterAttachesAndHeaderRefusesSessionActions(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "relay-index")
	if _, cmd, answered := m.hostedRowAction(keymap.Open); !answered || cmd == nil {
		t.Fatalf("↵ on a hosted row did not attach")
	}
	hostHeadCursor(t, m, "devbox")
	m.errBar.text = ""
	if _, cmd, answered := m.hostedRowAction(keymap.Archive); !answered || cmd != nil || !strings.Contains(m.errBar.text, "devbox") {
		t.Fatalf("archive on a host header was not refused by name: %q", m.errBar.text)
	}
}

// Hosts sit at the bottom of the tree, so on a board too long to show whole
// their header is what scrolls off; the "↓ more" counter carries the count.
func TestHostedCountRidesTheMoreCounterWhenScrolledAway(t *testing.T) {
	m := hostedRailModel()
	m.hosted.hosts["devbox"] = hostedHostState{at: time.Now(), snapshot: m.hosted.hosts["devbox"].snapshot}
	m.buildTree()
	m.cursor = 0
	var joined []string
	for _, line := range m.entryLines(m.rows, 0, 48, 4) {
		joined = append(joined, line.text)
	}
	text := strings.Join(joined, "\n")
	if !strings.Contains(text, "more") || !strings.Contains(text, "devbox") || !strings.Contains(text, "1 running") {
		t.Fatalf("a scrolled-away host lost its count:\n%s", text)
	}
}

// A status jump skips hosted rows: this board cannot focus them.
func TestStatusJumpSkipsHostedRows(t *testing.T) {
	m := hostedRailModel()
	for i, entry := range m.rows {
		if !entry.isHosted() && entry.isSession() {
			m.cursor = i
			break
		}
	}
	jump := statusJump{label: "any", delta: 1, wants: func(*Model, store.Session) bool { return true }}
	tried := map[string]bool{}
	for range m.rows {
		index, ok := m.nextJumpRow(jump, tried)
		if !ok {
			break
		}
		if m.rows[index].isHosted() {
			t.Fatalf("status jump landed on hosted row %q", m.rows[index].sess.Name)
		}
		tried[m.rows[index].sess.ID] = true
	}
}
