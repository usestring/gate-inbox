package store

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func configStore(t *testing.T) (string, *Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		config.ForgetSource(dir)
		st.Close()
	})
	return dir, st
}

func set(values map[string]any) func(config.Overrides) (config.Overrides, error) {
	return func(o config.Overrides) (config.Overrides, error) {
		for key, value := range values {
			if value == nil {
				delete(o, key)
				continue
			}
			o[key] = value
		}
		return o, nil
	}
}

func checked(_, o config.Overrides) error {
	_, err := config.Check(o)
	return err
}

func overrideValues(t *testing.T, st *Store) config.Overrides {
	t.Helper()
	o, _, err := st.ConfigOverrides()
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// Every change is one history entry holding each key's value before and
// after, and moves the revision every process compares.
func TestChangeConfigRecordsHistoryAndMovesTheRevision(t *testing.T) {
	_, st := configStore(t)
	if rev, configured, err := st.ConfigRevision(); err != nil || configured || rev != (config.Revision{}) {
		t.Fatalf("a new store: revision %v configured %v err %v, want nothing", rev, configured, err)
	}
	first, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"poll_interval": "3s", "editor": "vi"}), checked)
	if err != nil {
		t.Fatal(err)
	}
	rev, configured, err := st.ConfigRevision()
	if err != nil || !configured || rev.Change != first.ID {
		t.Fatalf("revision = %v configured %v (%v), want change %d", rev, configured, err, first.ID)
	}
	second, err := st.ChangeConfig(ConfigSourceUnset, set(map[string]any{"editor": nil}), checked)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID <= first.ID {
		t.Fatalf("change ids %d then %d, want them to grow", first.ID, second.ID)
	}
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"poll_interval": "3s"}), checked); !errors.Is(err, ErrConfigUnchanged) {
		t.Fatalf("setting a key to its own value = %v, want ErrConfigUnchanged", err)
	}
	if got := overrideValues(t, st); !maps.Equal(got, config.Overrides{"poll_interval": "3s"}) {
		t.Fatalf("overrides = %v", got)
	}
	history, err := st.ConfigHistory(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].ID != second.ID || history[1].ID != first.ID {
		t.Fatalf("history = %+v, want the two changes newest first", history)
	}
	if want := []ConfigKeyChange{{Key: "editor", Old: `"vi"`}}; !slices.Equal(history[0].Keys, want) {
		t.Fatalf("unset recorded %+v, want %+v", history[0].Keys, want)
	}
	if len(history[1].Keys) != 2 || history[1].Source != ConfigSourceSet {
		t.Fatalf("set recorded %+v", history[1])
	}
}

// A value the board would refuse is refused before it is stored, with the
// message a config.toml holding it always got.
func TestChangeConfigRefusesAnInvalidValueWithTodaysMessage(t *testing.T) {
	_, st := configStore(t)
	_, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"board.sidebar": "middle"}), checked)
	const want = `board.sidebar = "middle": want "right" or "left"`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"no_such_setting": true}), checked); !errors.Is(err, config.ErrUnknownKey) {
		t.Fatalf("unknown key err = %v, want ErrUnknownKey", err)
	}
	if rev, configured, _ := st.ConfigRevision(); configured {
		t.Fatalf("a refused change moved the revision to %v", rev)
	}
}

