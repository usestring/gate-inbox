package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestKeysSplitAndJoinAsTOMLDoes(t *testing.T) {
	for _, tc := range []struct {
		key   string
		parts []string
		join  string
	}{
		{"poll_interval", []string{"poll_interval"}, "poll_interval"},
		{"tools.claude.compact_window.high", []string{"tools", "claude", "compact_window", "high"}, "tools.claude.compact_window.high"},
		{`extensions."my.ext".enabled`, []string{"extensions", "my.ext", "enabled"}, `extensions."my.ext".enabled`},
		{`tools . "claude" . models`, []string{"tools", "claude", "models"}, "tools.claude.models"},
		{`device.'a "b"'.x`, []string{"device", `a "b"`, "x"}, `device."a \"b\"".x`},
	} {
		parts, err := SplitKey(tc.key)
		if err != nil || !slices.Equal(parts, tc.parts) {
			t.Errorf("SplitKey(%q) = %q, %v; want %q", tc.key, parts, err, tc.parts)
			continue
		}
		if got := JoinKey(parts...); got != tc.join {
			t.Errorf("JoinKey(%q) = %q, want %q", parts, got, tc.join)
		}
	}
	for _, bad := range []string{"", "tools.", ".tools", `tools."open`, "a b", "tools..claude"} {
		if parts, err := SplitKey(bad); err == nil {
			t.Errorf("SplitKey(%q) = %q, want an error", bad, parts)
		}
	}
}

// A value keeps its TOML type through the store: a float stays a float even
// when it is whole, an array of tables stays one.
func TestValuesKeepTheirTypeThroughTheStore(t *testing.T) {
	for _, value := range []any{
		"3s", int64(400000), 1.0, 0.25, true,
		[]any{"opus", "sonnet"},
		[]map[string]any{{"state": "waiting", "pattern": "x"}},
		map[string]any{"high": int64(1)},
	} {
		text, err := EncodeValue(value)
		if err != nil {
			t.Fatalf("EncodeValue(%#v): %v", value, err)
		}
		back, err := DecodeValue(text)
		if err != nil {
			t.Fatalf("DecodeValue(%s): %v", text, err)
		}
		if !SameValue(value, back) {
			t.Errorf("%#v came back as %#v (%s)", value, back, text)
		}
	}
	if text, _ := EncodeValue(1.0); text != "1.0" {
		t.Errorf("EncodeValue(1.0) = %s, want a float", text)
	}
	if SameValue(int64(1), 1.0) {
		t.Error("an integer and a float of the same number are different settings")
	}
	if _, err := EncodeValue(nil); err == nil {
		t.Error("nil is not a setting")
	}
}

// Overrides lie over the defaults key by key: a table merges, an array
// replaces, and an empty value still wins.
func TestResolveLaysOverridesOverTheDefaults(t *testing.T) {
	useDefaults(t, "[tools.claude.compact_window]\nhigh = 400000\nlow = 200000\n")
	cfg, unknown, err := Resolve(Overrides{
		"tools.claude.compact_window.low": int64(300000),
		"tools.claude.models":             []any{"opus"},
		"tools.claude.provider":           "",
		"editor":                          "vi",
	})
	if err != nil || len(unknown) > 0 {
		t.Fatalf("Resolve: %v (unknown %v)", err, unknown)
	}
	claude := cfg.Tools["claude"]
	if claude.CompactWindow["high"] != 400000 || claude.CompactWindow["low"] != 300000 {
		t.Errorf("compact_window = %v, want the default high and the override's low", claude.CompactWindow)
	}
	if !slices.Equal(claude.Models, []string{"opus"}) {
		t.Errorf("models = %v, want the override's list whole", claude.Models)
	}
	if cfg.Editor != "vi" || claude.Command != "claude" {
		t.Errorf("editor %q command %q", cfg.Editor, claude.Command)
	}
	if _, ok := cfg.Tools["codex"]; !ok {
		t.Error("a built-in tool no override names is missing")
	}
}

