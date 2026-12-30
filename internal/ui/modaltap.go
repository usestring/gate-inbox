package ui

import (
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// A modal is driven by touch the way the list is. On a phone every key is a
// trip to the SSH client's extra-keys bar, and a modal is where that costs
// most: a picker needs an arrow per row, and the only way out is esc. So the
// card a modal floats (cardSized) writes down, at paint time, where its box,
// body rows and hint rows landed on screen, the way the rail writes
// railHitMap. A tap then reads that map:
//
//   - on a hint in the card's foot, it presses the hint's key;
//   - on a row a picker registered, it moves the picker's cursor there, and a
//     tap on the row already under the cursor presses ↵ (select, then act,
//     the grammar the ask card uses);
//   - on the ✕ a phone frame sets into the title edge, it presses esc;
//   - outside the box, in a modal that only browses, it presses esc too.
//
// A wheel notch, which is what Termius sends for a one-finger drag, steps
// the modal the way ↑ and ↓ do. Every gesture becomes a key press through
// handleKey, so a tap can do nothing a key could not.

// modalHitMap is the card on screen from the last paint, in frame cells.
type modalHitMap struct {
	ok bool
	// x, y, width and height are the card's box.
	x, y, width, height int
	// bodyY is the screen row of the body's first line, and bodyN how many
	// lines the body drew.
	bodyY, bodyN int
	// hintY and hintN are the rows the foot's hints print on.
	hintY, hintN int
	hints        [][2]string
	// closeX is the first column of the title edge's ✕ target, or -1 when
	// the card drew none.
	closeX int
	rows   modalRows
}

// modalRows is what a picker registers before it floats its card: which
// body line shows which item, the item under the cursor, and how to move
// the cursor to another.
type modalRows struct {
	items    map[int]int
	selected int
	pick     func(item int)
	// words marks body lines that lay several items out side by side, and at
	// reads which item a tap at column x of such a line's text landed on.
	words map[int]bool
	at    func(x int, line string) (item int, ok bool)
	// again, when set, is the key a tap on the selected row presses, read
	// off the tap's column and the row's text; nil means ↵.
	again func(x int, line string) string
}

// tapModalRows registers the current card's picker rows. A view calls it
// just before card, cardFlex or cardSized, with body line indexes counted
// from the body's first line.
func (m *Model) tapModalRows(rows modalRows) {
	m.modalPending = rows
}

// recordModal notes where cardSized's lines land once centerOnBackdrop
// floats them, and takes the rows a picker registered for this card.
func (m *Model) recordModal(lines []string, bodyN, hintN int, hint [][2]string, closeX int) {
	width := maxLineWidth(lines)
	height := max(m.height, len(lines))
	hit := modalHitMap{
		ok: true, x: max((m.width-width)/2, 0), y: max((height-len(lines))/2, 0),
		width: width, height: len(lines), bodyN: bodyN, hintN: hintN, hints: hint,
		closeX: -1, rows: m.modalPending,
	}
	// Title row, blank row, then the body.
	hit.bodyY = hit.y + 2
	// The foot is the hint rows above the bottom edge.
	hit.hintY = hit.y + len(lines) - 1 - hintN
	if closeX >= 0 {
		hit.closeX = hit.x + closeX
	}
	m.modalHit = hit
	m.modalPending = modalRows{}
}

// modalTouch is what touch does in each mode that floats a card. browse
// marks a modal that only shows or picks: a tap outside its box closes it
// and a wheel notch steps it. A form, a confirm or a prompt holds typed or
// weighed input, so a stray tap beside it must not throw that away.
var modalTouch = map[mode]struct{ browse, wheel bool }{
	modeHelp:           {browse: true, wheel: true},
	modeWelcome:        {browse: true, wheel: true},
	modeSettings:       {browse: true, wheel: true},
	modeQuickActions:   {browse: true, wheel: true},
	modeMove:           {browse: true, wheel: true},
	modeAgentPick:      {browse: true, wheel: true},
	modeRefPicker:      {browse: true, wheel: true},
	modePanePicker:     {browse: true, wheel: true},
	modeAccount:        {browse: true, wheel: true},
	modeLimitSwitch:    {browse: true, wheel: true},
	modeRestartWith:    {browse: true, wheel: true},
	modeTmuxHint:       {browse: true, wheel: true},
	modeRemoteSessions: {browse: true, wheel: true},
	modeApprovals:      {wheel: true},
	modeNameSweep:      {wheel: true},
	modeForm:           {},
	modeGroupForm:      {},
	modeConfirmDelete:  {},
	modeLaunchHint:     {},
	modeFork:           {},
	modeMigrate:        {},
	modePlacing:        {},
	modeExtensionView:  {},
}

// handleModalMouse answers a click or a wheel notch while a card is up, and
// reports whether it did. A mode with no card on screen falls through to
// the board's own mouse handling.
func (m *Model) handleModalMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd, bool) {
	touch, isModal := modalTouch[m.mode]
	if !isModal || !m.modalHit.ok || m.lastFrame == "" {
		return m, nil, false
	}
	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		if !touch.wheel {
			return m, nil, true
		}
		switch msg.Button {
		case tea.MouseWheelUp:
			return m.pressKeys("up", 1)
		case tea.MouseWheelDown:
			return m.pressKeys("down", 1)
		}
		return m, nil, true
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft || msg.Mod != 0 {
			return m, nil, true
		}
		model, cmd := m.tapModal(msg.X, msg.Y, touch.browse)
		return model, cmd, true
	}
	// Motion and release: the card has nothing that follows a pointer.
	return m, nil, true
}