func TestRevertConfigChange(t *testing.T) {
	_, st := configStore(t)
	first, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "vi", "poll_interval": "3s"}), checked)
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "emacs"}), checked)
	if err != nil {
		t.Fatal(err)
	}
	var conflict *ConfigChangeConflict
	if _, err := st.RevertConfigChange(first.ID, false, checked); !errors.As(err, &conflict) || conflict.Later["editor"] != second.ID {
		t.Fatalf("reverting a change a later one built on = %v, want a conflict naming change %d", err, second.ID)
	}
	undo, err := st.RevertConfigChange(second.ID, false, checked)
	if err != nil {
		t.Fatal(err)
	}
	if got := overrideValues(t, st); got["editor"] != "vi" {
		t.Fatalf("after reverting change %d, editor = %v, want vi", second.ID, got["editor"])
	}
	if undo.Source != "revert "+itoa(second.ID) {
		t.Fatalf("revert recorded as %q", undo.Source)
	}
	if _, err := st.RevertConfigChange(first.ID, true, checked); err != nil {
		t.Fatal(err)
	}
	if got := overrideValues(t, st); len(got) != 0 {
		t.Fatalf("after force-reverting the first change, overrides = %v, want none", got)
	}
	// The revert is itself a change, so it can be undone.
	history, _ := st.ConfigHistory(1)
	if _, err := st.RevertConfigChange(history[0].ID, false, checked); err != nil {
		t.Fatal(err)
	}
	if got := overrideValues(t, st); got["editor"] != "vi" || got["poll_interval"] != "3s" {
		t.Fatalf("reverting the revert left %v", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

const operatorFile = `poll_interval = "2s"
editor = "nvim"

[supervisor]
enabled = true

[tools.claude]
command = "claude"
models = ["opus"]

[tools.terminal]
command = "zsh"
`

func boardStart(t *testing.T, st *Store, dir string) ConfigImport {
	t.Helper()
	imp, ok, err := st.ImportConfigDir(dir, time.Date(2026, 12, 9, 10, 15, 0, 0, time.UTC))
	if err != nil || !ok {
		t.Fatalf("import = %v, %v", ok, err)
	}
	return imp
}

// The board's first start imports config.toml into the store: only what
// differs from the defaults is kept, the file stays as it was for older
// builds still reading it, a report says what was kept and left out, and the
// config the board resolves is the one it resolved from the file.
func TestImportConfigDir(t *testing.T) {
	dir, st := configStore(t)
	path := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(path, []byte(operatorFile), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	imp := boardStart(t, st, dir)
	want := config.Overrides{"editor": "nvim", "tools.claude.models": []any{"opus"},
		"tools.terminal.command": "zsh", "tools.terminal.shell": false}
	if got := overrideValues(t, st); !maps.EqualFunc(got, want, config.SameValue) {
		t.Fatalf("overrides = %v, want %v", got, want)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != operatorFile {
		t.Fatalf("config.toml = %q, %v; want the operator's file where it was, unchanged", data, err)
	}
	if file := imp.Files[0]; file.Name != ConfigFileName || file.Size != int64(len(operatorFile)) || len(file.SHA256) != 64 {
		t.Fatalf("the import recorded %+v", file)
	}
	if status, err := st.ConfigStatus(dir); err != nil || status.Kept != path || status.Leftover != "" {
		t.Fatalf("status = %+v, %v; want config.toml kept, not left over", status, err)
	}
	if _, warned := st.LeftoverConfigIn(); warned {
		t.Fatal("the board warns about the file it imported")
	}
	report, err := os.ReadFile(filepath.Join(dir, imp.Report))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"  editor\n", "  tools.terminal.shell  (not in the file", "  poll_interval: same as the default\n",
		"  supervisor.enabled: its section is no longer read\n", "  tools.claude.command: same as the default\n", imp.Snapshot} {
		if !strings.Contains(string(report), line) {
			t.Errorf("report lacks %q:\n%s", line, report)
		}
	}
	if snapshots, _ := Snapshots(st.path); len(snapshots) == 0 || snapshots[0].Name != imp.Snapshot {
		t.Fatalf("snapshots = %v, want the one taken before the import (%s)", snapshots, imp.Snapshot)
	}
	after, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if diff := config.DiffSettings(before, after); len(diff) > 0 {
		t.Fatalf("the import changed %v", diff)
	}
	if _, ok, err := st.ImportConfigDir(dir, time.Now()); ok || err != nil {
		t.Fatalf("a second import = %v, %v; want nothing done", ok, err)
	}
}

// A config.toml that turns up once the store holds the config is reported,
// never read: merged silently, a restored backup would undo every change
// made since.
func TestALeftoverConfigIsNotRead(t *testing.T) {
	dir, st := configStore(t)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "vi"}), checked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte("editor = \"emacs\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Editor != "vi" {
		t.Fatalf("editor = %q, want the store's vi", cfg.Editor)
	}
	status, err := st.ConfigStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if status.Leftover != filepath.Join(dir, ConfigFileName) || status.LeftoverDefaults {
		t.Fatalf("status.Leftover = %q, defaults only %v", status.Leftover, status.LeftoverDefaults)
	}
	if path, ok := st.LeftoverConfigIn(); !ok || path != status.Leftover {
		t.Fatalf("the board would not warn about %s: %q, %v", status.Leftover, path, ok)
	}
	if _, ok, err := st.ImportConfigDir(dir, time.Now()); ok || err != nil {
		t.Fatalf("the board's start imported a leftover file: %v, %v", ok, err)
	}
}

// The imported config.toml stays for older builds, unread. Once it changes
// it is the operator's, or an older build's, new settings, which the board
// does not read and so says so; importing it by hand settles it again.
func TestAChangeToTheImportedFileIsReported(t *testing.T) {
	dir, st := configStore(t)
	path := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(path, []byte(operatorFile), 0o644); err != nil {
		t.Fatal(err)
	}
	boardStart(t, st, dir)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "vi"}), checked); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.LoadDir(dir); err != nil || cfg.Editor != "vi" {
		t.Fatalf("editor = %q (%v), want the store's vi over the file's nvim", cfg.Editor, err)
	}
	// A new modification time alone is not a change.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, warned := st.LeftoverConfigIn(); warned {
		t.Fatal("the board warns about the imported file with only its time moved")
	}
	edited := strings.Replace(operatorFile, `editor = "nvim"`, `editor = "emacs"`, 1)
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	status, err := st.ConfigStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if status.Leftover != path || status.Kept != "" {
		t.Fatalf("status = %+v; want the edited file reported", status)
	}
	if _, warned := st.LeftoverConfigIn(); !warned {
		t.Fatal("the board would not warn about the edited file")
	}
	if cfg, err := config.LoadDir(dir); err != nil || cfg.Editor != "vi" {
		t.Fatalf("editor = %q (%v), want the store's vi", cfg.Editor, err)
	}
	if err := st.RecordConfigFile(path, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, warned := st.LeftoverConfigIn(); warned {
		t.Fatal("the board still warns once the file is imported by hand")
	}
}

