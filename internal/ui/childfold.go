package ui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// childFoldPrefix namespaces a parent's child fold inside the tree's
// collapsed set, beside the group folds and the work folds already kept
// there. A group path is a slash-separated name, so the prefix cannot
// collide with one, and the set is where the promise to survive a restart is
// already kept.
const childFoldPrefix = "children:"

// childDepthCap is how deep a lineage draws before it flattens. The store
// allows one level of agent parenthood plus a terminal under a child, so
// nothing reaches this today; it is here so that relaxing that rule cannot
// walk the list off the right edge.
const childDepthCap = 3

// deeperMark stands in for the levels a flattened row is really at, so a row
// drawn at the cap does not read as a direct child of the row above it.
const deeperMark = "…"

// childGlyph opens the child summary. U+21B3, not the U+2937 the design
// sketched: the glyph allow-list carries this one already, and the arrows
// block past U+21FF is exactly the sparsely-cut tail that list exists to
// keep out.
const childGlyph = "↳"

func (m *Model) childFoldDecision(parentID string) (folded, decided bool) {
	folded, decided = m.collapsed[childFoldPrefix+parentID]
	return folded, decided
}

func (m *Model) setChildrenFolded(parentID string, folded bool) {
	if m.collapsed == nil {
		m.collapsed = map[string]bool{}
	}
	m.collapsed[childFoldPrefix+parentID] = folded
}

func (m *Model) clearChildFold(parentID string) { delete(m.collapsed, childFoldPrefix+parentID) }

// childrenShown decides whether a parent's children are on screen. Children
// are folded until someone says otherwise: a fan-out of eight is eight rows
// of bloat between the parent and the next thing the human was reading, and
// the badge says what is down there. The cursor sitting on a child is the
// exception, so arriving on one from a search opens its parent rather than
// selecting a row that is not drawn. That holds for every ancestor: a
// terminal under a child agent sits two folds down.
//
// Triage folds the same way. The queue hands a branch over through its
// parent's row, and the badge carries what is beneath it -- a count and the
// states, so a waiting child is not invisible, only one key away. The
// branches the queue cannot take that way stay open; see triageOpenParents.
// Those override a fold the operator saved while browsing: the drain only
// visits drawn rows, so honoring the fold there would skip a question nobody
// else can answer.
func (m *Model) childrenShown(parentID string) bool {
	if parentID == "" {
		return false
	}
	if m.triageOpenParents[parentID] {
		return true
	}
	if folded, decided := m.childFoldDecision(parentID); decided {
		return !folded
	}
	return m.cursorAncestors()[parentID]
}

// cursorAncestors is the lineage above the session the tree is being built
// around, empty when that session is a root or there is no cursor. The map is
// shared with every other caller in the same build or frame: read it only.
func (m *Model) cursorAncestors() map[string]bool {
	l := m.lineage()
	if l.ancestors == nil || l.ancestorsOf != m.railCursorSess {
		l.ancestors, l.ancestorsOf = m.buildCursorAncestors(), m.railCursorSess
	}
	return l.ancestors
}

func (m *Model) buildCursorAncestors() map[string]bool {
	ancestors := map[string]bool{}
	if m.railCursorSess == "" {
		return ancestors
	}
	parents := make(map[string]string, len(m.sessions))
	for i := range m.sessions {
		parents[m.sessions[i].ID] = m.sessions[i].ParentID
	}
	for id := parents[m.railCursorSess]; id != "" && !ancestors[id]; id = parents[id] {
		ancestors[id] = true
	}
	return ancestors
}

// triageOpenBranches is the branches the queue keeps drawn out, one parent
// at a time, beside the fold every other fan-out sits behind.
//
// A branch opens when one of its children cannot be read off the parent's
// row: a question the parent is not shown to own (the pane scan failed, the
// parent is delegating, relays are off), a child whose parent is gone and so
// is a queue entry of its own, or a child whose mute differs from its
// parent's, which is the partition the rail draws those rows in. A fan-out
// that only finished or died folds: its badge says how many and in what
// states, and the fold key opens it.
func (m *Model) triageOpenBranches(childrenByParent map[string][]store.Session, byID map[string]store.Session) map[string]bool {
	open := map[string]bool{}
	for parentID, kids := range childrenByParent {
		parent, listed := byID[parentID]
		if !listed {
			// Its children painted un-nested; there is no branch to open.
			continue
		}
		for _, child := range kids {
			if m.triageChildClaim(child, parent, byID) {
				open[parentID] = true
				break
			}
		}
	}
	return open
}

