package config

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Why the import left a key of the operator's file out of the store.
const (
	DroppedDefault  = "same as the default"
	DroppedNoEffect = "the board already uses another value for it"
	DroppedUnknown  = "no setting reads it"
	DroppedRetired  = "its section is no longer read"
)

// ImportPlan is what importing a config.toml stores: only the keys whose
// value the board would not have reached without them. A key equal to the
// default is left out so it follows the default from then on.
type ImportPlan struct {
	Overrides Overrides
	// Kept are the keys stored, Added the ones among them the file did
	// not write but the board read as something other than the default
	// (a tool block with no shell = true, read as not a shell), and
	// Dropped the file's other keys with why each was left out.
	Kept    []string
	Added   []string
	Dropped []DroppedKey
}

// DroppedKey is one key of the operator's file the import did not store.
type DroppedKey struct {
	Key    string
	Reason string
}

// PlanImport reads data, a config.toml at path, as the board read it before
// the move, and works out the overrides that give the same config. It
// refuses rather than plan an import that would change a setting: the
// operator's file stays in place until it can be imported exactly.
func PlanImport(path string, data []byte) (ImportPlan, error) {
	before, err := loadLegacy(path, data)
	if err != nil {
		return ImportPlan{}, err
	}
	var table map[string]any
	if _, err := toml.Decode(string(data), &table); err != nil {
		return ImportPlan{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	plan := ImportPlan{Overrides: Overrides{}}
	for _, section := range retiredSections {
		if sub, ok := table[section]; ok {
			for key := range Flatten(map[string]any{section: sub}) {
				plan.Dropped = append(plan.Dropped, DroppedKey{key, DroppedRetired})
			}
			delete(table, section)
		}
	}
	all := Flatten(table)
	_, unknown, err := resolve(all)
	if err != nil {
		return ImportPlan{}, fmt.Errorf("config %s: %w", path, err)
	}
	for _, key := range unknown {
		plan.Dropped = append(plan.Dropped, DroppedKey{key, DroppedUnknown})
		delete(all, key)
	}
	base, err := baseTable()
	if err != nil {
		return ImportPlan{}, err
	}
	for key, value := range all {
		parts, err := SplitKey(key)
		if err != nil {
			return ImportPlan{}, err
		}
		if fallback, ok := lookupPath(base, parts); ok && SameValue(value, fallback) {
			plan.Dropped = append(plan.Dropped, DroppedKey{key, DroppedDefault})
			continue
		}
		plan.Overrides[key] = value
	}
	if err := plan.matchSettings(before); err != nil {
		return ImportPlan{}, fmt.Errorf("config %s: importing it %w; it is left in place", path, err)
	}
	// A value the board replaces on reading -- an older release's built-in
	// pattern the backfill upgrades -- would only pin the operator to
	// whatever replaces it today. Each one is dropped only if the config
	// stays the same without it.
	want := Settings(before)
	for _, key := range slices.Sorted(maps.Keys(plan.Overrides)) {
		if slices.Contains(plan.Added, key) {
			continue
		}
		without := maps.Clone(plan.Overrides)
		delete(without, key)
		cfg, _, err := resolve(without)
		if err != nil || !maps.Equal(Settings(cfg), want) {
			continue
		}
		plan.Overrides = without
		plan.Dropped = append(plan.Dropped, DroppedKey{key, DroppedNoEffect})
	}
	after, _, err := resolve(plan.Overrides)
	if err != nil {
		return ImportPlan{}, fmt.Errorf("config %s: %w", path, err)
	}
	if diff := DiffSettings(before, after); len(diff) > 0 {
		return ImportPlan{}, fmt.Errorf("config %s: importing it would change %s; it is left in place", path, strings.Join(diff, ", "))
	}
	plan.Kept = slices.Sorted(maps.Keys(plan.Overrides))
	slices.SortFunc(plan.Dropped, func(a, b DroppedKey) int { return strings.Compare(a.Key, b.Key) })
	return plan, nil
}

// matchSettings adds an override for each setting the plan's overrides
// would read differently from before. The layers fill a key a tool block
// leaves out from the built-in block of the same name, where the old reading
// left some of them empty: a [tools.terminal] with no shell = true was not a
// shell. Spelling that value out keeps the board reading it the same.
func (p *ImportPlan) matchSettings(before Config) error {
	after, _, err := resolve(p.Overrides)
	if err != nil {
		return err
	}
	added, err := spellOut(p.Overrides, before, DiffSettings(before, after))
	if err != nil {
		return err
	}
	p.Added = append(p.Added, added...)
	slices.Sort(p.Added)
	p.Added = slices.Compact(p.Added)
	return nil
}

// spellOut sets in o, for each of settings, the value want has for it, and
// names the keys it set that o did not have.
func spellOut(o Overrides, want Config, settings []string) ([]string, error) {
	if len(settings) == 0 {
		return nil, nil
	}
	var encoded bytes.Buffer
	if err := toml.NewEncoder(&encoded).Encode(want); err != nil {
		return nil, err
	}
	var table map[string]any
	if _, err := toml.Decode(encoded.String(), &table); err != nil {
		return nil, err
	}
	var added []string
	for _, setting := range settings {
		// A setting inside an array of tables is set by its whole array.
		key, _, _ := strings.Cut(setting, "[")
		parts, err := SplitKey(key)
		if err != nil {
			return nil, err
		}
		value, ok := lookupPath(table, parts)
		if !ok {
			return nil, fmt.Errorf("would change %s, which an override cannot leave unset", setting)
		}
		canonical := JoinKey(parts...)
		if _, exists := o[canonical]; !exists {
			added = append(added, canonical)
		}
		o[canonical] = value
	}
	return added, nil
}

// ExportTOML writes overrides as a config.toml would hold them.
func ExportTOML(overrides Overrides) (string, error) {
	table, err := overrides.Table()
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(table); err != nil {
		return "", err
	}
	return b.String(), nil
}

// LegacyTOML is overrides as a config.toml a build from before the store
// reads into the same config: the overrides, plus each value that build
// would read differently without it spelled out (a tool block it would not
// fill from the built-in one). It is what stepping the store down past the
// config's migration writes back for the older build.
func LegacyTOML(overrides Overrides) (string, error) {
	want, _, err := resolve(overrides)
	if err != nil {
		return "", err
	}
	out := maps.Clone(overrides)
	text, err := ExportTOML(out)
	if err != nil {
		return "", err
	}
	got, err := loadLegacy("export", []byte(text))
	if err != nil {
		return "", err
	}
	if _, err := spellOut(out, want, DiffSettings(want, got)); err != nil {
		return "", err
	}
	if text, err = ExportTOML(out); err != nil {
		return "", err
	}
	if got, err = loadLegacy("export", []byte(text)); err != nil {
		return "", err
	}
	if diff := DiffSettings(want, got); len(diff) > 0 {
		return "", fmt.Errorf("an older build would read %s differently", strings.Join(diff, ", "))
	}
	return text, nil
}

// Report is the import's account for the operator: what it stored, and each
// key of their file it left out and why.
func (p ImportPlan) Report(file string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Imported %s into the board's store. The file stays where it is for builds before this one, "+
		"which still read it; this build no longer reads it, and says so if it changes.\n", file)
	b.WriteString("Only settings that differ from the defaults are kept, so every other setting follows the defaults of later releases.\n\n")
	fmt.Fprintf(&b, "Kept (%d):\n", len(p.Kept))
	for _, key := range p.Kept {
		note := ""
		if slices.Contains(p.Added, key) {
			note = "  (not in the file; set to what the board read without it)"
		}
		fmt.Fprintf(&b, "  %s%s\n", key, note)
	}
	fmt.Fprintf(&b, "\nLeft out (%d):\n", len(p.Dropped))
	for _, dropped := range p.Dropped {
		fmt.Fprintf(&b, "  %s: %s\n", dropped.Key, dropped.Reason)
	}
	return b.String()
}
