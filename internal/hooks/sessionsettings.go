package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/parentseal"
)

// A session's own settings file.
//
// Every claude session launches with the one shared hooks file. A session
// whose parent granted it a permission launches with a file of its own
// instead: the same hooks, plus the grants. It cannot be the shared file,
// which every session reads, and it cannot be a project's
// settings.local.json, which every session in that directory reads --
// including the parent, its siblings and the user's own, and for a spawn
// diverted past the trust dialog, the parent's checkout itself. And it cannot
// be a second --settings flag beside the shared one: Claude Code 2.1.286 keeps
// only the last --settings it is given (measured: a deny in the first file of
// two was not applied), so the hooks and the grants have to travel in one
// file.
//
// A session whose tier carries an auto-compact window (tools.<name>.compact_window)
// gets its own file for the same reason: the window rides in it as
// autoCompactWindow, beside whatever grants it holds. Claude Code 2.1.304
// reads it at launch only (measured: a session launched on 300000 still
// reported 300000 from /autocompact after the file was rewritten to 600000,
// whether replaced by rename or written in place), and
// CLAUDE_CODE_AUTO_COMPACT_WINDOW in its environment overrides it. 2.1.310
// still does, and watches no other file for it either: a session launched
// without --settings kept the window its project's settings.local.json gave
// it at launch after that file was rewritten, and a turn taken in between
// changed neither.
//
// Beside the window rides autoCompactEnabled = true, unless the tool's
// auto_compact_enabled is false: a user whose own settings.json turns
// auto-compact off would otherwise never compact, and the window would do
// nothing. The --settings file outranks the user's, so this turns it on for
// the session alone. The key comes and goes with the window, so a session
// with no window keeps the user's own setting.

// sessionSettingsPrefix starts every settings file a launch carries, the
// shared one and each session's own. The poller looks for it in a running
// process's argv to tell a wired session from one restarted by hand.
const sessionSettingsPrefix = "claude-settings"

// SessionSettingsPath is the settings file of a session with launch overrides.
func (m *Manager) SessionSettingsPath(id string) string {
	return filepath.Join(m.dir, sessionSettingsPrefix+"."+id+".json")
}

// LaunchSettingsPath is the settings file a launch of id carries: its own
// when it has one, the shared file otherwise.
func (m *Manager) LaunchSettingsPath(id string) string {
	if id != "" {
		if _, err := os.Stat(m.SessionSettingsPath(id)); err == nil {
			return m.SessionSettingsPath(id)
		}
	}
	return m.SettingsPath()
}

// WriteSessionSettings writes id's own settings file: the shared hooks with
// grants merged in, keeping any launch overrides the file already carries.
// With no grants and no overrides it removes the file, and the session goes back
// to the shared one at its next launch.
func (m *Manager) WriteSessionSettings(id string, grants []grant.Grant) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	path := m.SessionSettingsPath(id)
	// A file that cannot be read keeps no overrides. The next launch
	// restores its endpoint, and the poller restores its window.
	previous, _ := m.readSessionSettings(id)
	window := compactWindow(previous)
	enabled := compactEnabled(previous)
	consent := skipConsent(previous)
	statusLine := previous[statusLineKey]
	grants = append(slices.Clone(grants), m.StandingGrants()...)
	settings, err := m.hookSettings()
	if err != nil {
		return "", err
	}
	// A file already written keeps its own env whole, a variable it took
	// out of the shared defaults included (SetSessionHorizontalScroll); a new
	// one starts on the shared defaults.
	shared, _ := settings["env"].(map[string]any)
	env := shared
	if previous != nil {
		env, _ = previous["env"].(map[string]any)
	}
	ownEnv := !maps.EqualFunc(env, shared, reflect.DeepEqual)
	if len(grants) == 0 && window == 0 && !ownEnv && !consent && statusLine == nil {
		return path, removeIfExists(path)
	}
	grant.Apply(settings, grants)
	delete(settings, "env")
	if len(env) > 0 {
		settings["env"] = env
	}
	if consent {
		settings[skipConsentKey] = true
	}
	if statusLine != nil {
		settings[statusLineKey] = statusLine
	}
	if window > 0 {
		settings[compactWindowKey] = window
		if enabled {
			settings[compactEnabledKey] = true
		}
	}
	return path, writeSettings(m.dir, path, settings)
}

