package keymap

import (
	"strings"
	"testing"
)

// Every name the board writes itself has to pass the same check a hand-edited
// file does, or the check is a rule for the operator and not a fact about what
// a terminal can send.
func TestTheCatalogBindsOnlyKeysAPressCanSpell(t *testing.T) {
	for _, binding := range Catalog {
		for _, key := range binding.Keys {
			if reason, ok := DeliverableKey(key); !ok {
				t.Errorf("%s.%s binds %q: %s", binding.Context, binding.Action, key, reason)
			}
		}
	}
}

func TestDeliverableKey(t *testing.T) {
	for _, tc := range []struct {
		key  string
		ok   bool
		why  string
		note string
	}{
		{key: "F", ok: true, note: "a shifted letter, as fold all is bound"},
		{key: "ctrl+n", ok: true, note: "a chord"},
		{key: "ctrl+alt+t", ok: true, note: "two modifiers"},
		{key: "ctrl+up", ok: true, note: "a chord over a named key"},
		{key: "enter", ok: true, note: "a named key"},
		{key: "f3", ok: true, note: "a function key"},
		{key: "f63", ok: true, note: "the last function key a terminal sends"},
		{key: " ", ok: true, note: "space, as the catalog spells it"},
		{key: "§", ok: true, note: "the section key"},
		{key: "ctrl+/", ok: true, note: "punctuation under a modifier"},
		{key: "leftctrl", ok: false, why: "is a modifier on its own",
			note: "the binding an operator wrote by hand and pressed for nothing"},
		{key: "rightshift", ok: false, why: "is a modifier on its own", note: "the other side"},
		{key: "ctrl+leftalt", ok: false, why: "is a modifier on its own", note: "a chord of nothing"},
		{key: "alt+banana", ok: false, why: "is not a key", note: "a typo"},
		{key: "ctrl+", ok: false, why: "is not a key", note: "a modifier with no key"},
		{key: "f64", ok: false, why: "is not a key", note: "past the last function key"},
		{key: "ctrl+ctrl+n", ok: false, why: "names the same modifier twice", note: "a repeated modifier"},
		{key: "banana+ctrl", ok: false, why: "is not a key", note: "an invented modifier"},
	} {
		reason, ok := DeliverableKey(tc.key)
		if ok != tc.ok {
			t.Errorf("DeliverableKey(%q) = %v (%s), want %v: %s", tc.key, ok, reason, tc.ok, tc.note)
			continue
		}
		if !tc.ok && !strings.HasPrefix(reason, tc.why) {
			t.Errorf("DeliverableKey(%q) refused with %q, want it to start %q", tc.key, reason, tc.why)
		}
	}
}

// The one failure this check was written for: a key nothing can press builds
// cleanly, prints in the key map, and does nothing when pressed. It is a
// problem now, and the action keeps the default it had.
func TestAKeyNoPressCanSpellIsReported(t *testing.T) {
	m, problems := New(Overrides{ContextList: {FoldAll: {"leftctrl"}}})
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want the one dead key", problems)
	}
	if got := problems[0]; got.Action != FoldAll || got.Key != "leftctrl" {
		t.Fatalf("problem = %+v, want it to name fold_all on leftctrl", got)
	}
	if got := m.Key(ContextList, FoldAll); got != "F" {
		t.Errorf("a refused override left fold_all on %q, want its default", got)
	}
}

// A phone's SSH client speaks the legacy key encoding from an ASCII keyboard,
// so a hint for it may only name the keys that encoding has a byte for.
func TestPlainTerminalKey(t *testing.T) {
	for key, want := range map[string]bool{
		"j": true, "G": true, "?": true, "+": true, " ": true,
		"enter": true, "esc": true, "tab": true, "shift+tab": true, "up": true, "pgdown": true, "f3": true,
		"ctrl+q": true, `ctrl+\`: true, "ctrl+]": true, "ctrl+_": true, "ctrl+^": true, "ctrl+@": true, "ctrl+space": true,
		"alt+y": true, "alt+,": true, "alt+.": true, `alt+\`: true, "ctrl+alt+s": true, "alt+up": true,
		"ctrl+.": false, "ctrl+/": false, "ctrl+,": false, "ctrl+1": false, "ctrl++": false,
		"ctrl+i": false, "ctrl+m": false, "ctrl+[": false,
		"§": false, "±": false, "f13": false, "ctrl+up": false, "shift+up": false, "ctrl+shift+t": false,
		"ctrl+enter": false, "super+k": false, "": false, "banana": false,
	} {
		if got := PlainTerminalKey(key); got != want {
			t.Errorf("PlainTerminalKey(%q) = %v, want %v", key, got, want)
		}
	}
}
