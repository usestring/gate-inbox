package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	usageConfigStatus  = `config status [--json]`
	usageConfigGet     = `config get <key> [--json]`
	usageConfigSet     = `config set <key> <value>`
	usageConfigUnset   = `config unset <key>...`
	usageConfigList    = `config list [--json]`
	usageConfigExport  = `config export [--no-defaults]`
	usageConfigEdit    = `config edit`
	usageConfigImport  = `config import [<file>] [--merge]`
	usageConfigHistory = `config history [--limit 20] [--json]`
	usageConfigRevert  = `config revert <change> [--force]`
)

func configVerbs() []command {
	return []command{
		{name: "status", usage: usageConfigStatus, about: "say where the config lives, how many settings you changed, what was imported and whether a config.toml is lying unread beside it", run: configCommand(runConfigStatus)},
		{name: "get", usage: usageConfigGet, about: "print the value the board uses for a setting, or every setting under a table, and whether it is yours or a default", run: configCommand(runConfigGet)},
		{name: "set", usage: usageConfigSet, about: "set a setting, by its dotted config.toml key, to a TOML value (a bare word is a string); refused, with the reason, if the board would refuse it", run: configCommand(runConfigSet)},
		{name: "unset", usage: usageConfigUnset, about: "drop your value for a setting, or for every setting under a table, so it follows the default again", run: configCommand(runConfigUnset)},
		{name: "list", usage: usageConfigList, about: "list the settings you changed from the defaults, with where each came from", run: configCommand(runConfigList)},
		{name: "export", usage: usageConfigExport, about: "print your settings as a config.toml, followed by the built-in defaults as comments", run: configCommand(runConfigExport)},
		{name: "edit", usage: usageConfigEdit, about: "open your settings as a config.toml in $VISUAL or $EDITOR and apply what you save as one change, checked first", run: configCommand(runConfigEdit)},
		{name: "import", usage: usageConfigImport, about: "make a config.toml your settings as one change (with --merge, lay it over them); with no file, import a config.toml the board has not imported yet", run: configCommand(runConfigImport)},
		{name: "history", usage: usageConfigHistory, about: "list the changes to your settings, newest first, with each key's value before and after", run: configCommand(runConfigHistory)},
		{name: "revert", usage: usageConfigRevert, about: "undo one change from the history, as a new change; refuses one a later change built on unless --force", run: configCommand(runConfigRevert)},
	}
}

func configSection() section {
	return groupSection("Config", "config", "the board's settings, kept in its state.db: only what you changed from the defaults", configVerbs())
}

func openConfigStore(configDir string) (*store.Store, error) {
	return store.OpenConfigDir(configDir)
}

// changeConfig makes one change through the store, after importing a
// config.toml the board has not imported yet: a change made first would
// leave that file's settings behind, unread.
func changeConfig(out io.Writer, configDir, source string, edit func(config.Overrides) (config.Overrides, error)) (store.ConfigChange, error) {
	st, err := openConfigStore(configDir)
	if err != nil {
		return store.ConfigChange{}, err
	}
	defer st.Close()
	if imported, ok, err := st.ImportConfigDir(configDir, time.Now()); err != nil {
		return store.ConfigChange{}, err
	} else if ok {
		fmt.Fprintf(out, "imported %s first; report: %s\n", imported.Files[0].Name, filepath.Join(configDir, imported.Report))
	}
	return st.ChangeConfig(source, edit, checkConfig)
}

// extensionCheck is why the build's extension id would refuse section, nil
// when it would take it; nil checks nothing. app.Run sets it from the
// build's registry.
var extensionCheck func(id string, section map[string]any) error

// UseExtensionCheck makes the config commands refuse a change an extension
// would refuse its section for.
func UseExtensionCheck(check func(id string, section map[string]any) error) {
	extensionCheck = check
}

// checkConfig refuses a change the board would refuse: a setting it cannot
// read, or an extension section the extension would refuse, which would
// otherwise be stored and quietly switch the extension off.
//
// Only a section the change adds to or alters is put to its extension. A
// change that only takes values out is never refused for one, so unsetting
// a bad value always works, and so does changing an unrelated setting while
// a bad value stands.
func checkConfig(before, after config.Overrides) error {
	cfg, err := config.Check(after)
	if err != nil || extensionCheck == nil {
		return err
	}
	for _, id := range touchedExtensions(before, after) {
		if err := extensionCheck(id, cfg.Extensions[id]); err != nil {
			return fmt.Errorf("extensions.%s: %w", id, err)
		}
	}
	return nil
}