// SetSessionProviderURL keeps Claude settings from routing a provider's bearer to another endpoint.
func (m *Manager) SetSessionProviderURL(id, baseURL string) error {
	return m.SetSessionEnv(id, "ANTHROPIC_BASE_URL", baseURL)
}

// OneMillionContextEnv is Claude Code's switch for its 1M-token context
// window. A user's own settings.json can turn it on for every session; a
// session's own file setting it to "0" turns it back off for that session,
// since a --settings file outranks the user's settings, env included.
const OneMillionContextEnv = "CLAUDE_CODE_DISABLE_1M_CONTEXT"

// SetSessionEnv sets one variable in the env block of id's own settings
// file, making the file when the session had none, or takes it out when
// value is empty. Claude Code applies a settings file's env over the
// process environment, and a --settings file over the user's own
// settings.json, so this is the one place a launch can set a variable the
// user's settings also set. Unchanged, it writes nothing.
func (m *Manager) SetSessionEnv(id, key, value string) error {
	if err := checkID(id); err != nil {
		return err
	}
	settings, err := m.readSessionSettings(id)
	if err != nil || settings == nil && value == "" {
		return err
	}
	if settings == nil {
		settings, err = m.hookSettings()
		if err != nil {
			return err
		}
	}
	env, _ := settings["env"].(map[string]any)
	if current, _ := env[key].(string); current == value {
		return nil
	}
	path := m.SessionSettingsPath(id)
	if value != "" {
		if env == nil {
			env = map[string]any{}
		}
		env[key] = value
		settings["env"] = env
	} else {
		delete(env, key)
		if len(env) == 0 {
			delete(settings, "env")
		}
		bare, err := m.carriesNothing(settings)
		if err != nil {
			return err
		}
		if bare {
			return removeIfExists(path)
		}
	}
	return writeSettings(m.dir, path, settings)
}

// HorizontalScrollEnv is Claude Code's switch (2.1.354 on) for scrolling
// wide tables and code blocks sideways in fullscreen; "0" wraps them
// instead. The shared settings file sets it to "0", so every session wraps
// by default: a --settings file's env outranks the operator's own
// settings.json, the project's settings files and the shell (measured on
// 2.1.358: with "0" in settings.json, a --settings env of "7" was what the
// session's shell saw). A tool with horizontal_scroll set takes
// the variable out of the session's own file (SetSessionHorizontalScroll),
// leaving Claude Code's default and the operator's own settings in charge.
const HorizontalScrollEnv = "CLAUDE_CODE_HORIZONTAL_SCROLL"

// horizontalScrollOff is HorizontalScrollEnv's value in the shared file.
const horizontalScrollOff = "0"

// SetSessionHorizontalScroll gives id's next launch the tool's
// horizontal_scroll setting. On, the session's own file, made when it had
// none, carries no HorizontalScrollEnv. Off, a session with its own file
// gets the shared default back in it, and one without stays on the shared
// file, which already carries it; a file left with nothing of its own is
// removed. Unchanged, it writes nothing.
func (m *Manager) SetSessionHorizontalScroll(id string, on bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	path := m.SessionSettingsPath(id)
	settings, err := m.readSessionSettings(id)
	if err != nil {
		return err
	}
	if settings == nil {
		if !on {
			return nil
		}
		if settings, err = m.hookSettings(); err != nil {
			return err
		}
		grant.Apply(settings, m.StandingGrants())
	}
	env, _ := settings["env"].(map[string]any)
	current, set := env[HorizontalScrollEnv]
	if on {
		if !set {
			return nil
		}
		delete(env, HorizontalScrollEnv)
		if len(env) == 0 {
			delete(settings, "env")
		}
		return writeSettings(m.dir, path, settings)
	}
	if current == horizontalScrollOff {
		return nil
	}
	if env == nil {
		env = map[string]any{}
	}
	env[HorizontalScrollEnv] = horizontalScrollOff
	settings["env"] = env
	bare, err := m.carriesNothing(settings)
	if err != nil {
		return err
	}
	if bare {
		return removeIfExists(path)
	}
	return writeSettings(m.dir, path, settings)
}

