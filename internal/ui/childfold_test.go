package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// childModel is a parent that fanned out: three children in one group, plus
// an unrelated session to prove the fold reaches only the lineage it is
// about. Nothing here starts tmux — a fold, a badge and a queue order all
// have to be provable without a terminal.
func childModel(t testing.TB) *Model {
	t.Helper()
	m := &Model{
		width: 120, height: 34, mode: modeList,
		collapsed:  map[string]bool{},
		groups:     []string{"research"},
		groupPaths: map[string]string{"research": "/repos"},
		split:      splitState{ratio: defaultSplitRatio},
		preview:    previewSample,
	}
	m.cfg.Tools = map[string]config.Tool{"claude": {}}
	m.sessions = []store.Session{
		childSess("p1", "worker", "research", "", status.Working, time.Hour),
		childSess("c1", "probe-one", "research", "p1", status.Working, 50*time.Minute),
		childSess("c2", "probe-two", "research", "p1", status.Waiting, 40*time.Minute),
		childSess("c3", "probe-three", "research", "p1", status.Finished, 30*time.Minute),
		childSess("s9", "unrelated", "research", "", status.Idle, 20*time.Minute),
	}
	m.rebuildRows()
	return m
}

func childSess(id, name, group, parent, st string, age time.Duration) store.Session {
	now := time.Now()
	return store.Session{
		ID: id, Name: name, Group: group, ParentID: parent,
		Tool: "claude", Status: st, Cwd: "/repos/checkout",
		CreatedAt: now.Add(-age), LastStatusAt: now.Add(-age),
	}
}

// rowIDs is the session rows in order, so a test asserts a shape rather than
// an index nobody can read.
func rowIDs(m *Model) []string {
	var ids []string
	for _, row := range m.rows {
		if row.isSession() {
			ids = append(ids, row.sess.ID)
		}
	}
	return ids
}

func joined(ids []string) string { return strings.Join(ids, ",") }

func TestChildrenAreFoldedUntilSomebodySaysOtherwise(t *testing.T) {
	m := childModel(t)
	if got := joined(rowIDs(m)); got != "p1,s9" {
		t.Fatalf("rows = %q, want the parent and its sibling only: children fold by default", got)
	}
}

func TestUnfoldingAParentDrawsItsChildrenUnderIt(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", false)
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "p1,c1,c2,c3,s9" {
		t.Fatalf("rows = %q, want the children in creation order under their parent", got)
	}
	parentDepth := -1
	for _, row := range m.rows {
		if row.isSession() && row.sess.ID == "p1" {
			parentDepth = row.depth
		}
	}
	for _, row := range m.rows {
		if row.isSession() && row.sess.ParentID == "p1" && row.depth != parentDepth+1 {
			t.Fatalf("child %s drew at depth %d, want %d: one step in from its parent",
				row.sess.ID, row.depth, parentDepth+1)
		}
	}
}

func TestFoldingAParentAgainTakesTheChildrenBack(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", false)
	m.rebuildRows()
	m.setChildrenFolded("p1", true)
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "p1,s9" {
		t.Fatalf("rows = %q, want the children folded away again", got)
	}
}

// Arriving on a child from triage is the case: the queue opens the branch
// it has to hand over a child at a time, the cursor lands on that child, and
// leaving the queue must not fold the row the cursor is standing on out from
// under it.
func TestAChildUnderTheCursorUnfoldsItsParent(t *testing.T) {
	m := childModel(t)
	m.cfg.Delivery.ChildDialogs = new(false)
	m.triage = true
	m.rebuildRows()
	if !selectRowByID(m, "c2") {
		t.Fatal("triage did not draw the child it has to hand over")
	}
	m.triage = false
	m.rebuildRows()
	if got := joined(rowIDs(m)); !strings.Contains(got, "c2") {
		t.Fatalf("rows = %q, want the selected child still on screen", got)
	}
}

// selectRowByID puts the cursor on a session row, reporting whether it found
// one to put it on.
func selectRowByID(m *Model, id string) bool {
	for i, row := range m.rows {
		if row.isSession() && row.sess.ID == id {
			m.cursor = i
			return true
		}
	}
	return false
}

