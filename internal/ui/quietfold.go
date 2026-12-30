package ui

// At 48x25 a phone shows about eighteen session rows of a forty-session
// board, and most of them are working or idle: rows that need nothing and
// push the ones that do off the screen. So in the phone frame a group whose
// subtree holds nothing that needs the operator (see needsPerson), an empty
// group included, is drawn folded to its header until the operator opens it.
// The header's chips still say what it holds (see groupchips.go).
//
// The fold is a view, not a decision. The stored folds are not touched, so
// the desk attached to the same board keeps its tree, and a group that starts
// to need someone unfolds by itself on the next rebuild. Opening a quiet group
// on the phone is remembered for the run, so it does not snap shut on the
// next poll; folding it again by hand stores the fold as usual.

// quietFolds reports whether quiet groups fold on their own: the one-panel
// phone list.
func (m *Model) quietFolds() bool {
	return m.phoneBand()
}

// groupFolded is whether a group's rows are hidden under its header: folded
// by hand, or quiet in the phone frame and not opened there.
func (m *Model) groupFolded(path string) bool {
	if m.collapsed[path] {
		return true
	}
	// Root heads no rows of its own to fold.
	if path == rootGroup || !m.quietFolds() || m.quietOpened[path] {
		return false
	}
	return !m.loudGroups()[path]
}

// loudGroups is every group path with a session under it that needs the
// operator, or the session the cursor is on: a fold must never take the
// cursor's row from under it. Computed once per rebuild.
func (m *Model) loudGroups() map[string]bool {
	if m.loud != nil {
		return m.loud
	}
	loud := map[string]bool{}
	openUp := func(group string) {
		for path := group; path != rootGroup && !loud[path]; path = parentGroup(path) {
			loud[path] = true
		}
	}
	for _, sess := range m.listedSessions() {
		if m.needsPerson(sess) {
			openUp(sess.Group)
		}
	}
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		row := m.rows[m.cursor]
		if row.isSession() || row.isArtifact() {
			openUp(row.sess.Group)
		}
	}
	m.loud = loud
	return loud
}

// setGroupFolded folds or opens a group by hand. Opening a group that is
// folded only for being quiet keeps it open for the run, without storing a
// fold the desk would also see.
func (m *Model) setGroupFolded(path string, folded bool) {
	if folded {
		m.collapsed[path] = true
		delete(m.quietOpened, path)
		return
	}
	delete(m.collapsed, path)
	if m.quietOpened == nil {
		m.quietOpened = map[string]bool{}
	}
	m.quietOpened[path] = true
}
