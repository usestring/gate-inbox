// Package snippets is the operator's own one-key answers: a user-editable file
// of key-and-text pairs, each of which types its text into the session in front
// of you and submits it.
//
// A triage pass types the same few sentences into session after session, and
// typing them by hand was the slowest part of the pass. Every operator has a
// handful of their own, and a fleet answered mostly in stock phrases wants
// them all on a key.
//
// The file lives in the config directory beside config.toml, is written once
// with a starting set, and is then the user's to edit. Nothing rewrites it.
//
// A snippet fires two ways, and the file names both. Its bare Key answers in
// the hotkey menu, which a leader opens from the list and from inside a
// focused session and which is the whole, discoverable namespace. Its optional
// Chord is a direct binding, e.g. option+c, that sends it in one press
// without opening the menu at all. The chord is not derived from the key: the
// file spells it out, so the two can differ, either can be absent, and § and ±
// -- not letters a modifier can carry -- can stay menu-only. A lettered entry
// that leaves the field out entirely keeps option+shift+<key>, the chord it
// had before the file named one; see legacyChords. The chord is the
// fast path an operator wants when the sentence is known.
//
// The default chord is option+<key>. The key map splits the modifiers: ctrl
// letters and option punctuation are the manager's, and option letters are
// left to snippets, so no manager binding claims one. ctrl+super never
// reaches a terminal TUI at all -- macOS keeps Cmd for its own shortcuts, and
// the only encoding is a kitty-protocol CSI-u tmux never forwards -- so
// option+command is undeliverable. The agent still loses whatever chord an
// operator binds, readline's option+b/f/d among them; that is the cost of a
// one-press snippet and the reason a chord only binds when the file names it.
//
// One key sits outside both, on the physical key left of 1 where the
// triage keys already are, so the sentence sent most often belongs under that
// hand too. It is an exception rather than a second namespace.
//
// ± binds bare. The manager claims no ± of its own, and it is a character no
// agent CLI wants, so taking it costs the pane a key it was never sent. See
// PlusMinusKey.
package snippets

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// SectionKey is a legal menu key on the physical key left of 1, where the
// triage keys already are. It reads as a bare key in the menu like every
// other snippet; a bare § outside the menu still hands over, which is why the
// menu is the only place it answers. Not every keyboard has the key, so it is
// not the hand-over's only default: ctrl+. is.
const SectionKey = "§"

// PlusMinusKey is the one snippet key with no modifier at all: shifted §, so
// the same physical key as the handover. It carries no chord because it needs
// none -- nothing behind the manager binds ±, and the manager binds nothing
// on it -- and because a bare key is what the hand already expects there.
//
// Being bare, it is also text, so a text input keeps it as the character it
// types rather than reading it as the snippet: see Bare.
const PlusMinusKey = "±"

// Snippet is one key and what it sends.
type Snippet struct {
	// Key is the menu key: a single letter a-z, or one of the two keys on
	// the physical key left of 1, § and ±.
	Key string `json:"key"`
	// Label is what the footer calls it. Empty falls back to the text itself,
	// which is usually short enough to read.
	Label string `json:"label,omitempty"`
	// Preview overrides the menu text without changing what the key sends.
	// Empty falls back to Label, then Text.
	Preview string `json:"preview,omitempty"`
	// Chord is the direct binding that sends this snippet in one press from
	// the list or a focused session, without opening the hotkey menu, e.g.
	// "option+c" (spelled "alt+c" works too). Empty leaves the
	// snippet on the menu alone, which is how § and ± stay. A lettered entry
	// in the file that leaves the field out keeps option+shift+<key>, the
	// chord every letter carried before the file named it: see legacyChords.
	Chord string `json:"chord,omitempty"`
	// Text is what is typed into the session.
	Text string `json:"text"`
	// AutoSubmit says whether the key presses Enter after typing Text. Every
	// entry the board writes spells it out, so the file shows the switch
	// exists; an entry that leaves it out submits, as every snippet did
	// before it was a choice. false types the text and leaves it in the
	// prompt for the operator to finish.
	AutoSubmit *bool `json:"autoSubmit"`

	// chordOmitted records a file entry with no chord field at all, as
	// opposed to one that wrote "chord": "" to leave the menu alone.
	chordOmitted bool
}