// tapModal answers a left click at a frame cell while a card is up.
func (m *Model) tapModal(x, y int, browse bool) (tea.Model, tea.Cmd) {
	hit := m.modalHit
	inside := x >= hit.x && x < hit.x+hit.width && y >= hit.y && y < hit.y+hit.height
	if !inside {
		if browse {
			return m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		}
		return m, nil
	}
	if y == hit.y && hit.closeX >= 0 && x >= hit.closeX {
		return m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	}
	line := m.frameLine(y)
	if y >= hit.hintY && y < hit.hintY+hit.hintN {
		if key, ok := modalHintKey(line, x, hit.hints); ok {
			press, _ := keyPressFor(key)
			return m.handleKey(press)
		}
		return m, nil
	}
	if y < hit.bodyY || y >= hit.bodyY+hit.bodyN {
		return m, nil
	}
	body := y - hit.bodyY
	// A window's "more" row is a page turn: half the body, so the row a tap
	// came for stays in sight.
	if strings.Contains(line, "more above…") {
		model, cmd, _ := m.pressKeys("up", max(1, hit.bodyN/2))
		return model, cmd
	}
	if strings.Contains(line, "more below…") || strings.Contains(line, "↕ more…") || moreCount.MatchString(line) {
		model, cmd, _ := m.pressKeys("down", max(1, hit.bodyN/2))
		return model, cmd
	}
	rows := hit.rows
	item, ok := rows.items[body]
	if !ok && rows.words[body] && rows.at != nil {
		item, ok = rows.at(x, line)
	}
	if !ok || rows.pick == nil {
		return m, nil
	}
	if item != rows.selected {
		rows.pick(item)
		return m, nil
	}
	key := "enter"
	if rows.again != nil {
		key = rows.again(x, line)
	}
	if key == "" {
		return m, nil
	}
	press, _ := keyPressFor(key)
	return m.handleKey(press)
}

// moreCount matches a list's "… 68 more" tail row.
var moreCount = regexp.MustCompile(`… \d+ more`)

// pressKeys presses a key n times, as a burst of arrow taps would.
func (m *Model) pressKeys(key string, n int) (tea.Model, tea.Cmd, bool) {
	press, ok := keyPressFor(key)
	if !ok {
		return m, nil, true
	}
	var cmds []tea.Cmd
	for range n {
		_, cmd := m.handleKey(press)
		cmds = append(cmds, cmd)
		// A key that closed the card ends the burst: the rest would land on
		// whatever is under it.
		if _, still := modalTouch[m.mode]; !still {
			break
		}
	}
	return m, tea.Batch(cmds...), true
}

// frameLine is a row of the last frame as plain text, or "" off the frame.
func (m *Model) frameLine(y int) string {
	return ansi.Strip(m.frameLineRaw(y))
}

func (m *Model) frameLineRaw(y int) string {
	lines := strings.Split(m.lastFrame, "\n")
	if y < 0 || y >= len(lines) {
		return ""
	}
	return lines[y]
}

// modalHintKey finds the hint under column x of a card's foot row and the
// key it names. A foot prints its own caps rather than the key map's, so the
// caps are read from the hint pairs the card drew: "y/↵" is two caps, and
// "↑↓" is two keys a cell apart, so the cell under the tap picks which.
func modalHintKey(line string, x int, hints [][2]string) (string, bool) {
	caps := map[string]string{}
	for _, pair := range hints {
		caps[pair[0]] = pair[0]
	}
	hit, ok := hintAt(line, x, caps)
	if !ok {
		return "", false
	}
	return capKeyAt(hit.cap, x-hit.col)
}

// capKeyAt is the key name a printed cap spells at a cell offset into it.
func capKeyAt(cap string, cell int) (string, bool) {
	// "y/↵" and "n/esc": each alternative is its own key, and any of them
	// does what the hint says.
	alts := strings.Split(cap, "/")
	if len(alts) > 1 && !slashKey(cap) {
		col := 0
		for _, alt := range alts {
			w := textfmt.Width(alt)
			if cell < col+w+1 || alt == alts[len(alts)-1] {
				return capKeyAt(alt, max(0, cell-col))
			}
			col += w + 1
		}
	}
	if key, ok := capKeys[cap]; ok {
		return key, true
	}
	// A run of arrow glyphs ("↑↓", "←→") is one key per cell.
	runes := []rune(cap)
	if len(runes) > 1 {
		allArrows := true
		for _, r := range runes {
			if _, ok := arrowKeys[r]; !ok {
				allArrows = false
				break
			}
		}
		if allArrows {
			return arrowKeys[runes[min(max(cell, 0), len(runes)-1)]], true
		}
	}
	if key, ok := strings.CutPrefix(cap, "^"); ok && key != "" {
		return capKeyName("ctrl+" + key)
	}
	if key, ok := strings.CutPrefix(cap, "⌥"); ok && key != "" {
		return capKeyName("alt+" + key)
	}
	return capKeyName(cap)
}

