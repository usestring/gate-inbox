package ui

// While the search field is open the keyboard is typing into it, so the
// footer says what the field's own keys do instead of naming list actions
// that the field would take as text. It is also the way out of the field
// on a phone: a tap on a hint here presses its key, as on any footer.

// searchLegend is the footer section for the open search field.
func (m *Model) searchLegend() legendSection {
	// tab's scope toggle is printed in the field itself, so the footer keeps
	// its row for the ways out.
	pairs := [][2]string{{"↵", "done"}, {"esc", "close"}}
	if m.search != "" {
		pairs = append(pairs, [2]string{"^u", "clear"})
	}
	return legendSection{title: "Search", pairs: pairs}
}

// searchCaps are the caps the search footer prints, for tapHint: they are
// the field's own keys, not bindings in the key map.
var searchCaps = map[string]string{"↵": "enter", "esc": "esc", "^u": "ctrl+u"}