// The fold is a decision, so it outranks the cursor: a parent explicitly
// folded stays folded even while the cursor is on one of its children, or
// the fold key would be a door that will not shut.
func TestAnExplicitFoldOutranksTheCursor(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", true)
	m.railCursorSess = "c2"
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "p1,s9" {
		t.Fatalf("rows = %q, want the explicit fold to hold", got)
	}
}

func TestChildFoldsSurviveThroughTheCollapsedSet(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", false)
	if _, ok := m.collapsed[childFoldPrefix+"p1"]; !ok {
		t.Fatal("child fold is not in the collapsed set, so it cannot be persisted with the group folds")
	}
	if m.collapsed["research"] {
		t.Fatal("folding a parent's children folded its group")
	}
}

func TestChildBadgeCountsByStatus(t *testing.T) {
	m := childModel(t)
	got := m.childBadgeText("p1", 0)
	want := childGlyph + "3 · 1" + statusGlyph(status.Working) + " 1" +
		statusGlyph(status.Waiting) + " 1" + statusGlyph(status.Finished)
	if got != want {
		t.Fatalf("childBadgeText = %q, want %q", got, want)
	}
}

func TestChildBadgeCountsArchivedChildrenSeparately(t *testing.T) {
	m := childModel(t)
	if got := m.childBadgeText("p1", 2); !strings.HasSuffix(got, "(+2 done)") {
		t.Fatalf("childBadgeText = %q, want a trailing (+2 done)", got)
	}
}

// An archived child is not a live one: counting it twice would make the badge
// grow every time the sweep ran.
func TestChildBadgeLeavesArchivedRowsOutOfTheLiveCount(t *testing.T) {
	m := childModel(t)
	m.sessions[1].Archived = true
	if got := m.childBadgeText("p1", 1); !strings.HasPrefix(got, childGlyph+"2 ") {
		t.Fatalf("childBadgeText = %q, want a live count of 2", got)
	}
}

func TestChildBadgeIsEmptyForASessionThatSpawnedNothing(t *testing.T) {
	m := childModel(t)
	if got := m.childBadgeText("s9", 0); got != "" {
		t.Fatalf("childBadgeText = %q, want nothing on a session with no children", got)
	}
}

// The rows are the summary once they are drawn, so the count comes off.
func TestTheBadgeGivesWayToTheRowsItSummarises(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", false)
	m.rebuildRows()
	if got, _ := m.childBadge("p1", 80); ansi.Strip(got) != badgeGap+"▾" {
		t.Fatalf("badge on an unfolded parent = %q, want the ▾ alone: the rows under it are the count", ansi.Strip(got))
	}
	m.archivedChildren = map[string]int{"p1": 2}
	if got, _ := m.childBadge("p1", 80); !strings.Contains(got, "(+2 done)") {
		t.Fatalf("badge = %q, want it to still report the archived children", got)
	}
}

// With no room the count goes, and the arrow is drawn anyway: it reports
// the cells it is short, which the row takes back from the name.
func TestChildBadgeKeepsItsArrowWhenTheRowHasNoRoom(t *testing.T) {
	m := childModel(t)
	got, short := m.childBadge("p1", 2)
	if ansi.Strip(got) != badgeGap+"▸" {
		t.Fatalf("badge with no room = %q, want the arrow alone", ansi.Strip(got))
	}
	if short != 1 {
		t.Fatalf("short = %d, want 1: the arrow takes three cells and the row had two", short)
	}
}

// The queue is the one place a child must never be buried: a parent still
// working while its child sits on a question has to rise to the question.
func TestTriageLiftsAParentToItsWaitingChild(t *testing.T) {
	parent := childSess("p1", "worker", "research", "", status.Working, time.Hour)
	waiting := childSess("c1", "probe", "research", "p1", status.Waiting, 30*time.Minute)
	idle := childSess("s9", "other", "research", "", status.Idle, 2*time.Hour)
	queue := []store.Session{idle, parent}
	kids := map[string][]store.Session{"p1": {waiting}}
	(&Model{}).sortTriageWithChildren(queue, kids)
	if queue[0].ID != "p1" {
		t.Fatalf("queue leads with %s, want the parent of the waiting child", queue[0].ID)
	}
}