// An older build writes its template when it finds config.toml missing,
// as after the operator deleted it. That file holds nothing to take: the
// board keeps quiet about it rather than send the operator to an import that
// would undo their settings. A file it cannot read is still warned about.
func TestAnOlderBuildsTemplateIsNotWarnedAbout(t *testing.T) {
	dir, st := configStore(t)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "vi"}), checked); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ConfigFileName)
	for _, tc := range []struct {
		name, file string
		quiet      bool
	}{
		{"the template", config.DefaultText(), true},
		{"defaults written out by hand", "poll_interval = \"2s\"\n", true},
		{"an empty file", "", true},
		{"a setting", "editor = \"emacs\"\n", false},
		{"a file that does not parse", "editor = \n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.file), 0o644); err != nil {
				t.Fatal(err)
			}
			status, err := st.ConfigStatus(dir)
			if err != nil {
				t.Fatal(err)
			}
			if status.Leftover != path || status.LeftoverDefaults != tc.quiet {
				t.Fatalf("status leftover %q, defaults only %v; want %s, %v", status.Leftover, status.LeftoverDefaults, path, tc.quiet)
			}
			if _, warned := st.LeftoverConfigIn(); warned == tc.quiet {
				t.Fatalf("the board warned %v, want %v", warned, !tc.quiet)
			}
			cfg, err := config.LoadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Editor != "vi" {
				t.Fatalf("editor = %q, want the store's vi", cfg.Editor)
			}
		})
	}
}