// touchedExtensions are the ids of the extension sections where after sets a
// key before did not, or sets it to something else, in order.
func touchedExtensions(before, after config.Overrides) []string {
	var ids []string
	for key, value := range after {
		parts, err := config.SplitKey(key)
		if err != nil || len(parts) < 2 || parts[0] != "extensions" {
			continue
		}
		if old, had := before[key]; had && reflect.DeepEqual(old, value) {
			continue
		}
		if !slices.Contains(ids, parts[1]) {
			ids = append(ids, parts[1])
		}
	}
	slices.Sort(ids)
	return ids
}

// ConfigStatusReport is what `gate-inbox config status --json` prints.
type ConfigStatusReport struct {
	Store     string               `json:"store"`
	Revision  int64                `json:"revision"`
	Overrides int                  `json:"overrides"`
	Imports   []store.ConfigImport `json:"imports"`
	// Pending is a config.toml the board's next start imports.
	Pending string `json:"pending,omitempty"`
	// PendingRefused is why the board's start cannot import Pending, which
	// it then goes on reading as it is.
	PendingRefused string `json:"pending_refused,omitempty"`
	// Kept is the config.toml an import read, unchanged since, left for
	// older builds still running; this build does not read it.
	Kept string `json:"kept,omitempty"`
	// Leftover is a config.toml changed since the import, which the board
	// does not read.
	Leftover string `json:"leftover,omitempty"`
	// LeftoverDefaults is a Leftover that sets nothing but defaults, such
	// as the template an older build writes when it finds config.toml missing.
	LeftoverDefaults bool `json:"leftover_defaults,omitempty"`
}

func runConfigStatus(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigStatus)
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	st, err := openConfigStore(configDir)
	if err != nil {
		return err
	}
	defer st.Close()
	status, err := st.ConfigStatus(configDir)
	if err != nil {
		return err
	}
	report := ConfigStatusReport{Store: filepath.Join(configDir, "state.db"), Revision: status.Revision.Change,
		Overrides: status.Overrides, Imports: status.Imports, Kept: status.Kept, Leftover: status.Leftover,
		LeftoverDefaults: status.LeftoverDefaults, Pending: status.Pending}
	var b strings.Builder
	fmt.Fprintf(&b, "config kept in %s: %d setting(s) changed from the defaults, revision %d\n", report.Store, report.Overrides, report.Revision)
	for _, imp := range report.Imports {
		for _, file := range imp.Files {
			if imp.Report == "" {
				fmt.Fprintf(&b, "imported %s by hand on %s\n", file.Name, imp.At.UTC().Format(time.RFC3339))
				continue
			}
			fmt.Fprintf(&b, "imported %s on %s; report %s, snapshot before it %s\n",
				file.Name, imp.At.UTC().Format(time.RFC3339), imp.Report, imp.Snapshot)
		}
	}
	if report.Pending != "" {
		if data, err := os.ReadFile(report.Pending); err != nil {
			report.PendingRefused = err.Error()
		} else if _, err := config.PlanImport(report.Pending, data); err != nil {
			report.PendingRefused = err.Error()
		}
		if report.PendingRefused != "" {
			fmt.Fprintf(&b, "warning: %s is read as it is, and the board's start cannot import it: %s\n", report.Pending, report.PendingRefused)
		} else {
			fmt.Fprintf(&b, "%s is read as it is until the board's next start imports it\n", report.Pending)
		}
	}
	switch {
	case report.Kept != "":
		fmt.Fprintf(&b, "%s is unchanged since the import and not read; it stays for builds before this one still running\n", report.Kept)
	case report.LeftoverDefaults:
		fmt.Fprintf(&b, "%s is not read and sets nothing but defaults, as an older build writes "+
			"when it finds config.toml missing; importing it would only undo your settings, and it is safe to delete\n", report.Leftover)
	case report.Leftover != "":
		fmt.Fprintf(&b, "warning: %s has changed since the import and is not read: the board's settings are in its store. "+
			"`gate-inbox config import --merge %s` lays it over your settings, `gate-inbox config import %s` makes it them; "+
			"otherwise move it away\n", report.Leftover, report.Leftover, report.Leftover)
	}
	return cmdline.Emit(out, *asJSON, report, strings.TrimSuffix(b.String(), "\n"))
}