// A delegating parent is itself waiting — on its children. When a child
// finishes, that result is ready in the child's pane while the parent is
// still blocked on it, so the branch lifts at the parent's tier and the
// finished child is handed over directly. A merely working parent keeps
// the quiet rule: its finished child reports to it in its own turn.
func TestTriageLiftsADelegatingParentToItsFinishedChild(t *testing.T) {
	for _, tc := range []struct {
		name        string
		parentState string
		want        []string
	}{
		{"delegating", status.Delegating, []string{"android-child", "asking"}},
		{"working", status.Working, []string{"asking"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := smartSess("mic-parent", tc.parentState, 20*time.Minute)
			parent.Priority = priority.High
			child := smartSess("android-child", status.Finished, 15*time.Minute)
			child.ParentID, child.SpawnedBy = parent.ID, parent.ID
			m := smartFleet(t, parent, child, smartSess("asking", status.Waiting, 30*time.Minute))
			m.reviewQueue = true
			m.triageContent = triageContentSessions
			ask := reviewAsk(326, time.Minute)
			ask.OriginSessionID = child.ID
			m.reviews = []store.ReviewRequest{ask}
			m.rebuildRows()
			if got := drainOrder(m); !slices.Equal(got, tc.want) {
				t.Fatalf("drain = %v, want %v", got, tc.want)
			}
		})
	}
}

// Without a child needing anything, the parent keeps its own tier: the lift
// must not promote every parent on the board.
func TestTriageLeavesAParentWhoseChildrenAreQuiet(t *testing.T) {
	parent := childSess("p1", "worker", "research", "", status.Working, time.Hour)
	working := childSess("c1", "probe", "research", "p1", status.Working, 30*time.Minute)
	idle := childSess("s9", "other", "research", "", status.Idle, 2*time.Hour)
	queue := []store.Session{parent, idle}
	kids := map[string][]store.Session{"p1": {working}}
	(&Model{}).sortTriageWithChildren(queue, kids)
	if queue[0].ID != "s9" {
		t.Fatalf("queue leads with %s, want the idle session: idle outranks working", queue[0].ID)
	}
}

// Triage folds a quiet branch until the operator asks for it, by the same
// key and the same decision as the list.
func TestTriageUnfoldsAParentOnDemand(t *testing.T) {
	m := childModel(t)
	m.sessions[2].Status = status.Finished
	m.triage = true
	m.rebuildRows()
	m.setChildrenFolded("p1", false)
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "s9,p1,c1,c2,c3" {
		t.Fatalf("rows = %q, want the children the operator asked for", got)
	}
}

func TestSearchDrawsChildrenThroughAFold(t *testing.T) {
	m := childModel(t)
	m.setChildrenFolded("p1", true)
	m.search = "probe"
	m.rebuildRows()
	if got := joined(rowIDs(m)); !strings.Contains(got, "c1") {
		t.Fatalf("search rows = %q, want the matching children drawn through the fold", got)
	}
}

// The queue is read the same way the list is: a fan-out that needs nobody is
// one row with its count, not five rows between the parent and the next
// thing waiting on a person.
func TestTriageFoldsAQuietFanOut(t *testing.T) {
	m := childModel(t)
	m.sessions[2].Status = status.Finished
	m.triage = true
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "s9,p1" {
		t.Fatalf("rows = %q, want the parent and the unrelated session only", got)
	}
	if got, _ := m.childBadge("p1", 80); !strings.Contains(got, childGlyph) {
		t.Fatal("a folded triage parent carried no badge, so its fan-out was invisible")
	}
}

// The branch the queue has to walk child by child is the one branch it keeps
// open: a waiting child its parent cannot answer for is a queue entry of its
// own, and folding it away would leave the drain nothing to offer.
func TestTriageOpensTheBranchItHandsOver(t *testing.T) {
	m := childModel(t)
	m.cfg.Delivery.ChildDialogs = new(false)
	m.triage = true
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "p1,c1,c2,c3,s9" {
		t.Fatalf("rows = %q, want the branch the queue hands over drawn out", got)
	}
}