// A default the operator never set reaches them when it changes; one they
// set stays theirs. Before the store, the full file a first run wrote froze
// every default it held.
func TestDefaultsReachOperatorsWhoNeverSetThem(t *testing.T) {
	dir, st := configStore(t)
	// The file an older release wrote on its first run, every default in it.
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(config.DefaultText()), 0o644); err != nil {
		t.Fatal(err)
	}
	boardStart(t, st, dir)
	if got := overrideValues(t, st); len(got) != 0 {
		t.Fatalf("a file of defaults imported as %v, want nothing", got)
	}
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"tools.claude.compact_window.high": int64(500_000)}), checked); err != nil {
		t.Fatal(err)
	}
	restore, err := config.UseDefaults("poll_interval = \"5s\"\n[tools.claude.compact_window]\nhigh = 400000\nlow = 200000\n")
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	cfg, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PollInterval.Duration != 5*time.Second {
		t.Errorf("poll_interval = %v, want the new default 5s", cfg.PollInterval.Duration)
	}
	window := cfg.Tools["claude"].CompactWindow
	if window["high"] != 500_000 || window["low"] != 200_000 {
		t.Errorf("compact_window = %v, want the operator's high and the new default's low", window)
	}
}

// Rolling back to the snapshot the import took returns the board to before
// it: the store holds no config, config.toml -- never moved -- is the
// config again, and the config resolved is the same.
func TestRollbackRestoresThePreImportState(t *testing.T) {
	dir, st := configStore(t)
	path := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(path, []byte(operatorFile), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	imp := boardStart(t, st, dir)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"poll_interval": "9s"}), checked); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(context.Background(), st.path, imp.Snapshot); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != operatorFile {
		t.Fatalf("config.toml after the rollback = %q, %v", data, err)
	}
	if _, configured, err := st.ConfigRevision(); err != nil || configured {
		t.Fatalf("after the rollback the store is configured=%v (%v), want as before the import", configured, err)
	}
	after, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if diff := config.DiffSettings(before, after); len(diff) > 0 {
		t.Fatalf("after the rollback the config differs at %v", diff)
	}
}

