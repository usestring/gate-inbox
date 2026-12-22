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
	now := time.Now()
	m.hosted = hostedRail{hosts: map[string]hostedHostState{
		"devbox": {at: now, snapshot: sessioncmd.HostSnapshot{
			Matched: 2,
			Sessions: []sessioncmd.HostSession{
				{
					ID: "a1b2c3d4", Name: "index-build", Status: status.Working, Running: true,
					CreatedAt: now.Add(-2 * time.Hour), LastStatusAt: now.Add(-time.Minute),
				},
				{
					ID: "ffee0011", Name: "atlas-retro", Status: status.Finished, Running: false,
					CreatedAt: now.Add(-48 * time.Hour), LastStatusAt: now.Add(-30 * time.Minute),
				},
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
		if entry.hostHead {
			t.Fatalf("a host that answered drew a header row; its sessions belong in the list")
		}
		if entry.isHosted() {
			hosted = append(hosted, entry)
		}
	}
	if len(hosted) != 2 {
		t.Fatalf("drew %d hosted rows, want the worker's 2", len(hosted))
	}
	for _, entry := range hosted {
		if entry.host != "devbox" {
			t.Errorf("%q is tagged %q, want devbox", entry.sess.Name, entry.host)
		}
		if entry.depth != 0 {
			t.Errorf("%q sits at depth %d, want 0 among the ungrouped sessions", entry.sess.Name, entry.depth)
		}
	}
}

// hostedOrder is the session rows of the ungrouped level, the one hosted rows
// join, by name: everything before the first group row other than root's.
func hostedOrder(m *Model) []string {
	var names []string
	for _, entry := range m.rows {
		if entry.isGroup && entry.group != rootGroup {
			break
		}
		if entry.isHosted() || entry.isSession() {
			names = append(names, entry.sess.Name)
		}
	}
	return names
}

// Hosted rows are not a section: they sit among the ungrouped sessions in
// the order the list is in. A manual order is this board's own, which a row
// from another board has no place in, so they follow the ungrouped sessions
// in the order the worker listed them; every sorted order places them by
// the same comparison the local rows get.
func TestHostedRowsJoinTheUngroupedSessionsInListOrder(t *testing.T) {
	for _, tc := range []struct {
		sort string
		want string
	}{
		{listSortManual, "db-migrations,notes,index-build,atlas-retro"},
		{listSortName, "atlas-retro,db-migrations,index-build,notes"},
		{listSortActivity, "index-build,db-migrations,notes,atlas-retro"},
	} {
		m := hostedRailModel()
		m.listSort = tc.sort
		m.buildTree()
		if got := strings.Join(hostedOrder(m), ","); got != tc.want {
			t.Errorf("%s: ungrouped order = %s, want %s", tc.sort, got, tc.want)
		}
		last := m.rows[len(m.rows)-1]
		if last.isHosted() {
			t.Errorf("%s: last row %q is hosted; hosted rows belong among the ungrouped ones", tc.sort, last.sess.Name)
		}
	}
}

// Triage, search and the archive are this board's store; a hosted row is in
// none of them.
func TestHostedRowsStayOutOfPrunedViews(t *testing.T) {
	m := hostedRailModel()
	m.search = "index"
	m.buildTree()
	for _, entry := range m.rows {
		if entry.isHosted() {
			t.Fatalf("search drew hosted row %q", entry.sess.Name)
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
	hostedCursor(t, m, "index-build")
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
	hostedCursor(t, m, "index-build")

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
	hostedCursor(t, m, "index-build")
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
	if got := len(hostedOrder(m)); got != 4 {
		t.Fatalf("ungrouped rows after a failed pass = %d, want the 2 local and the 2 the last good pass drew", got)
	}
	if rows := m.hostedStatusRows(); len(rows) != 0 {
		t.Fatalf("a host that answered once drew a status row after a failed pass")
	}
	entry := hostedCursor(t, m, "index-build")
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
	hostedCursor(t, m, "index-build")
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

// A host with no session list yet -- before its first answer, or never
// reached at all -- draws one status row where its sessions will land, so a
// watched host never silently drops out of the rail. Once it answers, the
// status row gives way to its sessions.
func TestHostedStatusRowShowsAHostWithNoSnapshot(t *testing.T) {
	m := hostedRailModel()
	m.hosted = hostedRail{}
	m.buildTree()
	head := hostHeadCursor(t, m, "devbox")
	if head.isSession() {
		t.Fatalf("a host status row reads as a session row")
	}
	if next := m.rows[m.cursor+1]; !next.isGroup || next.group == rootGroup {
		t.Errorf("status row is not the last of the ungrouped level")
	}
	if line := m.renderHostedEntry(head, false, 80, "", "", "", ""); !strings.Contains(line, "connecting") {
		t.Errorf("status row before the first poll = %q, want it to say it is connecting", line)
	}
	m.applyHostedResult(hostedPollResult{host: "devbox", err: errors.New("no route to host")})
	head = hostHeadCursor(t, m, "devbox")
	if line := m.renderHostedEntry(head, false, 80, "", "", "", ""); !strings.Contains(line, "unreachable") {
		t.Errorf("status row for a host never reached = %q, want unreachable", line)
	}
	m.errBar.text = ""
	if _, cmd, answered := m.hostedRowAction(keymap.Archive); !answered || cmd != nil || !strings.Contains(m.errBar.text, "devbox") {
		t.Fatalf("archive on a host status row was not refused by name: %q", m.errBar.text)
	}
	m.applyHostedResult(hostedPollResult{host: "devbox", at: time.Now(), snapshot: sessioncmd.HostSnapshot{
		Sessions: []sessioncmd.HostSession{{ID: "a1b2c3d4", Name: "index-build", Status: status.Working, Running: true}},
	}})
	for _, entry := range m.rows {
		if entry.hostHead {
			t.Fatalf("a host that answered kept its status row")
		}
	}
	hostedCursor(t, m, "index-build")
}

// A fold persisted by the old hosted section names a key nothing reads now:
// it is dropped on load, so it neither hides the host's sessions nor reads
// as a fold to the fold-all legend.
func TestStaleHostFoldIsDroppedOnLoad(t *testing.T) {
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SetSetting(collapsedSetting, `["host:devbox","backend"]`); err != nil {
		t.Fatal(err)
	}
	collapsed := loadCollapsed(st)
	if collapsed["host:devbox"] || !collapsed["backend"] || len(collapsed) != 1 {
		t.Fatalf("loaded folds = %v, want only backend", collapsed)
	}
}

// ↵ on a hosted row attaches, as it does in the remote browser.
func TestHostedEnterAttaches(t *testing.T) {
	m := hostedRailModel()
	hostedCursor(t, m, "index-build")
	if _, cmd, answered := m.hostedRowAction(keymap.Open); !answered || cmd == nil {
		t.Fatalf("↵ on a hosted row did not attach")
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
