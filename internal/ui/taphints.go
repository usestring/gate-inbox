package ui

import (
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// A key hint is also a button. On a phone every chord is two or three taps
// on the SSH client's extra-keys bar, and some have no byte at all, but a tap
// on the screen arrives as a mouse click (Termius, Blink and the rest forward
// them once the board asks for mouse reporting, which it always does). So a
// left click on a hint the frame prints -- along the footer, or in the rule
// over a focused pane -- presses that hint's key.
//
// The hint is read back off the frame on screen rather than kept from the
// render: the footer is built in several places and drawn twice a frame, and
// the caps it prints are the key map's own spellings, so the cap under the
// click names its key exactly.

// tapRefused are the actions a tap never runs. A tap is a coarse gesture on a
// phone and a mis-tap is common; these end or restart something, so they stay
// on their keys, where pressing them is a decision.
var tapRefused = map[keymap.Action]bool{
	keymap.Archive:       true,
	keymap.ArchiveAll:    true,
	keymap.Quit:          true,
	keymap.Restart:       true,
	keymap.RestartWith:   true,
	keymap.ReviveAll:     true,
	keymap.WakeAll:       true,
	keymap.SwitchAccount: true,
}

// tapHint answers a left click on a printed key hint, and reports whether
// the click landed on one.
func (m *Model) tapHint(click tea.MouseClickMsg) (tea.Model, tea.Cmd, bool) {
	if click.Button != tea.MouseLeft || click.Mod != 0 || m.split.resizeMode || m.lastFrame == "" {
		return m, nil, false
	}
	if m.mode != modeList && m.mode != modeFocus {
		return m, nil, false
	}
	if !m.hintRow(click.X, click.Y) {
		return m, nil, false
	}
	lines := strings.Split(m.lastFrame, "\n")
	if click.Y < 0 || click.Y >= len(lines) {
		return m, nil, false
	}
	ctx := keymap.ContextList
	if m.mode == modeFocus {
		ctx = keymap.ContextFocus
	}
	caps := m.tapCaps(ctx)
	if m.searching && m.mode == modeList {
		caps = searchCaps
	}
	hit, ok := hintAt(ansi.Strip(lines[click.Y]), click.X, caps)
	if !ok {
		return m, nil, false
	}
	if action, bound := m.km().Action(ctx, hit.key); bound && tapRefused[action] && !m.searching {
		m.errBar.text = "a tap does not run " + strings.ReplaceAll(string(action), "_", " ") + "; press " + hit.cap
		return m, nil, true
	}
	press, ok := keyPressFor(hit.key)
	if !ok {
		return m, nil, false
	}
	model, cmd := m.handleKey(press)
	return model, cmd, true
}

// hintRow reports whether a cell is on a row that prints hints and nothing
// else a tap could mean: the footer, or the rule over a focused pane. The
// rail and the preview print session names and agent output, where a word
// that reads like a key is not one.
func (m *Model) hintRow(x, y int) bool {
	if y >= m.height-m.footerRows() && y < m.height {
		return true
	}
	// The rule is the frame's top row (topRule), not the row over the pane
	// box: a banner such as the board-restart recovery notice sits between
	// the two, and box.y-1 then lands on the banner.
	box := m.pane.box
	return m.mode == modeFocus && box.ok && y == 0 && x >= box.x && x < box.x+box.width
}

// tapCaps maps each cap a hint on this screen can print to the key it names:
// every binding's keys in both spellings the legend uses, read through the
// side mirror the way the hints are, and every snippet chord.
func (m *Model) tapCaps(ctx keymap.Context) map[string]string {
	caps := map[string]string{}
	add := func(key string) {
		if key == "" {
			return
		}
		for _, cap := range []string{keymap.Display(key), keymap.Compact(key)} {
			if _, taken := caps[cap]; !taken {
				caps[cap] = key
			}
		}
	}
	for _, binding := range m.km().Bindings(ctx) {
		for _, key := range binding.Keys {
			add(m.sideKey(ctx, binding.Action, key))
		}
	}
	for _, snip := range m.snips.Snippets {
		if chord := m.liveChord(snip); chord != "" {
			add(chord)
		}
	}
	return caps
}

// hintHit is a cap found on a row: where it starts and the key it names.
type hintHit struct {
	col      int
	cap, key string
}

// hintAt finds the hint under column x of a plain-text row. A hint is a cap
// standing as its own word, followed by its label; the one under x is the
// last cap that starts at or before x, provided no hint gap (two spaces, or
// the " · " a quiet tier uses) lies between it and x, so a tap in the blank
// run after a row's last hint presses nothing.
func hintAt(line string, x int, caps map[string]string) (hintHit, bool) {
	var hits []hintHit
	for cap, key := range caps {
		for from := 0; ; {
			i := strings.Index(line[from:], cap)
			if i < 0 {
				break
			}
			start := from + i
			end := start + len(cap)
			from = start + 1
			if start > 0 && line[start-1] != ' ' {
				continue
			}
			if end < len(line) && line[end] != ' ' {
				continue
			}
			hits = append(hits, hintHit{col: textfmt.Width(line[:start]), cap: cap, key: key})
		}
	}
	// Two spellings of one key can be the same text ("esc" is both), so at
	// one column the longest cap is kept and the rest skipped.
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].col != hits[j].col {
			return hits[i].col < hits[j].col
		}
		return len(hits[i].cap) > len(hits[j].cap)
	})
	best, found := hintHit{}, false
	for _, hit := range hits {
		if hit.col > x {
			break
		}
		if found && hit.col == best.col {
			continue
		}
		best, found = hit, true
	}
	if !found {
		return hintHit{}, false
	}
	between := cellSlice(line, best.col, x+1)
	if strings.Contains(between, "  ") || strings.Contains(between, " · ") {
		return hintHit{}, false
	}
	return best, true
}