// triageChildClaim reports whether triage draws child as a row in its own
// right rather than behind its parent's badge.
func (m *Model) triageChildClaim(child, parent store.Session, byID map[string]store.Session) bool {
	// A mute is the operator setting that work aside. The row stays so it
	// can be unmuted from here, and the rail keeps muted rows together.
	if child.Muted != parent.Muted {
		return true
	}
	// An extension saying the child needs a person is an escalation past
	// its parent, not a question for it: folding it away would leave the
	// parent queued at its own tier with the claim invisible. See
	// Attention.
	if m.extAttention[child.ID].NeedsPerson {
		return true
	}
	if !isSubagent(child) || child.Archived {
		return false
	}
	if p, ok := byID[child.ParentID]; !ok || p.Archived || p.Status == status.Dead {
		// No one left to take the result: the child is a queue entry of
		// its own, whatever state it is in. See triageHandable.
		return true
	}
	// A finished child of a delegating parent is the result that parent is
	// blocked waiting for: the drain hands it over directly (see
	// triageHandable), so its row has to be drawn for the drain to visit.
	if child.Status == status.Finished && parent.Status == status.Delegating && m.reviewOriginOpen(child.ID) {
		return true
	}
	if child.Status != status.Waiting {
		return false
	}
	// One the parent has put to the operator is answered on the parent's
	// row, relays or not; see heldask.go.
	if m.parentHolds(child, m.now()) {
		return false
	}
	// A question the parent is not shown to own is the operator's, and the
	// parent's row is the one handed over. Relays off makes every child
	// dialog the operator's regardless.
	return !m.parentOwns(child, m.now()) || !m.cfg.Delivery.RelaysChildDialogs()
}

// hasChildren reports whether a session is foldable at all. A terminal under
// a session is that session's own shell, opened deliberately with T and
// expected on screen; the fold is about spawned agents, so a session whose
// only children are shells has nothing to fold.
func (m *Model) hasChildren(sessID string) bool {
	if sessID == "" {
		return false
	}
	for _, i := range m.childIndexes(sessID) {
		if m.foldsAway(m.sessions[i]) {
			return true
		}
	}
	return false
}

// foldsAway reports whether a child is one the fold may take off screen. A
// shell is not: it is on screen because it was put there deliberately. Nor
// is a helper whose role keeps it on screen: an extension launched it to be
// looked at, typically holding a question for the operator, and a fold
// would hide it behind a badge that does not say so.
func (m *Model) foldsAway(child store.Session) bool {
	return !m.isShell(child.Tool) && !sessionhooks.Role(child.Role).OnScreen
}

// childStatusOrder is the order a badge reads in: what is running, then what
// is blocked on a person, then what is over. It is not the triage order,
// which ranks by who needs attention first; a badge is a census.
var childStatusOrder = []string{status.Working, status.Starting, status.Delegating, status.Background, status.Pending, status.Waiting, status.Finished, status.Errored, status.Hibernating, status.Dead}

// childCounts is a parent's live children by status, in the order above. The
// map is shared with every other caller in the same build or frame: read it
// only.
func (m *Model) childCounts(parentID string) map[string]int {
	l := m.lineage()
	if counts, ok := l.counts[parentID]; ok {
		return counts
	}
	counts := map[string]int{}
	for _, i := range m.childIndexes(parentID) {
		if sess := m.sessions[i]; !sess.Archived && m.foldsAway(sess) {
			counts[m.shownStatus(sess)]++
		}
	}
	if l.counts == nil {
		l.counts = map[string]map[string]int{}
	}
	l.counts[parentID] = counts
	return counts
}