// ConfigSetting is one setting as `gate-inbox config get --json` prints it.
type ConfigSetting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Override is the key of your setting that gives it this value, ""
	// when it is a default.
	Override string `json:"override,omitempty"`
}

func runConfigGet(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigGet)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	key, err := config.CanonicalKey(operands[0])
	if err != nil {
		return err
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return err
	}
	overrides, err := currentOverrides(configDir)
	if err != nil {
		return err
	}
	settings := config.Settings(cfg)
	var found []ConfigSetting
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		if name == key || strings.HasPrefix(name, key+".") || strings.HasPrefix(name, key+"[") {
			found = append(found, ConfigSetting{Key: name, Value: settings[name], Override: overrideOf(name, overrides)})
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("no setting %s (`gate-inbox config export` shows them all)", key)
	}
	var b strings.Builder
	for _, s := range found {
		origin := "default"
		if s.Override != "" {
			origin = "yours"
		}
		fmt.Fprintf(&b, "%s = %s  (%s)\n", s.Key, s.Value, origin)
	}
	return cmdline.Emit(out, *asJSON, found, strings.TrimSuffix(b.String(), "\n"))
}

// overrideOf is the override that sets the setting called name, or "".
func overrideOf(name string, overrides config.Overrides) string {
	for key := range overrides {
		if name == key || strings.HasPrefix(name, key+".") || strings.HasPrefix(name, key+"[") {
			return key
		}
	}
	return ""
}

func currentOverrides(configDir string) (config.Overrides, error) {
	st, err := openConfigStore(configDir)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return st.CurrentConfigOverrides(configDir)
}

// parseValue reads a value as TOML -- 3, true, "text", ["a", "b"],
// {high = 400000} -- and anything that is not one TOML value as a string,
// so `config set editor vim` needs no quotes.
func parseValue(text string) any {
	var doc map[string]any
	if meta, err := toml.Decode("value = "+text, &doc); err == nil && len(meta.Keys()) > 0 && len(doc) == 1 {
		if value, ok := doc["value"]; ok {
			return value
		}
	}
	return text
}

func runConfigSet(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigSet)
	operands, err := parseCommand(out, set, args, 2, 2)
	if err != nil {
		return err
	}
	key, err := config.CanonicalKey(operands[0])
	if err != nil {
		return err
	}
	values := config.Overrides{}
	switch value := parseValue(operands[1]).(type) {
	case map[string]any:
		// An inline table sets each of its keys, so the defaults' other
		// keys in that table stay.
		for sub, leaf := range config.Flatten(value) {
			values[key+"."+sub] = leaf
		}
	default:
		values[key] = value
	}
	change, err := changeConfig(out, configDir, store.ConfigSourceSet, func(o config.Overrides) (config.Overrides, error) {
		maps.Copy(o, values)
		return o, nil
	})
	if errors.Is(err, store.ErrConfigUnchanged) {
		fmt.Fprintf(out, "%s is already set to that\n", key)
		return nil
	}
	if err != nil {
		return fmt.Errorf("config set %s: %w", key, err)
	}
	return printChange(out, change)
}

func runConfigUnset(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigUnset)
	operands, err := parseCommand(out, set, args, 1, cmdline.AnyNumber)
	if err != nil {
		return err
	}
	var keys []string
	for _, operand := range operands {
		key, err := config.CanonicalKey(operand)
		if err != nil {
			return err
		}
		keys = append(keys, key)
	}
	change, err := changeConfig(out, configDir, store.ConfigSourceUnset, func(o config.Overrides) (config.Overrides, error) {
		for name := range o {
			for _, key := range keys {
				if name == key || strings.HasPrefix(name, key+".") {
					delete(o, name)
				}
			}
		}
		return o, nil
	})
	if errors.Is(err, store.ErrConfigUnchanged) {
		fmt.Fprintf(out, "you have no setting at %s; it already follows the default\n", strings.Join(keys, ", "))
		return nil
	}
	if err != nil {
		return fmt.Errorf("config unset: %w", err)
	}
	return printChange(out, change)
}