// cellSlice is the text of a plain row between two display columns.
func cellSlice(line string, from, to int) string {
	var b strings.Builder
	col := 0
	for _, r := range line {
		w := textfmt.Width(string(r))
		if col >= from && col < to {
			b.WriteRune(r)
		}
		col += w
		if col >= to {
			break
		}
	}
	return b.String()
}

// tapNamedKeys are the key names a tap can press that are not a character.
var tapNamedKeys = map[string]rune{
	"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "space": tea.KeySpace,
	"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd,
	"backspace": tea.KeyBackspace, "delete": tea.KeyDelete, "insert": tea.KeyInsert,
	"f1": tea.KeyF1, "f2": tea.KeyF2, "f3": tea.KeyF3, "f4": tea.KeyF4, "f5": tea.KeyF5, "f6": tea.KeyF6,
	"f7": tea.KeyF7, "f8": tea.KeyF8, "f9": tea.KeyF9, "f10": tea.KeyF10, "f11": tea.KeyF11, "f12": tea.KeyF12,
}

// keyPressFor is the press a key name spells, the way a terminal would have
// delivered it, so a tap goes through the same handlers a keystroke does.
func keyPressFor(name string) (tea.KeyPressMsg, bool) {
	if name == " " {
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}, true
	}
	var mod tea.KeyMod
	rest := name
	for {
		prefix, tail, ok := strings.Cut(rest, "+")
		if !ok || tail == "" {
			break
		}
		switch prefix {
		case "ctrl":
			mod |= tea.ModCtrl
		case "alt":
			mod |= tea.ModAlt
		case "shift":
			mod |= tea.ModShift
		default:
			return tea.KeyPressMsg{}, false
		}
		rest = tail
	}
	if code, ok := tapNamedKeys[rest]; ok {
		return tea.KeyPressMsg{Code: code, Mod: mod}, true
	}
	runes := []rune(rest)
	if len(runes) != 1 {
		return tea.KeyPressMsg{}, false
	}
	if mod != 0 {
		return tea.KeyPressMsg{Code: runes[0], Mod: mod}, true
	}
	return tea.KeyPressMsg{Code: runes[0], Text: rest}, true
}