// A parent that died mid-fan-out leaves its finished children as the
// operator's: they are queued on their own, so the branch stays open.
func TestTriageKeepsADeadParentsFinishedChildrenOnScreen(t *testing.T) {
	m := childModel(t)
	m.sessions[0].Status = status.Dead
	m.triage = true
	m.rebuildRows()
	if got := joined(rowIDs(m)); got != "p1,c1,c2,c3,s9" {
		t.Fatalf("rows = %q, want the orphaned children still queue entries", got)
	}
}

// A fold saved while browsing is a reading preference, not a say over the
// queue: the drain visits drawn rows only, so a saved fold over a branch it
// hands over child by child would skip that question silently.
func TestTriageOpensAHandedOverBranchThroughASavedFold(t *testing.T) {
	for name, setup := range map[string]func(m *Model){
		"relays off":  func(m *Model) { m.cfg.Delivery.ChildDialogs = new(false) },
		"dead parent": func(m *Model) { m.sessions[0].Status = status.Dead },
	} {
		m := childModel(t)
		setup(m)
		m.setChildrenFolded("p1", true)
		m.triage = true
		m.rebuildRows()
		if got := joined(rowIDs(m)); got != "p1,c1,c2,c3,s9" {
			t.Fatalf("%s: rows = %q, want the branch drawn through the saved fold", name, got)
		}
	}
}

// F's direction is decided by whether anything is open, and an unfolded
// parent counts: without this arm F would read a board as fully collapsed
// and only ever shut.
func TestFoldAllSeesAnUnfoldedParent(t *testing.T) {
	m := childModel(t)
	// The group has to be folded first, or its own arm answers for the
	// board and the child fold is never reached.
	m.collapsed["research"] = true
	if !m.allFoldsCollapsed() {
		t.Fatal("a board with everything folded did not read as collapsed")
	}
	m.setChildrenFolded("p1", false)
	if m.allFoldsCollapsed() {
		t.Fatal("an unfolded parent read as fully collapsed, so F would only ever shut")
	}
}

// A terminal under a session is that session's own shell, opened with T and
// expected on screen. Folding it away broke every existing test that spawns
// one and looks for the cursor on it.
func TestShellsUnderASessionNeverFoldAway(t *testing.T) {
	m := childModel(t)
	m.cfg.Tools["terminal"] = config.Tool{Shell: true}
	shell := childSess("sh1", "term-one", "research", "p1", status.Idle, 10*time.Minute)
	shell.Tool = "terminal"
	m.sessions = append(m.sessions, shell)
	m.rebuildRows()
	if got := joined(rowIDs(m)); !strings.Contains(got, "sh1") {
		t.Fatalf("rows = %q, want the shell drawn through the fold", got)
	}
	if strings.Contains(joined(rowIDs(m)), "c1") {
		t.Fatalf("rows = %q, want the spawned agents still folded", joined(rowIDs(m)))
	}
}

// A session whose only child is its own shell has not fanned out, so it
// carries no summary and nothing to fold.
func TestASessionWithOnlyAShellHasNothingToFold(t *testing.T) {
	m := childModel(t)
	m.cfg.Tools["terminal"] = config.Tool{Shell: true}
	shell := childSess("sh1", "term-one", "research", "s9", status.Idle, 10*time.Minute)
	shell.Tool = "terminal"
	m.sessions = append(m.sessions, shell)
	if m.hasChildren("s9") {
		t.Fatal("a session with only a shell reads as foldable")
	}
	if got := m.childBadgeText("s9", 0); got != "" {
		t.Fatalf("childBadgeText = %q, want no badge for a shell", got)
	}
}

// A lifted parent is standing in for a child, so it queues on that child's
// wait. Ordering it by its own LastStatusAt would rank the question by how
// long the parent had been working, which is nobody's wait.
func TestTriageOrdersALiftedParentByItsChildsWait(t *testing.T) {
	// Parent A has been working for four hours but its child has only just
	// asked; parent B has been working ten minutes and its child asked an
	// hour ago. B's question is the older one and goes first.
	parentA := childSess("pa", "older-parent", "research", "", status.Working, 4*time.Hour)
	kidA := childSess("ka", "fresh-question", "research", "pa", status.Waiting, time.Minute)
	parentB := childSess("pb", "newer-parent", "research", "", status.Working, 10*time.Minute)
	kidB := childSess("kb", "old-question", "research", "pb", status.Waiting, time.Hour)
	queue := []store.Session{parentA, parentB}
	kids := map[string][]store.Session{"pa": {kidA}, "pb": {kidB}}
	(&Model{}).sortTriageWithChildren(queue, kids)
	if queue[0].ID != "pb" {
		t.Fatalf("queue leads with %s, want pb: its child has been waiting longest", queue[0].ID)
	}
}