// childBadgeText is the summary a folded parent carries: how many children,
// then one count per status in the glyphs the child rows would have drawn
// themselves, then the archived ones in a trailing "(+N done)" so a fan-out
// that has been swept up still says it happened.
//
// statuses and archived are the two halves the ladder gives ground on; the
// count itself is never dropped, because a folded fan-out that says nothing
// at all is the one thing the tree must not do.
func (m *Model) childBadgeForm(parentID string, archived int, statuses, done bool) string {
	counts := m.childCounts(parentID)
	live := 0
	for _, n := range counts {
		live += n
	}
	if live == 0 && archived == 0 {
		return ""
	}
	var b strings.Builder
	// ↳ may lead its count: it is in Unicode's Arrows block, which Ghostty
	// fits inside one cell when a digit follows, and its ink sits well inside
	// that cell in every face measured.
	fmt.Fprintf(&b, "%s%d", childGlyph, live)
	if statuses {
		first := true
		for _, st := range childStatusOrder {
			n := counts[st]
			if n == 0 {
				continue
			}
			if first {
				b.WriteString(" · ")
				first = false
			} else {
				b.WriteString(" ")
			}
			// Count first, so a blank cell follows every glyph. The circles
			// are Geometric Shapes, which Ghostty does not fit to the cell:
			// drawn from a fallback face they fill it edge to edge, a little
			// past it in some faces, so a digit set right after one reads as
			// touching it. A digit keeps more blank on its right than on its
			// left, so "3◐ 2◆" spaces better and is no wider.
			fmt.Fprintf(&b, "%d%s", n, statusGlyph(st))
		}
	}
	if done && archived > 0 {
		fmt.Fprintf(&b, " (+%d done)", archived)
	}
	return b.String()
}

// childBadgeText is the widest form, which is what the tests read.
func (m *Model) childBadgeText(parentID string, archived int) string {
	return m.childBadgeForm(parentID, archived, true, true)
}

// childBadgeLadder is the summary at each width, widest first. It gives up
// the per-status breakdown before the archived tally and the count last: the
// rows themselves carry the statuses once unfolded, while "how many are down
// there" is the only thing a folded parent can say at all.
func (m *Model) childBadgeLadder(parentID string) []string {
	archived := m.archivedChildren[parentID]
	forms := []string{
		m.childBadgeForm(parentID, archived, true, true),
		m.childBadgeForm(parentID, archived, true, false),
		m.childBadgeForm(parentID, archived, false, true),
		m.childBadgeForm(parentID, archived, false, false),
	}
	ladder := make([]string, 0, len(forms))
	seen := map[string]bool{}
	for _, form := range forms {
		if form == "" || seen[form] {
			continue
		}
		seen[form] = true
		ladder = append(ladder, form)
	}
	return ladder
}

// childBadge walks that ladder for the widest form the row has room for, and
// wears the same two-cell gap every other badge on the row does -- without
// it the badge before it ran straight into the arrow. The fold glyph comes
// first, so a fan-out says how to open it beside how big it is.
//
// The arrow is never what gives way. It is the only sign on the row that
// there is something to unfold, so the count and its breakdown go first, and
// below that the arrow is drawn anyway. short is how many cells past room it
// takes then, which the caller wins back from the name: a row whose name
// filled the line used to lose the arrow with the count, and a parent with
// eight children read as a session with none.
func (m *Model) childBadge(parentID string, room int) (badge string, short int) {
	glyph := m.childFoldGlyph(parentID)
	worth := m.childCountsWorth(parentID)
	if glyph == "" && !worth {
		return "", 0
	}
	prefix := badgeGap
	if glyph != "" {
		prefix += glyph
	}
	if worth {
		inner := room - lipgloss.Width(prefix) - 1
		if glyph == "" {
			inner = room - lipgloss.Width(prefix)
		}
		for _, text := range m.childBadgeLadder(parentID) {
			if inner > 0 && lipgloss.Width(text) <= inner {
				if glyph != "" {
					return prefix + " " + subtleText(text), 0
				}
				return prefix + subtleText(text), 0
			}
		}
	}
	if glyph == "" {
		return "", 0
	}
	return prefix, max(lipgloss.Width(prefix)-room, 0)
}

// childCountsWorth keeps the count off a row whose children are already
// drawn under it: the rows are the summary then, and a count of what the eye
// can see is noise. The ▾ stays, so the row still says it folds.
func (m *Model) childCountsWorth(parentID string) bool {
	if m.childrenShown(parentID) {
		return m.archivedChildren[parentID] > 0
	}
	return true
}

// childFoldGlyph says a parent has children and whether they are showing, in
// the same vocabulary the group rows fold in.
func (m *Model) childFoldGlyph(parentID string) string {
	if !m.hasChildren(parentID) {
		return ""
	}
	if m.childrenShown(parentID) {
		return subtleText("▾")
	}
	return subtleText("▸")
}