// UnmarshalJSON reads an entry and notes whether it named a chord, so a file
// written before the field existed keeps the chords it always had.
func (s *Snippet) UnmarshalJSON(data []byte) error {
	type plain Snippet
	if err := json.Unmarshal(data, (*plain)(s)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	s.chordOmitted = true
	for name := range fields {
		// encoding/json matches field names case-insensitively, so "Chord"
		// set the field and counts as named.
		if strings.EqualFold(name, "chord") {
			s.chordOmitted = false
		}
	}
	return nil
}

// Submits reports whether the snippet presses Enter after its text.
func (s Snippet) Submits() bool { return s.AutoSubmit == nil || *s.AutoSubmit }

// Binding is the key as the TUI reports it, ready to compare against a
// keypress. Every snippet binds its bare key: the menu reads bare keys, and
// ± binds bare everywhere.
func (s Snippet) Binding() string { return s.Key }

// Bare reports whether the binding is a plain character, which a text input
// has to keep as the character it types.
func (s Snippet) Bare() bool { return s.Key == PlusMinusKey }

// IsBinding reports whether a keypress could name a snippet outside the menu.
// Only the bare ± key binds there; every other snippet answers to its bare
// key in the menu alone, so an ordinary key is never a snippet anywhere the
// operator is typing. The manager asks this of every key it sees, so it
// settles that overwhelmingly common answer without walking the set.
func IsBinding(binding string) bool { return binding == PlusMinusKey }

// Title is what a surface should call this snippet.
func (s Snippet) Title() string {
	if s.Label != "" {
		return s.Label
	}
	return s.Text
}

// Quoted is the snippet's text as commentary names it.
func (s Snippet) Quoted() string { return "“" + s.Text + "”" }

// Set is a loaded file: the snippets that bound, and the entries that did not.
//
// Problems travel with the set rather than replacing it, because a rejected
// key is otherwise one that silently does nothing. One typo must not cost the
// operator the other six snippets, and it must not be invisible either: the
// viewer prints these, so "why did 1 stop working" is answered on the screen
// that lists the snippets.
type Set struct {
	Snippets []Snippet
	Problems []string
}

// Get returns the snippet a keypress names.
func (s Set) Get(binding string) (Snippet, bool) {
	for _, snip := range s.Snippets {
		if snip.Binding() == binding {
			return snip, true
		}
	}
	return Snippet{}, false
}

// ChordKey is the snippet's chord spelled the way the TUI reports a press, so
// it can be compared against a key map: "" when it has none.
func (s Snippet) ChordKey() string {
	if s.Chord == "" {
		return ""
	}
	return normalizeChord(s.Chord)
}

// Chord returns the snippet a direct chord names, the counterpart to Get for
// the binding in Snippet.Chord. Both sides are normalized, so the file may
// spell the modifier "option" and a keypress "alt" and still meet.
func (s Set) Chord(chord string) (Snippet, bool) {
	want := normalizeChord(chord)
	if want == "" {
		return Snippet{}, false
	}
	for _, snip := range s.Snippets {
		if snip.Chord != "" && normalizeChord(snip.Chord) == want {
			return snip, true
		}
	}
	return Snippet{}, false
}

// normalizeChord is the form a chord is compared in: case folded, the Mac
// spellings mapped to the names bubbletea reports, and the modifiers in the
// order bubbletea prints them, so option+shift+c, alt+shift+C and shift+alt+c
// are one chord.
func normalizeChord(chord string) string {
	mods, key, ok := splitChord(chord)
	if !ok {
		return spellChord(chord)
	}
	var out strings.Builder
	for _, mod := range modifierOrder {
		if slices.Contains(mods, mod) {
			out.WriteString(mod + "+")
		}
	}
	return out.String() + key
}

// modifierOrder is the order bubbletea writes a key's modifiers in.
var modifierOrder = []string{"ctrl", "alt", "shift", "meta", "hyper", "super"}

func spellChord(chord string) string {
	chord = strings.ToLower(strings.TrimSpace(chord))
	chord = strings.ReplaceAll(chord, "⌥", "alt+")
	chord = strings.ReplaceAll(chord, "option", "alt")
	chord = strings.ReplaceAll(chord, "⌘", "super+")
	chord = strings.ReplaceAll(chord, "cmd", "super")
	return chord
}

// splitChord parses a chord into its modifiers and key, ok=false when any
// modifier is unknown or repeated, the key is one no keypress names, or either
// side is empty. A repeat is
// refused rather than collapsed: alt+alt+d would otherwise normalize to alt+d
// and take a broader chord than the file wrote.
func splitChord(chord string) (mods []string, key string, ok bool) {
	chord = spellChord(chord)
	rest := ""
	if strings.HasSuffix(chord, "++") {
		key, rest = "+", strings.TrimSuffix(chord, "++")
	} else if i := strings.LastIndex(chord, "+"); i >= 0 {
		key, rest = chord[i+1:], chord[:i]
	}
	if !chordKey(key) || rest == "" {
		return nil, "", false
	}
	mods = strings.Split(rest, "+")
	for i, mod := range mods {
		if !slices.Contains(modifierOrder, mod) || slices.Contains(mods[:i], mod) {
			return nil, "", false
		}
	}
	return mods, key, true
}

// chordKey reports whether a keypress can name key. A typo like alt+banana
// would otherwise load cleanly and sit in the footer as a binding nothing can
// press; the key map has the same question about keys.toml, so the answer is
// shared with it.
func chordKey(key string) bool {
	_, ok := keymap.DeliverableKey(key)
	return ok
}

// Path is the snippets file inside the config directory.
func Path(dir string) string { return filepath.Join(dir, "snippets.json") }

// progressText is the sentence on §, and it is deliberately the operator's own
// words rather than a synthesised instruction.
//
// It is pressed mostly on a session that is itself running a fan-out of
// children, so what it asks for is the whole workstream -- every pull request
// and where it stands -- rather than the file in front of that agent. It asks
// for an answer on the pane and nothing else: a key that could send something
// outward would be one the operator had to think before pressing.
const progressText = "summarise all current progress in bullet points, " +
	"including every PR link and its status, and what the next steps are " +
	"— or, if all the work here is finished, say so"

// dedupeText is the sentence on s. It is pressed when the board shows two or
// more sessions on one piece of work, so it names the tools that find and
// reach the others and leaves one owner holding the branch and PRs; a session
// that hands off stops rather than racing the owner to push or merge.
const dedupeText = "Check whether other sessions are working on the same thing as you. " +
	"Call list_sessions, then read_session on any whose name, task or branch looks like it overlaps your objective. " +
	"If two or more sessions, you included, are doing the same work, agree on one owner using send_session. " +
	"Pick the session that is furthest along, or the one with the open PR if only one has a PR. " +
	"Every other session sends the owner its branch, PR links, findings and anything still unfinished, then stops. " +
	"It doesn't push, merge or close a PR that the owner now holds. " +
	"If you are not the owner, hand off and stop. If you are, take in what the others send and carry on. " +
	"If nothing overlaps, say so in one line and continue."

// While a dialog is held the menu reads a through e as its choices 1 through
// 5, so continue sits on t rather than losing its key to them.
//
// Defaults are written on first run and are then the user's to edit. They are
// the answers the v1 inbox offered as one-tap shortcuts, plus the handful an
// operator sends most -- yes, continue, explain again -- because
// the file exists to be rewritten, and an empty one would not show what an
// entry looks like.
//
// Nothing rewrites a file that already exists, so an operator who has one adds
// a new default by hand. That is the same deliberate rule Load follows, and it
// costs a default reaching them late rather than their own edits being lost.
func Defaults() []Snippet {
	submit := func(key, label, text string) Snippet {
		yes := true
		return Snippet{Key: key, Chord: defaultChord(key), Label: label, Text: text, AutoSubmit: &yes}
	}
	return []Snippet{
		submit("y", "yes", "yes"),
		submit("t", "continue", "continue"),
		submit("e", "tldr", "tldr explain simply"),
		submit("w", "wake up", "Auto wake-up: the previous turn died on a transient API error. "+
			"Continue where you left off."),
		submit("n", "needs?", "Briefly summarize what still needs to happen in this session, including any "+
			"outstanding work, blockers, or dependencies. If the session is complete, say so."),
		submit("f", "fix it", "fix it"),
		submit("j", "judgment", "use your judgment"),
		submit("q", "ask again", "Ask me again"),
		submit("r", "try again", "try again"),
		submit("p", "progress", progressText),
		submit("s", "dedupe", dedupeText),
	}
}

// defaultChord is the chord a first-run entry carries: option+<key> for a
// letter, none for § and ±. The file spells it out afterwards, so an operator
// can change it or drop it.
func defaultChord(key string) string {
	if !singleLetter(key) {
		return ""
	}
	return "alt+" + key
}

// legacyChord is the chord a letter carried before the file could name one.
func legacyChord(key string) string { return "alt+shift+" + key }

// Load reads the snippets file, writing the defaults first when it does not
// exist yet, and merges the distribution's entries under it: see
// UseDistribution.
//
// A file that exists but will not parse returns an error and NO snippets rather
// than silently substituting the defaults: the user edited that file on
// purpose, and binding keys to a version of it they deleted would be worse than
// making them fix a comma. An entry that parses but cannot bind is a Problem —
// see Set.
func Load(dir string) (Set, error) {
	supplied := currentDistribution()
	return load(Path(dir), firstRun(supplied), supplied, false)
}

func LaunchPath(dir string) string { return filepath.Join(dir, "launch_snippets.json") }

func LoadLaunch(dir string) (Set, error) {
	return load(LaunchPath(dir), []Snippet{{Key: "1", Label: "clear disk space", Text: "clear disk space"}}, nil, true)
}

func load(path string, defaults, supplied []Snippet, launch bool) (Set, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if encoded, err := json.MarshalIndent(defaults, "", "  "); err == nil {
			_ = os.WriteFile(path, append(encoded, '\n'), 0o644)
		}
		if !launch && len(supplied) == 0 {
			return Set{Snippets: defaults}, nil
		}
		return validateCategory(underlay(defaults, supplied), launch), nil
	}
	if err != nil {
		return Set{}, err
	}
	var parsed []Snippet
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Set{}, fmt.Errorf("%s: %w", path, err)
	}
	return validateCategory(underlay(parsed, supplied), launch), nil
}

