package keymap

// What a key name may be.
//
// A binding is a name, and the name is only worth writing down if a press can
// arrive spelling it. keys.toml is hand-edited, so a name that nothing can
// press used to load cleanly and sit on the board as a key that does nothing --
// the operator presses it, nothing happens, and the file's promise that
// "anything this file gets wrong is reported" is not kept. snippets.json
// already refuses alt+banana for the same reason; this is that check, in one
// place, for both files.

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// namedKeys is every non-function key bubbletea names rather than prints.
var namedKeys = []string{
	"backspace", "begin", "capslock", "comma", "delete", "div", "down", "end", "enter",
	"equal", "esc", "find", "home", "insert", "isolevel3shift", "isolevel5shift", "left",
	"leftalt", "leftctrl", "lefthyper", "leftmeta", "leftshift", "leftsuper", "lowervol",
	"mediafastforward", "medianext", "mediapause", "mediaplay", "mediaplaypause", "mediaprev",
	"mediarecord", "mediareverse", "mediarewind", "mediastop", "menu", "minus", "mul", "mute",
	"numlock", "pause", "period", "pgdown", "pgup", "plus", "printscreen", "raisevol", "right",
	"rightalt", "rightctrl", "righthyper", "rightmeta", "rightshift", "rightsuper", "scrolllock",
	"select", "sep", "space", "tab", "up",
}

// modifierKeys are the names of the modifier keys themselves, which a terminal
// reports as keys of their own only under a kitty-protocol mode (CSI-u) that
// tmux never forwards. They are in namedKeys because they are key names, and
// they are called out here because on their own they are names nothing can
// press: a binding must carry a real key beside them.
var modifierKeys = []string{
	"capslock", "leftalt", "leftctrl", "lefthyper", "leftmeta", "leftshift", "leftsuper",
	"numlock", "rightalt", "rightctrl", "righthyper", "rightmeta", "rightshift", "rightsuper",
	"scrolllock",
}

// modifierParts are the words a chord is spelled with, in the order bubbletea
// prints them. A part that is not one of these has to be the key.
var modifierParts = []string{"ctrl", "alt", "shift", "meta", "hyper", "super", "capslock", "scrolllock", "numlock"}

// DeliverableKey says whether a press can ever arrive as name, and why not when
// it cannot. The reason is written to read as the rest of the sentence a
// problem prints: `list: "leftctrl" <reason>`.
func DeliverableKey(name string) (reason string, ok bool) {
	// A space is a key: the catalog spells it " ", and a press of it arrives
	// with the text it types, so only an empty name is nothing.
	if name == "" {
		return "is not a key", false
	}
	// A single rune is its own key: the plus key is named "+" and must not be
	// read as a chord ending in nothing.
	if utf8.RuneCountInString(name) == 1 {
		return "", true
	}
	key, parts := lastKeyPart(name)
	if key == "" {
		return "is not a key", false
	}
	seen := map[string]bool{}
	for _, part := range parts {
		if !slices.Contains(modifierParts, part) {
			return "is not a key", false
		}
		if seen[part] {
			return "names the same modifier twice", false
		}
		seen[part] = true
	}
	if slices.Contains(modifierKeys, key) {
		return "is a modifier on its own, which no terminal reports as a keypress; give it a key beside it", false
	}
	if utf8.RuneCountInString(key) == 1 {
		return "", true
	}
	if digits, cut := strings.CutPrefix(key, "f"); cut {
		if n, err := strconv.Atoi(digits); err == nil && n >= 1 && n <= 63 && strconv.Itoa(n) == digits {
			return "", true
		}
	}
	if slices.Contains(namedKeys, key) {
		return "", true
	}
	return "is not a key", false
}

// lastKeyPart splits a key name into the key it names and the modifier words in
// front of it. A name ending in "++" names the plus key, the way a chord has to
// spell it; anything else is split on the last "+", so a modifier left with
// nothing after it comes back as an empty key rather than as a modifier.
func lastKeyPart(name string) (key string, parts []string) {
	if rest, cut := strings.CutSuffix(name, "++"); cut {
		return "+", strings.Split(rest, "+")
	}
	if i := strings.LastIndex(name, "+"); i >= 0 {
		return name[i+1:], strings.Split(name[:i], "+")
	}
	return name, nil
}
