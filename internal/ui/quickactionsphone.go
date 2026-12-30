package ui

import (
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

// viewQuickActionsPhone is the palette laid out for a phone's width. The desk
// layout gives a column to the key, and on a phone that column cost 14 of 38
// cells while most of its rows said `—`: the actions with no key are the
// ones the palette is the only way to reach, so their labels are what has
// to fit. Here the label takes the row, and a key rides after it, short
// (^g rather than ctrl+g), only on the rows that have one. The foot keeps
// the keys a tap needs on one line: the rows themselves are tap targets.
func (m *Model) viewQuickActionsPhone(width int, b *strings.Builder, matches []quickActionEntry) string {
	inner := cardInnerWidth(width)
	rows := max(3, min(14, m.height-11))
	start := 0
	if m.actions.cursor >= rows {
		start = m.actions.cursor - rows + 1
	}
	end := min(len(matches), start+rows)
	m.tapQuickActionRows(matches, start, end)
	for i := start; i < end; i++ {
		entry := matches[i]
		selected := i == m.actions.cursor
		marker, label := "  ", mutedStyle
		if selected {
			marker, label = keyStyle.Render("❯ "), valueStyle
		}
		key := shortCap(entry.key)
		room := inner - 2
		if key != "" {
			room -= textfmt.Width(key) + 1
		}
		line := marker + padRight(label.Render(textfmt.TruncateWidth(entry.label, max(1, room), "…")), room)
		if key != "" {
			line += " " + keyStyle.Render(key)
		}
		b.WriteString(line + "\n")
	}
	if hidden := len(matches) - end; hidden > 0 {
		b.WriteString(subtleStyle.Render("  … "+strconv.Itoa(hidden)+" more, type to narrow") + "\n")
	}
	return m.cardSized(width, "▸ Quick actions", strings.TrimRight(b.String(), "\n"),
		[][2]string{{"↑↓", "pick"}, {"↵", "run"}, {"esc", "close"}})
}

// shortCap is a key cap the way a footer shortens it: ^g for ctrl+g.
func shortCap(cap string) string {
	if rest, ok := strings.CutPrefix(cap, "ctrl+"); ok && !strings.HasPrefix(rest, "alt+") {
		return "^" + rest
	}
	return cap
}
