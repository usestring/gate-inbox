package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

func runConfig(t *testing.T, dir string, run func(out *bytes.Buffer) error) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return out.String()
}

func configDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { config.ForgetSource(dir) })
	return dir
}

func TestConfigSetGetUnsetAndRevert(t *testing.T) {
	dir := configDir(t)
	out := runConfig(t, dir, func(out *bytes.Buffer) error {
		return runConfigSet(out, []string{"tools.claude.compact_window", "{high = 500000}"}, "", dir)
	})
	if !strings.Contains(out, "set tools.claude.compact_window.high = 500000") || !strings.Contains(out, "change 1;") {
		t.Fatalf("set printed %q", out)
	}
	runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigSet(out, []string{"editor", "nvim"}, "", dir) })
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigGet(out, []string{"editor"}, "", dir) })
	if out != "editor = \"nvim\"  (yours)\n" {
		t.Fatalf("get editor = %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigGet(out, []string{"board.sidebar"}, "", dir) })
	if out != "board.sidebar = \"right\"  (default)\n" {
		t.Fatalf("get board.sidebar = %q", out)
	}
	var refused bytes.Buffer
	err := runConfigSet(&refused, []string{"board.sidebar", "middle"}, "", dir)
	if err == nil || !strings.Contains(err.Error(), `board.sidebar = "middle": want "right" or "left"`) {
		t.Fatalf("an invalid value = %v, want the board's own refusal", err)
	}
	if err := runConfigSet(&refused, []string{"no_such.setting", "1"}, "", dir); err == nil || !strings.Contains(err.Error(), "no setting reads it") {
		t.Fatalf("an unknown key = %v", err)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigUnset(out, []string{"tools.claude"}, "", dir) })
	if !strings.Contains(out, "unset tools.claude.compact_window.high (was 500000)") || !strings.Contains(out, "change 3;") {
		t.Fatalf("unset printed %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigRevert(out, []string{"3"}, "", dir) })
	if !strings.Contains(out, "set tools.claude.compact_window.high = 500000") {
		t.Fatalf("revert printed %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigHistory(out, []string{"--limit", "2"}, "", dir) })
	if !strings.HasPrefix(out, "change 4  ") || !strings.Contains(out, "revert 3") || strings.Contains(out, "change 2  ") {
		t.Fatalf("history printed %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigList(out, nil, "", dir) })
	if !strings.Contains(out, "editor = \"nvim\"  (set, ") || !strings.Contains(out, "tools.claude.compact_window.high = 500000  (revert 3, ") {
		t.Fatalf("list printed %q", out)
	}
}

// Changing a setting before the board has imported its config.toml imports
// it first; otherwise the change would leave every setting in the file
// unread.
func TestConfigSetImportsAPendingFileFirst(t *testing.T) {
	dir := configDir(t)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("editor = \"vi\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigStatus(out, nil, "", dir) })
	if !strings.Contains(out, "config.toml is read as it is until the board's next start imports it") {
		t.Fatalf("status before the import = %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigSet(out, []string{"poll_interval", "3s"}, "", dir) })
	if !strings.HasPrefix(out, "imported config.toml first") {
		t.Fatalf("set printed %q", out)
	}
	cfg, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Editor != "vi" || cfg.PollInterval.String() != "3s" {
		t.Fatalf("editor %q poll %v, want both the file's and the new setting", cfg.Editor, cfg.PollInterval)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigStatus(out, nil, "", dir) })
	if !strings.Contains(out, "config.toml is unchanged since the import and not read") || strings.Contains(out, "warning") {
		t.Fatalf("status with the imported file kept = %q", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("editor = \"emacs\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigStatus(out, nil, "", dir) })
	if !strings.Contains(out, "warning: "+filepath.Join(dir, "config.toml")+" has changed since the import and is not read") {
		t.Fatalf("status with a leftover file = %q", out)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error {
		return runConfigImport(out, []string{filepath.Join(dir, "config.toml"), "--merge"}, "", dir)
	})
	if !strings.Contains(out, `set editor = "emacs" (was "vi")`) || !strings.Contains(out, "config.toml is recorded as imported") {
		t.Fatalf("import printed %q", out)
	}
	if cfg, _ = config.LoadDir(dir); cfg.Editor != "emacs" || cfg.PollInterval.String() != "3s" {
		t.Fatalf("after a merge import: editor %q poll %v", cfg.Editor, cfg.PollInterval)
	}
	out = runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigStatus(out, nil, "", dir) })
	if strings.Contains(out, "warning") {
		t.Fatalf("status still warns once the file is imported by hand: %q", out)
	}
}

// A file the board's start cannot import goes on being read where it is, and
// status says why, since the board itself keeps starting.
func TestConfigStatusSaysWhyAPendingFileCannotImport(t *testing.T) {
	dir := configDir(t)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("editor = \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigStatus(out, nil, "", dir) })
	if !strings.Contains(out, "warning: "+filepath.Join(dir, "config.toml")+" is read as it is, and the board's start cannot import it: ") {
		t.Fatalf("status with a file that does not parse = %q", out)
	}
}

func TestConfigEditAppliesTheSavedFileAsOneChange(t *testing.T) {
	dir := configDir(t)
	runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigSet(out, []string{"editor", "vi"}, "", dir) })
	previous := runEditor
	t.Cleanup(func() { runEditor = previous })
	runEditor = func(_, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), "editor = \"vi\"") || !strings.Contains(string(data), "# poll_interval = \"2s\"") {
			t.Errorf("the file to edit lacks the settings or the commented defaults:\n%s", data)
		}
		edited := strings.Replace(string(data), "editor = \"vi\"", "editor = \"nvim\"\nnaming.ask = true", 1)
		return os.WriteFile(path, []byte(edited), 0o600)
	}
	out := runConfig(t, dir, func(out *bytes.Buffer) error { return runConfigEdit(out, nil, "", dir) })
	if !strings.Contains(out, `set editor = "nvim" (was "vi")`) || !strings.Contains(out, "set naming.ask = true") || strings.Count(out, "change ") != 1 {
		t.Fatalf("edit printed %q", out)
	}
	runEditor = func(_, path string) error {
		return os.WriteFile(path, []byte("[board]\nsidebar = \"middle\"\n"), 0o600)
	}
	var refused bytes.Buffer
	err := runConfigEdit(&refused, nil, "", dir)
	if err == nil || !strings.Contains(err.Error(), `want "right" or "left"`) || !strings.Contains(err.Error(), "your edit is kept in") {
		t.Fatalf("an invalid edit = %v", err)
	}
	if cfg, _ := config.LoadDir(dir); cfg.Editor != "nvim" || cfg.Board.Sidebar != "right" {
		t.Fatalf("a refused edit changed the config: editor %q sidebar %q", cfg.Editor, cfg.Board.Sidebar)
	}
}

func TestParseValueReadsTOMLAndFallsBackToAString(t *testing.T) {
	for text, want := range map[string]any{
		"3s": "3s", `"3s"`: "3s", "42": int64(42), "1.5": 1.5, "true": true, "vim -f": "vim -f", "a = 1": "a = 1",
	} {
		if got := parseValue(text); !config.SameValue(got, want) {
			t.Errorf("parseValue(%q) = %#v, want %#v", text, got, want)
		}
	}
	if got, ok := parseValue(`["opus", "sonnet"]`).([]any); !ok || len(got) != 2 {
		t.Errorf("an array came back as %#v", got)
	}
}
