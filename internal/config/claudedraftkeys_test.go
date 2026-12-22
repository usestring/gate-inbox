package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Claude Code 2.1.322 binds ctrl+l to clearing the screen, so the shipped
// clear key left every draft standing and held the queue behind it. The
// block now stashes a draft with ctrl+s and clears with ctrl+u, one per row
// and line break of the tallest draft the board types back (thirteen rows).
func TestDefaultClaudeSetsADraftAsideWithKeysItHonours(t *testing.T) {
	cfg, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	claude := cfg.Tools["claude"]
	if !slices.Equal(claude.StashInputKeys, []string{"C-s"}) {
		t.Errorf("stash_input_keys = %q, want [C-s]", claude.StashInputKeys)
	}
	if claude.StashedLine == "" {
		t.Error("stashed_line is unset, so a stash already held would be overwritten")
	}
	if slices.Contains(claude.ClearInputKeys, "C-l") {
		t.Errorf("clear_input_keys = %q still carries ctrl+l", claude.ClearInputKeys)
	}
	if len(claude.ClearInputKeys) == 0 || claude.ClearInputKeys[0] != "C-e" {
		t.Errorf("clear_input_keys = %q, want ctrl+e first so the caret ends its line", claude.ClearInputKeys)
	}
	const rows = 13
	if kills := countKey(claude.ClearInputKeys, "C-u"); kills < 2*rows-1 {
		t.Errorf("clear_input_keys holds %d ctrl+u, want %d for %d rows with a line break between each", kills, 2*rows-1, rows)
	}
}

// A first run writes the whole default block into the operator's file, so
// every config made since clear_input_keys shipped carries ctrl+l in its own
// [tools.claude]. That copy takes the current keys; a list the operator wrote
// is theirs.
func TestLoadDirUpgradesTheShippedClaudeClearKeys(t *testing.T) {
	def, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	for _, tc := range []struct {
		name, keys string
		want       []string
	}{
		{"written by an older release", `["C-l"]`, def.Tools["claude"].ClearInputKeys},
		{"edited by hand", `["C-a", "C-k"]`, []string{"C-a", "C-k"}},
	} {
		dir := t.TempDir()
		file := "[tools.claude]\ncommand = \"claude\"\nclear_input_keys = " + tc.keys + "\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadDir(dir)
		if err != nil {
			t.Fatalf("%s: LoadDir: %v", tc.name, err)
		}
		if got := cfg.Tools["claude"].ClearInputKeys; !slices.Equal(got, tc.want) {
			t.Errorf("%s: clear_input_keys = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func countKey(keys []string, key string) int {
	n := 0
	for _, k := range keys {
		if k == key {
			n++
		}
	}
	return n
}