// validate keeps the entries that can bind and says why the rest cannot.
func validate(parsed []Snippet) Set {
	return validateCategory(parsed, false)
}

func validateCategory(parsed []Snippet, launch bool) Set {
	var set Set
	taken := map[string]int{}
	chords := map[string]int{}
	var legacy []int
	for i, snip := range parsed {
		omitted := snip.chordOmitted
		snip.chordOmitted = false
		snip.Key = strings.ToLower(strings.TrimSpace(snip.Key))
		snip.Label = strings.TrimSpace(snip.Label)
		snip.Preview = strings.TrimSpace(snip.Preview)
		snip.Chord = strings.TrimSpace(snip.Chord)
		// Only the text's edges: a snippet is a message, and an operator who
		// wrote one across several lines meant those lines.
		snip.Text = strings.TrimSpace(snip.Text)
		if launch {
			snip.Chord, omitted = "", false
		}
		switch {
		case snip.Key == "":
			set.Problems = append(set.Problems, entry(i, snip)+"has no key")
		case launch && !legalKey(snip.Key) && !(len(snip.Key) == 1 && snip.Key[0] >= '0' && snip.Key[0] <= '9'):
			set.Problems = append(set.Problems, entry(i, snip)+"key "+quote(snip.Key)+" must be a single letter a-z, digit 0-9, "+SectionKey+" or "+PlusMinusKey)
		case !launch && !legalKey(snip.Key):
			// Letters, § and ±. The menu reads bare keys, so every letter
			// binds -- including i and m, which no chord could carry -- and
			// § and ± earn their places on the physical key left of 1.
			set.Problems = append(set.Problems,
				entry(i, snip)+"key "+quote(snip.Key)+" must be a single letter a-z, "+SectionKey+" or "+PlusMinusKey)
		case launch && strings.HasPrefix(snip.Text, "-"):
			set.Problems = append(set.Problems, entry(i, snip)+"launch prompt cannot start with a flag")
		case snip.Text == "":
			set.Problems = append(set.Problems, entry(i, snip)+"sends nothing")
		case snip.Chord != "" && !legalChord(snip.Chord):
			// A direct chord must hold a modifier: a bare character is the
			// menu's namespace and would be stolen from every pane it types
			// into. The menu key is where a bare binding belongs.
			set.Problems = append(set.Problems,
				entry(i, snip)+"chord "+quote(snip.Chord)+" must be a modifier and a key, like option+"+snip.Key)
		case snip.Chord != "" && shiftsASymbol(snip.Chord):
			// Most terminals fold shift into the symbol it types -- option+
			// shift+1 arrives as option+! -- and which symbol is the keyboard
			// layout's to say, so the chord names the symbol itself.
			set.Problems = append(set.Problems,
				entry(i, snip)+"chord "+quote(snip.Chord)+" shifts a key with no case; name the character shift types instead, like option+!")
		case snip.Chord != "" && normalizeChord(snip.Chord) == reservedChord:
			// ctrl+c quits from every screen ahead of the key map, so a
			// snippet on it could never send from the list and would only
			// take ctrl+c from the focused pane.
			set.Problems = append(set.Problems,
				entry(i, snip)+"chord "+quote(snip.Chord)+" is reserved: it quits the manager")
		default:
			if first, dup := taken[snip.Key]; dup {
				set.Problems = append(set.Problems,
					entry(i, snip)+"repeats "+snip.Binding()+", already bound by entry "+
						strconv.Itoa(first+1))
				continue
			}
			if snip.Chord != "" {
				if first, dup := chords[normalizeChord(snip.Chord)]; dup {
					set.Problems = append(set.Problems,
						entry(i, snip)+"repeats chord "+quote(snip.Chord)+", already bound by entry "+
							strconv.Itoa(first+1))
					continue
				}
				chords[normalizeChord(snip.Chord)] = i
			}
			taken[snip.Key] = i
			if snip.Chord == "" && omitted && singleLetter(snip.Key) {
				legacy = append(legacy, len(set.Snippets))
			}
			set.Snippets = append(set.Snippets, snip)
		}
	}
	legacyChords(set.Snippets, legacy, chords)
	// Ordered by key so every surface that lists them — the key map, the
	// footer, the quick bar — agrees, whatever order the file was written in.
	sort.Slice(set.Snippets, func(a, b int) bool {
		return set.Snippets[a].Key < set.Snippets[b].Key
	})
	return set
}