// An override no setting reads -- left by another build -- costs the
// operator a warning, not their board; storing one is refused.
func TestUnknownOverridesAreIgnoredOnReadAndRefusedOnWrite(t *testing.T) {
	overrides := Overrides{"editor": "vi", "gone_setting": true, "supervisor.enabled": true}
	cfg, unknown, err := Resolve(overrides)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"gone_setting", "supervisor.enabled"}; !slices.Equal(unknown, want) {
		t.Errorf("unknown = %v, want %v", unknown, want)
	}
	if cfg.Editor != "vi" {
		t.Errorf("editor = %q: the known override was lost with the unknown ones", cfg.Editor)
	}
	if _, err := Check(overrides); !errors.Is(err, ErrUnknownKey) || !strings.Contains(err.Error(), "gone_setting") {
		t.Errorf("Check = %v, want ErrUnknownKey naming gone_setting", err)
	}
}

func compatInput(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "compat", "testdata", "input", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Every shape of config.toml the compat suite records imports into
// overrides that resolve to exactly the config the file was read as, with
// and without distribution defaults under it.
func TestImportKeepsEverySetting(t *testing.T) {
	files := map[string][]byte{
		"first-run": []byte(DefaultText()),
		"empty":     nil,
		"old":       compatInput(t, "config-old.toml"),
		"minimal":   compatInput(t, "config-minimal.toml"),
		"full":      compatInput(t, "config-full.toml"),
		"no-shell":  []byte("[tools.terminal]\ncommand = \"zsh\"\n"),
		"own-tool":  []byte("[tools.mine]\ncommand = \"mine\"\n"),
		"window":    []byte("[tools.claude]\ncompact_window = { low = 200000 }\n[board]\nsidebar = \"right\"\n"),
	}
	for _, distribution := range []string{"", "poll_interval = \"5s\"\n[board]\nsidebar = \"left\"\n[tools.claude]\nmodels = [\"opus\"]\ncompact_window = { high = 400000 }\n"} {
		restore, err := UseDefaults(distribution)
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			before, err := loadLegacy(name, data)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			plan, err := PlanImport(name, data)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			after, _, err := Resolve(plan.Overrides)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if diff := DiffSettings(before, after); len(diff) > 0 {
				t.Errorf("%s (defaults %q): the import changes %v", name, distribution, diff)
			}
		}
		restore()
	}
}

func TestImportStoresOnlyWhatDiffersFromTheDefaults(t *testing.T) {
	plan, err := PlanImport("first-run", []byte(DefaultText()))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Overrides) != 0 {
		t.Errorf("a first-run file imported as %v, want nothing: every value in it is a default", plan.Kept)
	}
	plan, err = PlanImport("old", compatInput(t, "config-old.toml"))
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, d := range plan.Dropped {
		reasons[d.Key] = d.Reason
	}
	for key, want := range map[string]string{
		"poll_interval":          DroppedDefault,
		"supervisor.enabled":     DroppedRetired,
		"tools.claude.busy_line": DroppedNoEffect,
	} {
		if reasons[key] != want {
			t.Errorf("%s left out as %q, want %q", key, reasons[key], want)
		}
	}
	plan, err = PlanImport("no-shell", []byte("[tools.terminal]\ncommand = \"zsh\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Added, []string{"tools.terminal.shell"}) || plan.Overrides["tools.terminal.shell"] != false {
		t.Errorf("a terminal block without shell = true imported as %v (added %v), want shell spelled false", plan.Overrides, plan.Added)
	}
}

func TestImportRefusesAFileTheBoardWouldRefuse(t *testing.T) {
	_, err := PlanImport("/x/config.toml", []byte("[board]\nsidebar = \"middle\"\n"))
	if err == nil || !strings.Contains(err.Error(), `config /x/config.toml: board.sidebar = "middle": want "right" or "left"`) {
		t.Fatalf("err = %v, want the message a board reading the file gives", err)
	}
}

// The file written back for an older build reads, by that build's rules,
// as the config the overrides resolve to.
func TestLegacyTOMLReadsTheSameInAnOlderBuild(t *testing.T) {
	overrides := Overrides{"tools.terminal.command": "zsh", "editor": "vi", "tools.claude.compact_window.high": int64(500000)}
	text, err := LegacyTOML(overrides)
	if err != nil {
		t.Fatal(err)
	}
	want, _, err := Resolve(overrides)
	if err != nil {
		t.Fatal(err)
	}
	got, err := loadLegacy("export", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if diff := DiffSettings(want, got); len(diff) > 0 {
		t.Fatalf("an older build reads %v differently from:\n%s", diff, text)
	}
	if !strings.Contains(text, "shell = true") {
		t.Errorf("the terminal block lacks the shell = true an older build needs:\n%s", text)
	}
}
