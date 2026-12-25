package ui

import (
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/store"
)

// The rail docks two panels under its list: the selected session's details
// (its facts and opening prompt) and the system meters (context, computer,
// subscription). Each heads itself with a row that folds it, by click or by
// key, down to that one row, so an operator who wants the whole list can have
// it. Folded panels stay folded across runs.
//
// With both queues shown, the Sessions and Reviews headings fold the same way:
// a folded queue is its heading alone, still carrying its count and highest
// tier, and the other queue takes the rows. Folding only changes what the rail
// draws; triage walks both queues whatever is folded.
const (
	railFoldDetails  = "details"
	railFoldSystem   = "system"
	railFoldSessions = "sessions"
	railFoldReviews  = "reviews"
)

func railFoldSetting(section string) string { return "rail_fold_" + section }

func storedRailFolds(st *store.Store) map[string]bool {
	folds := map[string]bool{}
	for _, section := range []string{railFoldDetails, railFoldSystem, railFoldSessions, railFoldReviews} {
		if v, err := st.Setting(railFoldSetting(section)); err == nil && v == "1" {
			folds[section] = true
		}
	}
	return folds
}

func railFoldAction(section string) keymap.Action {
	switch section {
	case railFoldSystem:
		return keymap.FoldRailSystem
	case railFoldSessions:
		return keymap.FoldRailSessions
	case railFoldReviews:
		return keymap.FoldRailReviews
	}
	return keymap.FoldRailDetails
}

// toggleQueueFold folds or unfolds one queue of the combined view. With one
// queue shown there is no heading to fold, so the key says so rather than
// changing a state nothing draws.
func (m *Model) toggleQueueFold(section string) {
	if !m.reviewQueue || !m.showsBoth() {
		m.errBar.text = "Sessions and Reviews fold with both shown"
		return
	}
	m.toggleRailFold(section)
}

// queuesFolded is whether the combined view has both queues folded, which
// gives the rail back to the details and system panels.
func (m *Model) queuesFolded() bool {
	return m.reviewQueue && m.showsBoth() && m.railFolds[railFoldSessions] && m.railFolds[railFoldReviews]
}

// toggleRailFold folds or unfolds one rail panel and remembers it.
func (m *Model) toggleRailFold(section string) {
	if m.railFolds == nil {
		m.railFolds = map[string]bool{}
	}
	m.railFolds[section] = !m.railFolds[section]
	value := ""
	if m.railFolds[section] {
		value = "1"
	}
	if m.store != nil {
		if err := m.queueSetting(railFoldSetting(section), value); err != nil {
			m.errBar.text = err.Error()
		}
	}
}

// railFoldHead is a panel's header row: the standard disclosure triangle,
// the panel's name, and the key that folds it at the right edge. The details
// header also carries the selected session's spend, which stays in view with
// the panel folded.
func (m *Model) railFoldHead(section string, width int) contentLine {
	glyph := "▾ "
	if m.railFolds[section] {
		glyph = "▸ "
	}
	lead := spaces(railInset) + subtleStyle.Render(glyph) + labelStyle.Render(section)
	key := ""
	context := keymap.ContextList
	if m.mode == modeFocus {
		context = keymap.ContextFocus
	}
	if k := m.cap(context, railFoldAction(section)); k != "" {
		key = subtleStyle.Render(k)
	}
	if section == railFoldDetails {
		const gap = 2
		room := max(width-2, 1) - textfmt.Width(lead) - gap - textfmt.Width(key) - gap
		if badge := m.detailsHeadBadge(room); badge != "" {
			lead += spaces(gap) + badge
		}
	}
	return contentLine{text: rowColumns(lead, key, max(width-2, 1)), fold: section}
}