// legacyChords gives each entry that never named a chord the one its letter
// carried before the file could: option+shift+<key>. A file written then has
// no chord field anywhere, and losing every one-press key on upgrade, with
// nothing on screen saying why, would be worse than keeping them. It runs
// after every written chord is known, so a chord the file names outright
// keeps it and the older entry falls back to the menu alone.
func legacyChords(kept []Snippet, legacy []int, chords map[string]int) {
	for _, i := range legacy {
		chord := legacyChord(kept[i].Key)
		if _, dup := chords[chord]; dup {
			continue
		}
		chords[chord] = -1
		kept[i].Chord = chord
	}
}

// entry names an offending line the way the file numbers it, so a problem
// points at something the operator can find by counting.
func entry(index int, snip Snippet) string {
	name := "entry " + strconv.Itoa(index+1)
	if snip.Label != "" {
		name += " (" + snip.Label + ")"
	}
	return name + ": "
}

// legalKey is what may bind in the menu: the alphabet, plus the two keys on
// the physical key left of 1.
func legalKey(key string) bool {
	return singleLetter(key) || key == SectionKey || key == PlusMinusKey
}

// shiftsASymbol reports a chord that holds shift on a single character with no
// case, like alt+shift+1. Named keys keep shift as a modifier and are fine.
func shiftsASymbol(chord string) bool {
	mods, key, ok := splitChord(chord)
	if !ok || !slices.Contains(mods, "shift") || utf8.RuneCountInString(key) != 1 {
		return false
	}
	r, _ := utf8.DecodeRuneInString(key)
	return !unicode.IsLetter(r)
}

// legalChord is what may bind directly: known modifiers and a nonempty key, at
// least one modifier beyond shift, so a direct binding never takes a character
// the pane was owed -- "+" alone, or shift+d, which is just a typed D.
func legalChord(chord string) bool {
	mods, _, ok := splitChord(chord)
	return ok && slices.ContainsFunc(mods, func(mod string) bool { return mod != "shift" })
}

// reservedChord is the one key the manager reads ahead of every key map, so
// no snippet may bind it.
const reservedChord = "ctrl+c"

func singleLetter(key string) bool {
	runes := []rune(key)
	return len(runes) == 1 && runes[0] >= 'a' && runes[0] <= 'z'
}

func quote(s string) string { return "“" + s + "”" }