// skipConsentKey is the Claude Code setting that records consent to Bypass
// Permissions mode. Claude Code 2.1.326 reads it from the --settings file
// (flagSettings) as well as the user's own settings, and with it skips the
// "WARNING: Claude Code running in Bypass Permissions mode" dialog, cursor
// on "No, exit", that otherwise stops a --dangerously-skip-permissions
// launch before its first turn (measured both ways). In the session's own
// file it is consent for that launch alone: nothing is written to the
// operator's settings, and a session launched with prompts on carries none.
const skipConsentKey = "skipDangerousModePermissionPrompt"

func skipConsent(settings map[string]any) bool {
	on, _ := settings[skipConsentKey].(bool)
	return on
}

// SetSessionSkipConsent puts the operator's bypass consent into id's own
// settings file for a launch with permissions skipped, making the file when
// the session had none, and takes it out for a launch with prompts on, so a
// session relaunched with its prompts back carries no consent. Unchanged, it
// writes nothing.
func (m *Manager) SetSessionSkipConsent(id string, on bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	path := m.SessionSettingsPath(id)
	settings, err := m.readSessionSettings(id)
	if err != nil {
		return err
	}
	if settings == nil {
		if !on {
			return nil
		}
		if settings, err = m.hookSettings(); err != nil {
			return err
		}
		grant.Apply(settings, m.StandingGrants())
	}
	if skipConsent(settings) == on {
		return nil
	}
	if on {
		settings[skipConsentKey] = true
		return writeSettings(m.dir, path, settings)
	}
	delete(settings, skipConsentKey)
	bare, err := m.carriesNothing(settings)
	if err != nil {
		return err
	}
	if bare {
		return removeIfExists(path)
	}
	return writeSettings(m.dir, path, settings)
}

// statusLineKey is the Claude Code setting a status line travels as: an
// object naming the command Claude Code runs to draw it. In the session's own
// file it is that session's alone, and outranks the user's own statusLine.
const statusLineKey = "statusLine"

// SessionStatusLine is the status line command id's own settings file
// carries, or "" when it has no file or the file sets none.
func (m *Manager) SessionStatusLine(id string) (string, error) {
	settings, err := m.readSessionSettings(id)
	if settings == nil || err != nil {
		return "", err
	}
	return statusLineCommand(settings), nil
}

func statusLineCommand(settings map[string]any) string {
	line, _ := settings[statusLineKey].(map[string]any)
	command, _ := line["command"].(string)
	return command
}

// SetSessionStatusLine puts command into id's own settings file as its status
// line, making the file when the session had none, or takes the status line
// out when command is empty, removing a file left with no other overrides so
// the session goes back to the shared one. Unchanged, it writes nothing.
func (m *Manager) SetSessionStatusLine(id, command string) error {
	if err := checkID(id); err != nil {
		return err
	}
	path := m.SessionSettingsPath(id)
	settings, err := m.readSessionSettings(id)
	if err != nil {
		return err
	}
	if settings == nil {
		if command == "" {
			return nil
		}
		if settings, err = m.hookSettings(); err != nil {
			return err
		}
		grant.Apply(settings, m.StandingGrants())
	}
	_, had := settings[statusLineKey]
	if command == "" && !had || command != "" && statusLineCommand(settings) == command {
		return nil
	}
	if command != "" {
		settings[statusLineKey] = map[string]any{"type": "command", "command": command}
		return writeSettings(m.dir, path, settings)
	}
	delete(settings, statusLineKey)
	bare, err := m.carriesNothing(settings)
	if err != nil {
		return err
	}
	if bare {
		return removeIfExists(path)
	}
	return writeSettings(m.dir, path, settings)
}

// compactWindowKey is the Claude Code setting the window travels as.
const compactWindowKey = "autoCompactWindow"

// compactEnabledKey is the Claude Code setting that turns auto-compact on.
// It is written beside the window, so a user's own false cannot leave the
// window doing nothing.
const compactEnabledKey = "autoCompactEnabled"