// The 60-column list is the default at a 200-column terminal, and a long
// name and the badges beside it can fill it on their own. The fan-out must
// still be countable there: the badge gives up its breakdown, not its existence.
func TestChildBadgeDegradesToTheCountBeforeItIsDropped(t *testing.T) {
	m := childModel(t)
	full := m.childBadgeText("p1", 0)
	room := lipgloss.Width(full) - 1 + lipgloss.Width(badgeGap+"▸ ")
	badge, _ := m.childBadge("p1", room)
	got := ansi.Strip(badge)
	want := badgeGap + "▸ " + childGlyph + "3"
	if got != want {
		t.Fatalf("childBadge at %d cells = %q, want the bare count %q", room, got, want)
	}
}

// Down to the narrowest room that fits it, the count is still there.
func TestChildBadgeKeepsTheCountAtItsNarrowest(t *testing.T) {
	m := childModel(t)
	want := badgeGap + "▸ " + childGlyph + "3"
	badge, _ := m.childBadge("p1", lipgloss.Width(want))
	got := ansi.Strip(badge)
	if got != want {
		t.Fatalf("childBadge at its narrowest = %q, want %q", got, want)
	}
}

// Every other badge on the row wears a two-cell gap. Without it the badge
// before it ran straight into the arrow: "40s↳1".
func TestChildBadgeWearsTheBadgeGap(t *testing.T) {
	m := childModel(t)
	badge, _ := m.childBadge("p1", 80)
	got := ansi.Strip(badge)
	if !strings.HasPrefix(got, badgeGap) {
		t.Fatalf("childBadge = %q, want it to open with the badge gap", got)
	}
	if strings.HasPrefix(strings.TrimPrefix(got, badgeGap), " ") {
		t.Fatalf("childBadge = %q, want exactly one gap", got)
	}
}

// The ladder sheds the breakdown before the archived tally, and the count
// outlives both.
func TestChildBadgeLadderGivesGroundInOrder(t *testing.T) {
	m := childModel(t)
	m.archivedChildren = map[string]int{"p1": 2}
	ladder := m.childBadgeLadder("p1")
	if len(ladder) < 2 {
		t.Fatalf("ladder = %v, want more than one rung", ladder)
	}
	if !strings.Contains(ladder[0], "(+2 done)") || !strings.Contains(ladder[0], statusGlyph(status.Waiting)) {
		t.Fatalf("widest rung = %q, want the full form", ladder[0])
	}
	last := ladder[len(ladder)-1]
	if last != childGlyph+"3" {
		t.Fatalf("narrowest rung = %q, want the bare count", last)
	}
	for i := 1; i < len(ladder); i++ {
		if lipgloss.Width(ladder[i]) >= lipgloss.Width(ladder[i-1]) {
			t.Fatalf("ladder does not narrow: %q then %q", ladder[i-1], ladder[i])
		}
	}
}

// The child badge has to survive on a session row at sixty columns, the
// default list width: a folded fan-out must not be invisible.
func TestASixtyColumnRowCarriesTheChildBadge(t *testing.T) {
	m := childModel(t)
	m.width = 60
	m.rebuildRows()
	var row string
	for i, entry := range m.rows {
		if entry.isSession() && entry.sess.ID == "p1" {
			row = ansi.Strip(m.renderTreeRow(entry, false, 60, i, panelHex()))
			break
		}
	}
	if row == "" {
		t.Fatal("no parent row rendered")
	}
	if !strings.Contains(row, childGlyph) {
		t.Fatalf("row = %q, want the child badge: a folded fan-out must not be invisible", row)
	}
	at := strings.Index(row, childGlyph)
	if at > 0 && row[at-1] != ' ' {
		t.Fatalf("row = %q, want a separator before the child badge", row)
	}
}

