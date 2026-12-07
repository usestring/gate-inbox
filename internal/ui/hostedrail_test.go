package ui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
)

// hostedRailModel is the ordinary shot model plus one linked worker whose
// sessions belong in the rail, and a second host that is only browsed.
func hostedRailModel() *Model {
	m := shotModel()
	m.cfg.Hosts = map[string]config.Host{
		"devbox":      {SSH: "devbox", Rail: true, LaunchTokenFile: "devbox.token"},
		"browse-only": {SSH: "browse-only"},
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
		if entry.isHosted() && entry.sess.Name == name {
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
		if entry.isHosted() {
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
	if got := len(m.hostedRows()); got != 2 {
		t.Fatalf("rows after a failed pass = %d, want the 2 the last good pass drew", got)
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
