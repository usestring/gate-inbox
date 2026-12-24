// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/termseq"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestPreviewSettleDropsStaleGen(t *testing.T) {
	m := &Model{mode: modeList, width: 120, height: 40, previewGen: 3}
	updated, cmd := m.Update(previewSettleMsg{gen: 2})
	m = updated.(*Model)
	if cmd != nil {
		t.Fatal("stale settle should not schedule previewCmd")
	}
	_, cmd = m.Update(previewSettleMsg{gen: 3})
	if cmd != nil {
		t.Fatal("settle without a session row should not capture")
	}
}

func TestPreviewCadenceIsIndependentFromStartupAnimation(t *testing.T) {
	tests := []struct {
		name string
		rows []treeRow
		want time.Duration
	}{
		{"selected starting", []treeRow{{sess: store.Session{Status: status.Starting}}}, previewIntervalLive},
		{"selected working", []treeRow{{sess: store.Session{Status: status.Working}}, {sess: store.Session{Status: status.Starting}}}, previewIntervalLive},
		{"selected idle", []treeRow{{sess: store.Session{Status: status.Idle}}, {sess: store.Session{Status: status.Starting}}}, previewIntervalCalm},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Model{rows: tt.rows}
			if got := m.previewInterval(); got != tt.want {
				t.Fatalf("preview interval = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStartupTickRunsOnlyWhileAStartingRowIsVisible(t *testing.T) {
	m := &Model{}
	if cmd := m.startStartupTick(); cmd != nil {
		t.Fatal("startup tick began without a starting row")
	}
	m.rows = []treeRow{{sess: store.Session{Status: status.Starting}}}
	if cmd := m.startStartupTick(); cmd == nil || !m.startupAnimating {
		t.Fatal("starting row did not begin the startup tick")
	}
	if cmd := m.startStartupTick(); cmd != nil {
		t.Fatal("an active startup tick was scheduled twice")
	}
	m.rows[0].sess.Status = status.Idle
	_, cmd := m.Update(startupTickMsg{})
	if cmd != nil || m.startupAnimating {
		t.Fatal("startup tick kept running after the starting row settled")
	}
}

func TestMoveCursorDebouncesPreview(t *testing.T) {
	m := &Model{
		mode:   modeList,
		width:  120,
		height: 40,
		rows: []treeRow{
			{sess: store.Session{ID: "a", Name: "a"}},
			{sess: store.Session{ID: "b", Name: "b"}},
		},
		cursor: 0,
	}
	cmd := m.moveCursor(1)
	if m.cursor != 1 {
		t.Fatalf("cursor = %d want 1", m.cursor)
	}
	if m.previewGen != 1 {
		t.Fatalf("previewGen = %d want 1", m.previewGen)
	}
	if cmd == nil {
		t.Fatal("move should schedule a settle tick")
	}
	// tea.Tick cmds sleep; invoke the settle path directly for the gen check.
	msg := previewSettleMsg{gen: 1}
	// A second move bumps gen; the first settle is now stale.
	m.moveCursor(-1)
	if m.previewGen != 2 {
		t.Fatalf("previewGen = %d want 2", m.previewGen)
	}
	updated, next := m.Update(msg)
	m = updated.(*Model)
	if next != nil {
		t.Fatal("stale settle after second move must not capture")
	}
	// Fresh settle for the current gen with a session should schedule previewCmd.
	_, next = m.Update(previewSettleMsg{gen: m.previewGen})
	if next == nil {
		t.Fatal("current settle should schedule a capture")
	}
}

// The preview has to follow the pane on its own, without the cursor being
// touched: a manager whose preview only refreshes on selection is a
// screenshot, not a monitor.
func TestPreviewFollowsPaneWithoutCursorMoves(t *testing.T) {
	m := buildModel(t)
	m.conversation = nil
	createSession(t, m, "watcher", t.TempDir(), "")
	m.selectSessionRow(t, "watcher")
	sess := m.sessionRows()[0]

	waitForPane := func(marker string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			// Only the poll cycle runs here; nothing selects or moves.
			m.applyCmd(t, m.refreshCmd())
			if strings.Contains(ansi.Strip(m.preview), marker) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("preview never picked up %q, has:\n%s", marker, ansi.Strip(m.preview))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	if err := m.tmux.SendText(sess.ID, "first-line"); err != nil {
		t.Fatalf("send text: %v", err)
	}
	waitForPane("first-line")

	if err := m.tmux.SendText(sess.ID, "second-line"); err != nil {
		t.Fatalf("send text: %v", err)
	}
	waitForPane("second-line")

	// The frame has to carry it too, not just the model field.
	if view := ansi.Strip(m.frame()); !strings.Contains(view, "second-line") {
		t.Fatalf("frame missing the newest pane content:\n%s", view)
	}
}

func windowSize(t *testing.T, id string) (int, int) {
	t.Helper()
	out, err := tmuxCmd("display-message", "-p", "-t", "gi_"+id,
		"#{window_width} #{window_height}").CombinedOutput()
	if err != nil {
		t.Fatalf("display-message: %v: %s", err, out)
	}
	parts := strings.Fields(string(out))
	if len(parts) != 2 {
		t.Fatalf("unexpected size output %q", out)
	}
	w, _ := strconv.Atoi(parts[0])
	h, _ := strconv.Atoi(parts[1])
	return w, h
}

// Sessions left over from a previous manager run keep that run's window
// size; the first refresh after startup must shrink them to the preview
// panel so their captures fit without a terminal resize.
func TestFirstRefreshResizesExistingSessions(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "leftover", t.TempDir(), "")
	id := m.sessionRows()[0].ID

	// Drift the window as if an older manager had sized it to the terminal.
	if _, err := tmuxCmd("resize-window", "-t", "gi_"+id, "-x", "191", "-y", "55").CombinedOutput(); err != nil {
		t.Fatalf("resize-window: %v", err)
	}

	m.sessionsSized = false
	m.applyCmd(t, m.refreshCmd())
	if w, _ := windowSize(t, id); w != m.previewPaneWidth() {
		t.Fatalf("after first refresh, window width = %d, want %d", w, m.previewPaneWidth())
	}

	// Something other than the manager resizes the previewed window while
	// nobody is looking at it: an attach that handed it back to automatic
	// sizing, a client on another machine. The manager's cache still
	// matches what it asked for, and trusting it left the preview at the
	// other terminal's width -- on a phone, cut off at the right -- until
	// the board's own terminal next changed size.
	if _, err := tmuxCmd("resize-window", "-t", "gi_"+id, "-x", "100", "-y", "30").CombinedOutput(); err != nil {
		t.Fatalf("resize-window: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	if w, h := windowSize(t, id); w != m.previewPaneWidth() || h != m.previewPaneHeight() {
		t.Fatalf("a refresh after the window was resized behind the manager's back left it %dx%d, want the preview's %dx%d",
			w, h, m.previewPaneWidth(), m.previewPaneHeight())
	}
}

// A person attached straight to the previewed session -- a phone that
// opened it full screen -- and typing there keeps the window at their
// terminal's size: the board's own terminal resizing, and every poll pass
// after it, leave it alone rather than cropping them to the preview. Once
// they leave, the next pass pins it back to the preview.
func TestPreviewPinWaitsForAClientViewingTheWindow(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "viewed", t.TempDir(), "")
	id := m.sessionRows()[0].ID
	m.applyCmd(t, m.refreshCmd())
	if w, h := windowSize(t, id); w != m.previewPaneWidth() || h != m.previewPaneHeight() {
		t.Fatalf("previewed window is %dx%d before anyone attached, want %dx%d", w, h, m.previewPaneWidth(), m.previewPaneHeight())
	}

	// The board's own attach path hands the window back to automatic sizing
	// first; the client is a real one, in a nested tmux, so the window
	// takes its size the way a phone's terminal would give it.
	if err := m.tmux.PrepareAttach(id); err != nil {
		t.Fatalf("PrepareAttach: %v", err)
	}
	terminal := tmuxtest.Socket(t, "viewerterm")
	tmuxOnSocket(terminal, "kill-server").Run()
	t.Cleanup(func() { tmuxOnSocket(terminal, "kill-server").Run() })
	attach := "tmux -L " + testSocket + " attach-session -t =gi_" + id
	if out, err := tmuxOnSocket(terminal, "new-session", "-d", "-s", "phone", "-x", "54", "-y", "46", attach).CombinedOutput(); err != nil {
		t.Fatalf("attach viewer: %v: %s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	viewerW, viewerH := windowSize(t, id)
	for viewerW != 54 {
		if time.Now().After(deadline) {
			t.Fatalf("the viewer never sized the window, it is %dx%d", viewerW, viewerH)
		}
		time.Sleep(20 * time.Millisecond)
		viewerW, viewerH = windowSize(t, id)
	}
	// Connecting is not use: the viewer holds the window once it types,
	// past the seconds its attach takes to settle.
	time.Sleep(3 * time.Second)
	if out, err := tmuxOnSocket(terminal, "send-keys", "-t", "=phone:", "-l", "x").CombinedOutput(); err != nil {
		t.Fatalf("type on the viewer: %v: %s", err, out)
	}
	time.Sleep(200 * time.Millisecond)

	m.resizeWindow(t, m.width+20, m.height+5)
	for i := 0; i < 3; i++ {
		m.applyCmd(t, m.refreshCmd())
		if w, h := windowSize(t, id); w != viewerW || h != viewerH {
			t.Fatalf("pass %d resized the window under its viewer to %dx%d, the viewer's terminal is %dx%d", i, w, h, viewerW, viewerH)
		}
	}

	if err := tmuxOnSocket(terminal, "kill-server").Run(); err != nil {
		t.Fatalf("detach viewer: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		m.applyCmd(t, m.refreshCmd())
		w, h := windowSize(t, id)
		if w == m.previewPaneWidth() && h == m.previewPaneHeight() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the window stayed %dx%d after its viewer left, want the preview's %dx%d", w, h, m.previewPaneWidth(), m.previewPaneHeight())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A WindowSizeMsg carrying the current size (as a tmux-attach resume does)
// skips the per-session tmux resize; a real size change still applies it.
func TestUnchangedWindowSizeSkipsResize(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "sized", t.TempDir(), "")
	id := m.sessionRows()[0].ID

	// Drift the session window away from the manager size behind its back.
	if _, err := tmuxCmd("resize-window", "-t", "gi_"+id, "-x", "100", "-y", "30").CombinedOutput(); err != nil {
		t.Fatalf("resize-window: %v", err)
	}

	// Same size as the model: the resume case, which must not touch sessions.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
	*m = *updated.(*Model)
	if w, h := windowSize(t, id); w != 100 || h != 30 {
		t.Fatalf("unchanged size should skip resize, session is %dx%d, want 100x30", w, h)
	}

	// A real resize propagates the preview panel box to the session.
	m.resizeWindow(t, 150, 45)
	wantW, wantH := m.previewPaneWidth(), m.previewPaneHeight()
	if w, h := windowSize(t, id); w != wantW || h != wantH {
		t.Fatalf("changed size should resize session, got %dx%d, want %dx%d", w, h, wantW, wantH)
	}
}

func TestRebuildRowsNestsChildrenUnderParent(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "coder", dir, "backend")
	agent := m.sessionRows()[0]
	child := store.Session{
		ID: "sh1", Name: "term-one", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: agent.ID, Status: status.Idle,
	}
	if err := m.store.CreateSession(child); err != nil {
		t.Fatalf("child: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())

	var names []string
	var depths []int
	for _, row := range m.rows {
		if row.isGroup {
			continue
		}
		names = append(names, row.sess.Name)
		depths = append(depths, row.depth)
	}
	if len(names) < 2 || names[0] != "coder" || names[1] != "term-one" {
		t.Fatalf("order = %v", names)
	}
	if depths[1] != depths[0]+1 {
		t.Fatalf("depths = %v", depths)
	}
}

func TestSearchMatchingChildKeepsParent(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "coder", dir, "backend")
	agent := m.sessionRows()[0]
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "ssh-prod", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: agent.ID, Status: status.Idle,
	}); err != nil {
		t.Fatalf("child: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.search = "ssh-prod"
	m.rebuildRows()
	names := []string{}
	for _, row := range m.rows {
		if !row.isGroup {
			names = append(names, row.sess.Name)
		}
	}
	if !strings.Contains(strings.Join(names, ","), "coder") || !strings.Contains(strings.Join(names, ","), "ssh-prod") {
		t.Fatalf("search dropped parent: %v", names)
	}
}

func TestSearchCarriedParentKeepsStoreOrder(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "carrier", dir, "backend")
	carrier := m.sessionRows()[0]
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "ssh-prod", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: carrier.ID, Status: status.Idle,
	}); err != nil {
		t.Fatalf("child: %v", err)
	}
	createSession(t, m, "ssh-runner", dir, "backend")
	m.applyCmd(t, m.refreshCmd())
	m.search = "ssh"
	m.rebuildRows()
	names := []string{}
	for _, row := range m.rows {
		if !row.isGroup {
			names = append(names, row.sess.Name)
		}
	}
	want := []string{"carrier", "ssh-prod", "ssh-runner"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", names, want)
	}
}

func TestOrphanParentIDPaintsUnnested(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	if err := m.store.CreateSession(store.Session{
		ID: "gone", Name: "parent", Tool: "claude", Cwd: dir,
		Group: "backend", Status: status.Idle,
	}); err != nil {
		t.Fatalf("parent: %v", err)
	}
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "loose", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: "gone", Status: status.Idle,
	}); err != nil {
		t.Fatalf("orphan: %v", err)
	}
	if err := m.store.Delete("gone"); err != nil {
		t.Fatalf("delete parent: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	for _, row := range m.rows {
		if !row.isGroup && row.sess.Name == "loose" && row.depth == 1 {
			return
		}
	}
	t.Fatalf("orphan should sit un-nested in backend: %+v", m.rows)
}

// A terminal a child agent opens hangs under that child, two levels down.
// The tree used to walk one level of children and paint anything deeper
// loose in its group, as if nobody owned it.
func TestTerminalUnderChildAgentNestsUnderIt(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	for _, sess := range []store.Session{
		{ID: "mgr", Name: "manager", Tool: "claude", Cwd: dir, Group: "backend", Status: status.Idle},
		{ID: "kid", Name: "worker", Tool: "claude", Cwd: dir, Group: "backend", ParentID: "mgr", Status: status.Idle},
	} {
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatalf("%s: %v", sess.Name, err)
		}
	}
	if err := m.store.CreateSessionLeaf(store.Session{
		ID: "sh1", Name: "terminal-worker", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: "kid", Status: status.Idle,
	}); err != nil {
		t.Fatalf("terminal: %v", err)
	}
	m.setChildrenFolded("mgr", false)
	m.applyCmd(t, m.refreshCmd())
	var got []string
	for _, row := range m.rows {
		if row.isSession() {
			got = append(got, fmt.Sprintf("%s@%d", row.sess.Name, row.depth))
		}
	}
	want := []string{"manager@1", "worker@2", "terminal-worker@3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rows = %v, want %v", got, want)
	}

	// With the fold left undecided, the cursor on the terminal opens every
	// fold above it, not only its parent's.
	m.selectSessionRow(t, "terminal-worker")
	m.clearChildFold("mgr")
	m.rebuildRows()
	got = nil
	for _, row := range m.rows {
		if row.isSession() {
			got = append(got, fmt.Sprintf("%s@%d", row.sess.Name, row.depth))
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("cursor rows = %v, want %v", got, want)
	}

	m.search = "terminal-worker"
	m.rebuildRows()
	got = nil
	for _, row := range m.rows {
		if row.isSession() {
			got = append(got, fmt.Sprintf("%s@%d", row.sess.Name, row.depth))
		}
	}
	want = []string{"manager@0", "worker@1", "terminal-worker@2"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("search rows = %v, want %v", got, want)
	}
}

func TestArchiveViewShowsNestedShellWhenParentLive(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "coder", dir, "backend")
	agent := m.sessionRows()[0]
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "old-term", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: agent.ID, Status: status.Idle,
	}); err != nil {
		t.Fatalf("child: %v", err)
	}
	if err := m.store.SetArchived("sh1", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	m.showArchived = true
	m.applyCmd(t, m.refreshCmd())
	var names []string
	for _, row := range m.rows {
		if !row.isGroup {
			names = append(names, row.sess.Name)
		}
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "old-term") {
		t.Fatalf("archived nested shell missing: %v", names)
	}
	if strings.Contains(joined, "coder") {
		t.Fatalf("live parent leaked into archive view: %v", names)
	}
}