func printChange(out io.Writer, change store.ConfigChange) error {
	for _, k := range change.Keys {
		switch {
		case k.New == "":
			fmt.Fprintf(out, "unset %s (was %s)\n", k.Key, k.Old)
		case k.Old == "":
			fmt.Fprintf(out, "set %s = %s\n", k.Key, k.New)
		default:
			fmt.Fprintf(out, "set %s = %s (was %s)\n", k.Key, k.New, k.Old)
		}
	}
	fmt.Fprintf(out, "change %d; `gate-inbox config revert %d` undoes it\n", change.ID, change.ID)
	return nil
}

// ConfigOverrideRow is one row of `gate-inbox config list --json`.
type ConfigOverrideRow struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}

func runConfigList(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigList)
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	st, err := openConfigStore(configDir)
	if err != nil {
		return err
	}
	defer st.Close()
	list, err := st.ConfigOverrideList()
	if err != nil {
		return err
	}
	rows := make([]ConfigOverrideRow, 0, len(list))
	var b strings.Builder
	for _, o := range list {
		value, err := config.EncodeValue(o.Value)
		if err != nil {
			return err
		}
		rows = append(rows, ConfigOverrideRow{Key: o.Key, Value: value, Source: o.Source, UpdatedAt: o.UpdatedAt.UTC()})
		fmt.Fprintf(&b, "%s = %s  (%s, %s)\n", o.Key, value, o.Source, o.UpdatedAt.UTC().Format(time.RFC3339))
	}
	if len(rows) == 0 {
		b.WriteString("every setting follows the defaults\n")
		if status, err := st.ConfigStatus(configDir); err == nil && status.Pending != "" {
			fmt.Fprintf(&b, "%s is read as it is until the board's next start imports it\n", status.Pending)
		}
	}
	return cmdline.Emit(out, *asJSON, rows, strings.TrimSuffix(b.String(), "\n"))
}

const exportHeader = `# The board's settings: only what differs from the defaults.
# Edit with ` + "`gate-inbox config edit`" + `, or change one with ` + "`gate-inbox config set`" + `.
# A key left out follows the default, including the defaults of later releases.
`

// exportText is the operator's settings as a config.toml, with the built-in
// defaults after them as comments unless bare.
func exportText(overrides config.Overrides, bare bool) (string, error) {
	text, err := config.ExportTOML(overrides)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(exportHeader + "\n")
	b.WriteString(text)
	if bare {
		return b.String(), nil
	}
	b.WriteString("\n# ---------------------------------------------------------------------\n")
	b.WriteString("# The built-in defaults, for reference. A setting above wins over these.\n")
	b.WriteString("# ---------------------------------------------------------------------\n")
	for _, line := range strings.Split(strings.TrimRight(config.DefaultText(), "\n"), "\n") {
		if line == "" {
			b.WriteString("#\n")
			continue
		}
		b.WriteString("# " + line + "\n")
	}
	return b.String(), nil
}

func runConfigExport(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigExport)
	bare := set.Bool("no-defaults", false, "leave out the built-in defaults printed as comments after your settings")
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	overrides, err := currentOverrides(configDir)
	if err != nil {
		return err
	}
	text, err := exportText(overrides, *bare)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, text)
	return err
}

// readOverridesFile reads a config.toml as the settings it spells out:
// every key in it, defaults included, since writing one down is choosing it.
func readOverridesFile(path string) (config.Overrides, error) {
	o, _, err := config.FileSource(path).Overrides()
	return o, err
}

// editorLine is the editor `config edit` opens: $VISUAL, then $EDITOR, then
// the config's editor, then vi.
func editorLine(configDir string) string {
	for _, key := range []string{"VISUAL", "EDITOR"} {
		if line := strings.TrimSpace(os.Getenv(key)); line != "" {
			return line
		}
	}
	if cfg, err := config.LoadDir(configDir); err == nil && strings.TrimSpace(cfg.Editor) != "" {
		return cfg.Editor
	}
	return "vi"
}