// SessionCompactWindow is the auto-compact window id's own settings file
// carries, or 0 when it has no file or the file sets none.
func (m *Manager) SessionCompactWindow(id string) (int, error) {
	window, _, err := m.SessionAutoCompact(id)
	return window, err
}

// SessionAutoCompact is the auto-compact window id's own settings file
// carries, and whether it turns auto-compact on beside it.
func (m *Manager) SessionAutoCompact(id string) (int, bool, error) {
	settings, err := m.readSessionSettings(id)
	if settings == nil || err != nil {
		return 0, false, err
	}
	return compactWindow(settings), compactEnabled(settings), nil
}

// SetSessionCompactWindow is SetSessionAutoCompact with auto-compact turned
// on beside the window, the default.
func (m *Manager) SetSessionCompactWindow(id string, window int) error {
	return m.SetSessionAutoCompact(id, window, true)
}

// SetSessionAutoCompact puts window into id's own settings file, making the
// file when the session had none, with autoCompactEnabled = true beside it
// when enable is set and without it otherwise. 0 takes both out, and a file
// with no other overrides is removed so the session goes back to the shared
// one. It writes nothing when the file already says so, so the poller can
// call it on every pass.
func (m *Manager) SetSessionAutoCompact(id string, window int, enable bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	path := m.SessionSettingsPath(id)
	settings, err := m.readSessionSettings(id)
	if err != nil {
		return err
	}
	if settings == nil {
		if window == 0 {
			return nil
		}
		if settings, err = m.hookSettings(); err != nil {
			return err
		}
		grant.Apply(settings, m.StandingGrants())
	}
	on := window > 0 && enable
	_, hasEnabled := settings[compactEnabledKey]
	if compactWindow(settings) == window && hasEnabled == on && compactEnabled(settings) == on {
		return nil
	}
	if on {
		settings[compactEnabledKey] = true
	} else {
		delete(settings, compactEnabledKey)
	}
	if window > 0 {
		settings[compactWindowKey] = window
		return writeSettings(m.dir, path, settings)
	}
	delete(settings, compactWindowKey)
	bare, err := m.carriesNothing(settings)
	if err != nil {
		return err
	}
	if bare {
		return removeIfExists(path)
	}
	return writeSettings(m.dir, path, settings)
}

// Launched compact window.
//
// The settings file says what id's next launch will compact at, which is not
// what the running process does once the tier has moved. A launch records
// the window it carried, so the board can say a change waits for a restart.

// launchedCompactPrefix starts the name of the file that records the window a
// session launched on. PruneOrphans finds it by this name.
const launchedCompactPrefix = "compact-launched"

func (m *Manager) launchedCompactPath(id string) string {
	return filepath.Join(m.dir, launchedCompactPrefix+"."+id)
}

// RecordLaunchedCompactWindow notes the window id's own settings file carries
// as id launches on it.
func (m *Manager) RecordLaunchedCompactWindow(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	window, err := m.SessionCompactWindow(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return err
	}
	return WriteWhole(m.launchedCompactPath(id), strconv.Itoa(window))
}

// LaunchedCompactWindow is the window id last launched on, 0 for the CLI's
// own, and false when no launch recorded one.
func (m *Manager) LaunchedCompactWindow(id string) (int, bool) {
	if checkID(id) != nil {
		return 0, false
	}
	raw, err := os.ReadFile(m.launchedCompactPath(id))
	if err != nil {
		return 0, false
	}
	return launchedCompactWindow(raw)
}

// launchedCompactWindow reads a launch stamp's content.
func launchedCompactWindow(raw []byte) (int, bool) {
	window, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return window, err == nil
}

// readSessionSettings is id's own settings file, or nil when it has none.
func (m *Manager) readSessionSettings(id string) (map[string]any, error) {
	path := m.SessionSettingsPath(id)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseSessionSettings(path, raw)
}

// parseSessionSettings decodes the settings file at path, read as raw.
func parseSessionSettings(path string, raw []byte) (map[string]any, error) {
	settings := map[string]any{}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, fmt.Errorf("hooks: %s is not JSON: %w", path, err)
	}
	return settings, nil
}