func TestStatusFilterHoldsNestedIdleShell(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "coder", dir, "backend")
	agent := m.sessionRows()[0]
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "term-hold", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: agent.ID, Status: status.Idle,
	}); err != nil {
		t.Fatalf("child: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "term-hold")
	updated, cmd := m.handleKey(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = updated.(*Model)
	if cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !strings.Contains(strings.Join(sessionNames(m), ","), "term-hold") {
		t.Fatalf("held nested shell dropped: %v", sessionNames(m))
	}
	sess, ok := m.selected()
	if !ok || sess.Name != "term-hold" {
		t.Fatalf("cursor left the held shell: %+v %v", sess, ok)
	}
}

func TestUnlistedParentsLeaveChildrenInStoreOrder(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "first", dir, "backend")
	createSession(t, m, "second", dir, "backend")
	rows := m.sessionRows()
	for i, parent := range rows {
		child := store.Session{
			ID: "sh" + strconv.Itoa(i), Name: "term-" + strconv.Itoa(i), Tool: "terminal",
			Cwd: dir, Group: "backend", ParentID: parent.ID, Status: status.Idle,
		}
		if err := m.store.CreateSession(child); err != nil {
			t.Fatalf("child %d: %v", i, err)
		}
	}
	for _, parent := range rows {
		// An archive ends the pane before it files the row.
		if err := m.tmux.Kill(parent.ID); err != nil {
			t.Fatalf("kill %s: %v", parent.ID, err)
		}
		if err := m.store.SetArchived(parent.ID, true); err != nil {
			t.Fatalf("archive %s: %v", parent.ID, err)
		}
	}
	m.applyCmd(t, m.refreshCmd())
	var names []string
	for _, row := range m.rows {
		if !row.isGroup {
			names = append(names, row.sess.Name)
			if row.depth != 1 {
				t.Fatalf("%s painted nested: depth %d", row.sess.Name, row.depth)
			}
		}
	}
	want := []string{"term-0", "term-1"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", names, want)
	}
}

func TestSearchMatchingArchivedChildDoesNotHoistLiveParent(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "coder", dir, "backend")
	agent := m.sessionRows()[0]
	if err := m.store.CreateSession(store.Session{
		ID: "sh1", Name: "ssh-old", Tool: "terminal", Cwd: dir,
		Group: "backend", ParentID: agent.ID, Status: status.Idle,
	}); err != nil {
		t.Fatalf("child: %v", err)
	}
	if err := m.store.SetArchived("sh1", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	m.showArchived = true
	m.applyCmd(t, m.refreshCmd())
	m.search = "ssh-old"
	m.rebuildRows()
	var names []string
	for _, row := range m.rows {
		if !row.isGroup {
			names = append(names, row.sess.Name)
		}
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "ssh-old") {
		t.Fatalf("archived child missing: %v", names)
	}
	if strings.Contains(joined, "coder") {
		t.Fatalf("search hoisted live parent into archive view: %v", names)
	}
}

// Focus is somebody watching the pane right now, so its cadence is decided by
// what the operator is doing and never by what the session's status says.
//
// This test used to assert that focus always polled at the list's live rate,
// 300ms. That rate is gone from focus mode: a pane being typed into is
// sampled at focusIntervalActive and one left alone falls back to
// focusIntervalIdle -- see focusecho.go. What survives, and is what the test
// was really protecting, is that a focused session is never slowed down for
// being idle the way a listed one is. An agent waiting on a human is exactly
// the session somebody is most likely to be typing into.
func TestFocusCadenceIgnoresSessionStatus(t *testing.T) {
	for _, state := range []string{status.Idle, status.Waiting, status.Errored, status.Working, status.Starting} {
		m := &Model{mode: modeFocus, rows: []treeRow{{sess: store.Session{Status: state}}}}
		m.noteFocusActivity()
		if got := m.previewInterval(); got != focusIntervalActive {
			t.Fatalf("focused on a %s session while typing: interval = %v, want %v", state, got, focusIntervalActive)
		}
		// Left alone, it backs off -- but to the focused idle rate, not to
		// the rate a listed idle session gets.
		m.focusActiveAt = time.Now().Add(-focusActiveFor - time.Millisecond)
		if got := m.previewInterval(); got != focusIntervalIdle {
			t.Fatalf("focused on an untouched %s session: interval = %v, want %v", state, got, focusIntervalIdle)
		}
	}
	m := &Model{mode: modeFocus}
	m.noteFocusActivity()
	if got := m.previewInterval(); got != focusIntervalActive {
		t.Fatalf("focused with no row selected: interval = %v, want %v", got, focusIntervalActive)
	}
	// The point of the whole split: even an abandoned focused pane is
	// sampled faster than a listed idle one, because it is still on screen.
	if focusIntervalIdle >= previewIntervalCalm {
		t.Fatalf("a focused idle pane (%v) is sampled no faster than a listed idle one (%v)",
			focusIntervalIdle, previewIntervalCalm)
	}

	outside := []struct {
		state string
		want  time.Duration
	}{
		{status.Idle, previewIntervalCalm},
		{status.Waiting, previewIntervalCalm},
		{status.Errored, previewIntervalCalm},
		{status.Working, previewIntervalLive},
		{status.Starting, previewIntervalLive},
	}
	for _, tt := range outside {
		m := &Model{mode: modeList, rows: []treeRow{{sess: store.Session{Status: tt.state}}}}
		if got := m.previewInterval(); got != tt.want {
			t.Fatalf("listing a %s session: interval = %v, want %v", tt.state, got, tt.want)
		}
	}
}

// A reattach delivers the size unchanged, and it can arrive on a terminal
// that has never seen our backdrop -- a fresh SSH client picking the session
// back up. The resume must re-assert the background and force a full redraw,
// or the new terminal's own colour stays wherever the diffed frame had
// nothing to rewrite.
func TestUnchangedWindowSizeRepaintsTheBackdrop(t *testing.T) {
	m := buildModel(t)

	origTheme, origMode := current, backdropMode
	t.Cleanup(func() { applyTheme(origTheme); setBackdropMode(origMode) })
	applyTheme(themes[themeIndex("oled")])
	setBackdropMode(backdropSync)

	origOut := termseq.Out
	var sink strings.Builder
	termseq.Out = &sink
	t.Cleanup(func() { termseq.Out = origOut })

	updated, cmd := m.Update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
	*m = *updated.(*Model)

	if !strings.Contains(sink.String(), "]11;"+current.Bg) {
		t.Fatalf("resume emitted %q, want an OSC 11 carrying %s", sink.String(), current.Bg)
	}
	if cmd == nil {
		t.Fatal("resume forced no repaint")
	}
	if got := cmd(); got != tea.ClearScreen() {
		t.Fatalf("resume returned %T, want a full-screen clear", got)
	}
}

// The launch paths that run without a manager read the box out of the
// store, so the manager has to keep it current there.
func TestRefreshPublishesThePaneSize(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "sized", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	width, height, err := m.store.PaneSize()
	if err != nil {
		t.Fatalf("pane size: %v", err)
	}
	if width != m.previewPaneWidth() || height != m.previewPaneHeight() {
		t.Fatalf("published %dx%d, want %dx%d", width, height, m.previewPaneWidth(), m.previewPaneHeight())
	}

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 150, Height: 45})
	*m = *updated.(*Model)
	width, height, err = m.store.PaneSize()
	if err != nil {
		t.Fatalf("pane size after resize: %v", err)
	}
	if width != m.previewPaneWidth() || height != m.previewPaneHeight() {
		t.Fatalf("after a resize published %dx%d, want %dx%d", width, height, m.previewPaneWidth(), m.previewPaneHeight())
	}
}