// runEditor opens path in the editor; a variable for tests.
var runEditor = func(line, path string) error {
	cmd := exec.Command("sh", "-c", line+` "$1"`, "sh", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func runConfigEdit(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigEdit)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	overrides, err := currentOverrides(configDir)
	if err != nil {
		return err
	}
	text, err := exportText(overrides, false)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("", "gate-inbox-config-*.toml")
	if err != nil {
		return err
	}
	path := file.Name()
	if _, err := file.WriteString(text); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := runEditor(editorLine(configDir), path); err != nil {
		return fmt.Errorf("config edit: the editor failed (%w); your edit is kept in %s", err, path)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(saved) == text {
		os.Remove(path)
		fmt.Fprintln(out, "no change")
		return nil
	}
	edited, err := readOverridesFile(path)
	if err != nil {
		return fmt.Errorf("config edit: %w; your edit is kept in %s for `gate-inbox config import %s`", err, path, path)
	}
	change, err := changeConfig(out, configDir, store.ConfigSourceEdit, func(config.Overrides) (config.Overrides, error) {
		return edited, nil
	})
	if errors.Is(err, store.ErrConfigUnchanged) {
		os.Remove(path)
		fmt.Fprintln(out, "no change")
		return nil
	}
	if err != nil {
		return fmt.Errorf("config edit: %w; nothing was changed, and your edit is kept in %s for `gate-inbox config import %s`", err, path, path)
	}
	os.Remove(path)
	return printChange(out, change)
}

func runConfigImport(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigImport)
	merge := set.Bool("merge", false, "lay the file over your settings rather than make it your settings")
	operands, err := parseCommand(out, set, args, 0, 1)
	if err != nil {
		return err
	}
	st, err := openConfigStore(configDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if len(operands) == 0 {
		imported, ok, err := st.ImportConfigDir(configDir, time.Now())
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(out, "nothing to import: the board's settings are already in its store, or there is no config.toml")
			return nil
		}
		fmt.Fprintf(out, "imported %s, which stays for older builds and is no longer read; report: %s\n",
			imported.Files[0].Name, filepath.Join(configDir, imported.Report))
		return nil
	}
	path, err := filepath.Abs(operands[0])
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	plan, err := config.PlanImport(path, data)
	if err != nil {
		return err
	}
	change, err := changeConfig(out, configDir, store.ConfigSourceImport, func(o config.Overrides) (config.Overrides, error) {
		if !*merge {
			o = config.Overrides{}
		}
		maps.Copy(o, plan.Overrides)
		return o, nil
	})
	switch {
	case errors.Is(err, store.ErrConfigUnchanged):
		fmt.Fprintln(out, "no change: your settings already match the file")
	case err != nil:
		return fmt.Errorf("config import %s: %w", path, err)
	default:
		if err := printChange(out, change); err != nil {
			return err
		}
	}
	// The board's own config.toml, imported by hand, is recorded as the
	// board's import records it, so it stops being reported as changed.
	if path == filepath.Join(configDir, store.ConfigFileName) {
		if err := st.RecordConfigFile(path, time.Now()); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s is recorded as imported and no longer reported, until it changes again\n", path)
	}
	return nil
}

func runConfigHistory(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigHistory)
	limit := set.Int("limit", 20, "how many changes to list, newest first; 0 for all")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	st, err := openConfigStore(configDir)
	if err != nil {
		return err
	}
	defer st.Close()
	history, err := st.ConfigHistory(*limit)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, change := range history {
		fmt.Fprintf(&b, "change %d  %s  %s\n", change.ID, change.At.UTC().Format(time.RFC3339), change.Source)
		for _, k := range change.Keys {
			old, next := k.Old, k.New
			if old == "" {
				old = "(default)"
			}
			if next == "" {
				next = "(default)"
			}
			fmt.Fprintf(&b, "  %s: %s -> %s\n", k.Key, old, next)
		}
	}
	if len(history) == 0 {
		b.WriteString("no changes yet\n")
	}
	if history == nil {
		history = []store.ConfigChange{}
	}
	return cmdline.Emit(out, *asJSON, history, strings.TrimSuffix(b.String(), "\n"))
}

func runConfigRevert(out io.Writer, args []string, _, configDir string) error {
	set := cmdline.NewFlagSet(usageConfigRevert)
	force := set.Bool("force", false, "put back what the change replaced even where a later change set the same key since")
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	var id int64
	if _, err := fmt.Sscan(operands[0], &id); err != nil || id <= 0 {
		return fmt.Errorf("config revert: %q is not a change number (`gate-inbox config history` lists them)", operands[0])
	}
	st, err := openConfigStore(configDir)
	if err != nil {
		return err
	}
	defer st.Close()
	change, err := st.RevertConfigChange(id, *force, checkConfig)
	if errors.Is(err, store.ErrConfigUnchanged) {
		fmt.Fprintf(out, "change %d is already undone\n", id)
		return nil
	}
	if err != nil {
		return fmt.Errorf("config revert: %w", err)
	}
	return printChange(out, change)
}