// slashKey reports a cap that is the slash key itself, not two alternatives.
func slashKey(cap string) bool {
	return cap == "/" || strings.HasSuffix(cap, "+/")
}

// capKeyName undoes keymap.Display on a single key: "ctrl+↵" is ctrl+enter.
func capKeyName(cap string) (string, bool) {
	parts := strings.Split(cap, "+")
	tail := parts[len(parts)-1]
	if key, ok := capKeys[tail]; ok {
		parts[len(parts)-1] = key
	} else if r := []rune(tail); len(r) == 1 {
		if key, ok := arrowKeys[r[0]]; ok {
			parts[len(parts)-1] = key
		}
	}
	name := strings.Join(parts, "+")
	if _, ok := keyPressFor(name); !ok {
		// F2 is printed in capitals and named in lower case.
		if lower := strings.ToLower(name); lower != name {
			return capKeyName(lower)
		}
		return "", false
	}
	return name, true
}

// capKeys are the caps a card prints for keys whose name is not the cap.
var capKeys = map[string]string{
	"↵": "enter", "enter": "enter", "esc": "esc", "tab": "tab",
	"space": "space", "bksp": "backspace", "pgup": "pgup", "pgdn": "pgdown",
	"shift+tab": "shift+tab",
}

var arrowKeys = map[rune]string{
	'↑': "up", '↓': "down", '←': "left", '→': "right", '◂': "left", '▸': "right",
}

// modalCloseCap is the way back a phone frame sets into a card's title
// edge: a tap there presses esc, so no modal needs the extra-keys bar to
// leave it.
const modalCloseCap = " ✕ "

// cardCloses reports whether cards draw the ✕ in their title edge: in the
// phone frame, where a tap is the main way to drive, and not on the desk,
// where esc is under a finger already.
func (m *Model) cardCloses() bool {
	return m.phoneKeys()
}

// tapRefusedAction reports an action a tap does not run, saying so on the
// error bar the way tapHint does.
func (m *Model) tapRefusedAction(action keymap.Action, key string) bool {
	if !tapRefused[action] {
		return false
	}
	how := "press ↵"
	if key != "" {
		how = "press " + key
	}
	m.errBar.text = "a tap does not run " + strings.ReplaceAll(string(action), "_", " ") + "; " + how
	return true
}

// tapSetting moves the settings cursor to a field a tap landed on.
func (m *Model) tapSetting(field int) {
	m.settings.field = field
}

// settingsTapAgain is what a second tap on the selected settings row does: a
// row that opens a panel opens it, and a row with a value steps the value,
// backwards when the tap is on its ◂ and forwards anywhere else.
func settingsTapAgain(field int) func(x int, line string) string {
	return func(x int, line string) string {
		switch field {
		case settingsFieldJev, settingsFieldExperimental, settingsFieldSnippets, settingsFieldRestartFlags,
			settingsFieldCLIs, settingsFieldGuide, settingsFieldKeys:
			return "enter"
		}
		if i := strings.Index(line, "◂"); i >= 0 && x <= textfmt.Width(line[:i])+1 {
			return "left"
		}
		return "right"
	}
}

// wordAt is the index of the name in names standing as its own word under
// column x of a plain-text line.
func wordAt(line string, x int, names []string) (int, bool) {
	for i, name := range names {
		for from := 0; ; {
			j := strings.Index(line[from:], name)
			if j < 0 {
				break
			}
			start := from + j
			end := start + len(name)
			from = start + 1
			if start > 0 && line[start-1] != ' ' || end < len(line) && line[end] != ' ' {
				continue
			}
			col := textfmt.Width(line[:start])
			if x >= col && x < col+textfmt.Width(name) {
				return i, true
			}
		}
	}
	return 0, false
}

// formGroupRow numbers the group picker's rows under the form's group field,
// past every field number, so one map holds both.
const formGroupRow = 1 << 16

// tapFormRows makes the new-session form's rows tap targets: a tap on a
// field focuses it, a tap on a group in the open group picker picks it, and
// a second tap on a focused field with a ◂ value ▸ steps the value, back on
// the ◂ and forward elsewhere. A second tap on a text field does nothing: the
// keyboard is what fills it.
func (m *Model) tapFormRows(lines map[int]int) {
	m.tapModalRows(modalRows{items: lines, selected: m.form.focus,
		pick: func(item int) {
			if item >= formGroupRow {
				m.moveGroupCursor(item - formGroupRow - m.form.groupIndex)
				return
			}
			m.form.focus = item
			m.formFocus(0)
		},
		again: func(x int, line string) string {
			i := strings.Index(line, "◂")
			if i < 0 {
				return ""
			}
			if x <= textfmt.Width(line[:i])+1 {
				return "left"
			}
			return "right"
		}})
}