func TestDepthCapFlattensADeeperLineage(t *testing.T) {
	if childDepthCap != 3 {
		t.Fatalf("childDepthCap = %d, want 3", childDepthCap)
	}
}

// The one key that hides and extends the whole tree, pressed the way an
// operator presses it. It was bound to nothing for a year, so the fold existed
// and could not be reached from the list without going to the key map first.
func TestFoldAllIsOnAKeyInTheList(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	parent := seedSession(t, m.store, store.Session{ID: "parent01", Name: "parent", Status: status.Working, Cwd: dir})
	seedSession(t, m.store, store.Session{ID: "kid01", Name: "kid-one", ParentID: parent.ID, SpawnedBy: parent.ID, Status: status.Working, Cwd: dir})
	seedSession(t, m.store, store.Session{ID: "kid02", Name: "kid-two", ParentID: parent.ID, SpawnedBy: parent.ID, Status: status.Working, Cwd: dir})
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "parent")

	key := m.km().Key(keymap.ContextList, keymap.FoldAll)
	if key != "F" {
		t.Fatalf("fold_all answers on %q, want F under the list", key)
	}
	if got := joined(rowIDs(m)); got != "parent01" {
		t.Fatalf("rows = %q, want the children folded away to begin with", got)
	}

	press := func() []string {
		updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'F', Text: "F"})
		*m = *updated.(*Model)
		m.rebuildRows()
		return rowIDs(m)
	}
	if got := joined(press()); got != "parent01,kid01,kid02" {
		t.Fatalf("F left rows = %q, want the fan-out unfolded", got)
	}
	if got := joined(press()); got != "parent01" {
		t.Fatalf("F again left rows = %q, want the fan-out folded back", got)
	}
}

// A parent with folded children shows its arrow at every rail width and in
// both densities, however long its name: the count and the meta give way
// first, then the name gives up the arrow's cells. Without the arrow a fan-out
// is invisible and nothing on screen says it can be opened.
func TestAFoldedParentKeepsItsArrowAtEveryWidth(t *testing.T) {
	for _, stacked := range []bool{false, true} {
		m := childModel(t)
		m.comfortableRows = stacked
		m.sessions[0].Name = "a-parent-session-whose-name-runs-far-past-any-rail"
		m.rebuildRows()
		var entry treeRow
		for _, row := range m.rows {
			if row.isSession() && row.sess.ID == "p1" {
				entry = row
			}
		}
		for width := 20; width <= 120; width += 4 {
			got := ansi.Strip(m.renderTreeRow(entry, false, width, 0, panelHex()))
			if !strings.Contains(got, "▸") {
				t.Errorf("stacked=%v width %d: no ▸ on the parent row %q", stacked, width, got)
			}
			for _, line := range strings.Split(got, "\n") {
				if w := ansi.StringWidth(line); w > width {
					t.Errorf("stacked=%v width %d: a line is %d cells wide: %q", stacked, width, w, line)
				}
			}
		}
	}
}

// No status glyph is drawn straight against a digit. The shapes some fonts
// lack come from a fallback face that fills the cell to its edges, so the
// count goes first and a space follows each glyph: "3◐ 1◆", never "◐3".
func TestChildBadgeNeverSetsAMarkAgainstADigit(t *testing.T) {
	m := childModel(t)
	before := currentGlyphs
	t.Cleanup(func() { currentGlyphs = before })
	for _, set := range []string{"shapes", "emoji"} {
		applyGlyphSet(set)
		for _, text := range m.childBadgeLadder("p1") {
			for _, st := range []string{status.Working, status.Waiting, status.Finished, status.Idle} {
				glyph := statusGlyph(st)
				if glyph == "" {
					continue
				}
				i := strings.Index(text, glyph)
				if i < 0 {
					continue
				}
				if rest := text[i+len(glyph):]; rest != "" && rest[0] >= '0' && rest[0] <= '9' {
					t.Errorf("glyphs=%s: %q sets %q against a digit", set, text, glyph)
				}
			}
		}
	}
}