// carriesNothing reports whether settings is no more than the shared hooks
// file would give a session with no grants: nothing a launch on the shared
// file would miss.
func (m *Manager) carriesNothing(settings map[string]any) (bool, error) {
	if len(m.StandingGrants()) > 0 {
		return false, nil
	}
	base, err := m.hookSettings()
	if err != nil {
		return false, err
	}
	trimmed := maps.Clone(settings)
	delete(trimmed, "hooks")
	have, err := json.Marshal(trimmed)
	if err != nil {
		return false, err
	}
	want, err := json.Marshal(base)
	if err != nil {
		return false, err
	}
	return bytes.Equal(have, want), nil
}

// compactWindow reads the window out of a decoded settings file.
func compactWindow(settings map[string]any) int {
	switch v := settings[compactWindowKey].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// compactEnabled reports whether a decoded settings file turns auto-compact
// on.
func compactEnabled(settings map[string]any) bool {
	on, _ := settings[compactEnabledKey].(bool)
	return on
}

// RefreshSessionSettings rewrites id's own settings file, when it has one,
// with the current hooks and the grants it already carries. A launch calls it
// for the same reason it refreshes the shared file: an upgrade can change the
// hooks, and a granted session must not keep the old ones.
func (m *Manager) RefreshSessionSettings(id string) error {
	if id == "" {
		return nil
	}
	path := m.SessionSettingsPath(id)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if len(m.StandingGrants()) == 0 {
			return nil
		}
		_, err := m.WriteSessionSettings(id, nil)
		return err
	}
	if err != nil {
		return err
	}
	settings := map[string]any{}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return fmt.Errorf("hooks: %s is not JSON: %w", path, err)
	}
	// The hooks ride the Gate Inbox plugin now. A file written before it
	// still carries them, and beside the plugin's they would fire twice.
	delete(settings, "hooks")
	grant.Apply(settings, m.StandingGrants())
	return writeSettings(m.dir, path, settings)
}

// Standing grants.
//
// A permission the user approved once for every session stands until it is
// revoked: each Claude Code session Gate Inbox launches carries it in its own
// settings file. Before this a grant lasted two hours on one child, so the
// same command prefix came back as a fresh approval question for the same
// child after its window, for its siblings, and for the next session (8 of 20
// grants measured to 2026-10-11 re-granted a prefix already approved). The
// store keeps the record; this file is the copy a launch reads, because a
// launch does not open the store.

// StandingGrantsFile is where the standing grants are kept for launches.
func (m *Manager) StandingGrantsFile() string {
	return filepath.Join(m.dir, "standing-grants.json")
}

// WriteStandingGrants replaces the standing grants a launch reads.
func (m *Manager) WriteStandingGrants(grants []grant.Grant) error {
	if len(grants) == 0 {
		return removeIfExists(m.StandingGrantsFile())
	}
	body, err := json.Marshal(grants)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return err
	}
	return WriteWhole(m.StandingGrantsFile(), string(body))
}

// StandingGrants is every standing grant, each passed through grant.Check
// again so a hand-edited file cannot widen past what a grant may be. A file
// that cannot be read grants nothing.
func (m *Manager) StandingGrants() []grant.Grant {
	raw, err := os.ReadFile(m.StandingGrantsFile())
	if err != nil {
		return nil
	}
	var grants []grant.Grant
	if err := json.Unmarshal(raw, &grants); err != nil {
		return nil
	}
	return slices.DeleteFunc(grants, func(g grant.Grant) bool { return grant.Check(grant.Normalise(g)) != nil })
}

func (m *Manager) hookSettings() (map[string]any, error) {
	content, err := settingsContent(parentseal.KeyDir(m.root))
	if err != nil {
		return nil, err
	}
	settings := map[string]any{}
	return settings, json.Unmarshal(content, &settings)
}

func writeSettings(dir, path string, settings map[string]any) error {
	body, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// checkID refuses an id that would put the file anywhere but beside the
// shared one.
func checkID(id string) error {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return fmt.Errorf("hooks: %q is not a session id", id)
	}
	return nil
}