// Stepping the store down below the config tables, to hand it to an older
// build, writes the config back to a config.toml first. The imported file
// gone stale is kept beside it rather than overwritten.
func TestDownWritesTheConfigBack(t *testing.T) {
	dir, st := configStore(t)
	path := filepath.Join(dir, ConfigFileName)
	if err := os.WriteFile(path, []byte(operatorFile), 0o644); err != nil {
		t.Fatal(err)
	}
	boardStart(t, st, dir)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"poll_interval": "9s"}), checked); err != nil {
		t.Fatal(err)
	}
	want, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	result, err := MigrateDown(context.Background(), st.path, configMigration()-1)
	if err != nil {
		t.Fatal(err)
	}
	if result.ConfigFile != path {
		t.Fatalf("down wrote %q, want config.toml", result.ConfigFile)
	}
	written, err := os.ReadFile(result.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{`poll_interval = "9s"`, `editor = "nvim"`, "shell = false"} {
		if !strings.Contains(string(written), line) {
			t.Errorf("written config lacks %q:\n%s", line, written)
		}
	}
	got, _, err := config.Resolve(fileOverrides(t, result.ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if diff := config.DiffSettings(want, got); len(diff) > 0 {
		t.Fatalf("the written config resolves differently at %v", diff)
	}
	kept, _ := filepath.Glob(path + ".before-down-*")
	if len(kept) != 1 {
		t.Fatalf("kept %v, want the imported file once", kept)
	}
	if data, err := os.ReadFile(kept[0]); err != nil || string(data) != operatorFile {
		t.Fatalf("the kept file = %q, %v; want the imported file", data, err)
	}
}

// What a step down does with the config.toml it finds: the imported file
// with nothing changed since already holds the settings and is left as it
// is; a template or no file gives way to the settings; a file the operator
// changed since the import is theirs, and the settings go beside it.
func TestDownLeavesTheOperatorsFileAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		// then runs after the import, given config.toml's path.
		then func(t *testing.T, path string)
		// wrote is the file down writes, relative to the dir; "" for none.
		wrote string
		// left is what config.toml holds after.
		left string
	}{
		{"the imported file, nothing changed since", func(*testing.T, string) {}, "", operatorFile},
		{"a template an older build wrote", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(config.DefaultText()), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ConfigFileName, ""},
		{"no file", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, ConfigFileName, ""},
		{"the operator's edit", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("editor = \"emacs\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ConfigFileName + ".from-store-*", "editor = \"emacs\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, st := configStore(t)
			path := filepath.Join(dir, ConfigFileName)
			if err := os.WriteFile(path, []byte(operatorFile), 0o644); err != nil {
				t.Fatal(err)
			}
			boardStart(t, st, dir)
			tc.then(t, path)
			result, err := MigrateDown(context.Background(), st.path, configMigration()-1)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wrote == "" {
				if result.ConfigFile != "" {
					t.Fatalf("down wrote %s, want nothing", result.ConfigFile)
				}
			} else if ok, _ := filepath.Match(filepath.Join(dir, tc.wrote), result.ConfigFile); !ok {
				t.Fatalf("down wrote %q, want %s", result.ConfigFile, tc.wrote)
			}
			if result.ConfigFile != "" {
				if data, err := os.ReadFile(result.ConfigFile); err != nil || !strings.Contains(string(data), `editor = "nvim"`) {
					t.Fatalf("%s = %q, %v; want the store's settings", result.ConfigFile, data, err)
				}
			}
			if tc.left != "" {
				if data, err := os.ReadFile(path); err != nil || string(data) != tc.left {
					t.Fatalf("config.toml after the step down = %q, %v; want %q", data, err, tc.left)
				}
			}
		})
	}
}

func fileOverrides(t *testing.T, path string) config.Overrides {
	t.Helper()
	o, _, err := config.FileSource(path).Overrides()
	if err != nil {
		t.Fatal(err)
	}
	return o
}

const configWriterEnv = "GATE_INBOX_TEST_CONFIG_WRITER"

// TestConfigWriterProcess is the second process for
// TestAnotherProcessSeesAChange: run on its own, it does nothing.
func TestConfigWriterProcess(t *testing.T) {
	dir := os.Getenv(configWriterEnv)
	if dir == "" {
		t.Skip("run by TestAnotherProcessSeesAChange")
	}
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "from-another-process"}), checked); err != nil {
		t.Fatal(err)
	}
}

// A process that has resolved the config keeps it until the revision moves,
// and sees a change another process made on its next load.
func TestAnotherProcessSeesAChange(t *testing.T) {
	dir, st := configStore(t)
	if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": "vi"}), checked); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadDir(dir)
	if err != nil || cfg.Editor != "vi" {
		t.Fatalf("editor = %q (%v), want vi", cfg.Editor, err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConfigWriterProcess$", "-test.count=1")
	cmd.Env = append(tmuxtest.ScrubEnv(os.Environ()), configWriterEnv+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("writer process: %v\n%s", err, out)
	}
	// Another process's change is seen once this one reads the revision
	// again, at most a quarter second on.
	deadline := time.Now().Add(2 * time.Second)
	for {
		cfg, err = config.LoadDir(dir)
		if err == nil && cfg.Editor == "from-another-process" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("editor = %q (%v), want the other process's change", cfg.Editor, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A change this process makes is seen on its very next load.
func TestThisProcessSeesItsOwnChangeAtOnce(t *testing.T) {
	dir, st := configStore(t)
	for _, editor := range []string{"vi", "nvim", "emacs"} {
		if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": editor}), checked); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadDir(dir)
		if err != nil || cfg.Editor != editor {
			t.Fatalf("editor = %q (%v), want %q at once", cfg.Editor, err, editor)
		}
	}
}
