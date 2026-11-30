package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

// instanceName is the shape of a secondary board's name. It becomes a
// directory and a tmux socket, so it stays lowercase, short and free of
// separators.
var instanceName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// instanceFlag reads --instance <name> or --instance=<name>. A false ok
// means the first argument is not this flag at all.
func instanceFlag(args []string) (name string, ok bool, err error) {
	if len(args) == 0 {
		return "", false, nil
	}
	switch {
	case args[0] == "--instance":
		if len(args) < 2 {
			return "", true, errors.New("--instance needs a name")
		}
		name = args[1]
		if len(args) > 2 {
			return "", true, errors.New("--instance takes one name and no other arguments")
		}
	case strings.HasPrefix(args[0], "--instance="):
		name = strings.TrimPrefix(args[0], "--instance=")
		if name == "" {
			return "", true, errors.New("--instance needs a name")
		}
		if len(args) > 1 {
			return "", true, errors.New("--instance takes one name and no other arguments")
		}
	default:
		return "", false, nil
	}
	if !instanceName.MatchString(name) {
		return "", true, fmt.Errorf("instance name %q must be 1-32 lowercase letters, digits, - or _", name)
	}
	return name, true, nil
}

// runInstance starts a board beside the main one. The instance has its own
// home, state and tmux server, so its review queue can prepare and run
// sessions without touching the first board's sessions. Its config is a copy
// of the main config on first use, with its own tmux socket.
func runInstance(version string, registry *extension.Registry, name string) error {
	mainDir, err := config.Dir()
	if err != nil {
		return err
	}
	dir, err := prepareInstance(mainDir, name)
	if err != nil {
		return err
	}
	if err := os.Setenv(config.HomeEnv, dir); err != nil {
		return err
	}
	// A board started from inside a session must not inherit that session's
	// tmux server or row identity.
	_ = os.Unsetenv("TMUX")
	_ = os.Unsetenv("TMUX_PANE")
	_ = os.Unsetenv("GATE_INBOX_SESSION_ID")

	tmuxDir, err := instanceTmuxDir(name)
	if err != nil {
		return err
	}
	if err := os.Setenv("TMUX_TMPDIR", tmuxDir); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Instance %s: home %s\nIts review queue and sessions are separate from the first board.\n\n", name, dir)
	return runBoard(version+" instance "+name, registry, true)
}

// prepareInstance creates the instance home and, on first use, writes a
// config copied from the main board with its tmux server and adoption list
// replaced. A later edit to the instance config is left alone.
func prepareInstance(mainDir, name string) (string, error) {
	dir := filepath.Join(mainDir, "instances", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "config.toml")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		var body []byte
		if raw, err := os.ReadFile(filepath.Join(mainDir, "config.toml")); err == nil {
			body = stripTopLevelKeys(raw, "tmux_socket", "adopt_sockets")
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		header := fmt.Sprintf("# Board instance %s, started with --instance.\n"+
			"# Copied from the main board on first use; edits here stay in this instance.\n"+
			"tmux_socket = %q\n"+
			"adopt_sockets = []\n\n", name, "gi-"+name)
		if err := os.WriteFile(path, append([]byte(header), body...), 0o644); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); errors.Is(err, os.ErrNotExist) {
		if err := copyInstanceSettings(mainDir, dir); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	for _, name := range []string{"keys.toml", "snippets.json", "launch_snippets.json"} {
		if err := copyInstanceFile(mainDir, dir, name); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// copyInstanceSettings seeds a new instance's state with the main board's
// preferences, so its review queue, triage and look start where the first
// board is instead of at first-run defaults. Keys that name a session stay
// behind: they belong to the main board's rows.
func copyInstanceSettings(mainDir, dir string) error {
	mainDB := filepath.Join(mainDir, "state.db")
	if _, err := os.Stat(mainDB); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	src, err := store.OpenReadOnly(mainDB)
	if err != nil {
		return err
	}
	settings, settingsErr := src.Settings()
	src.Close()
	if settingsErr != nil {
		return settingsErr
	}
	dst, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return err
	}
	defer dst.Close()
	for key, value := range settings {
		if strings.ContainsAny(key, "/:") {
			continue
		}
		if err := dst.SetSetting(key, value); err != nil {
			return err
		}
	}
	return nil
}

func copyInstanceFile(mainDir, dir, name string) error {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(mainDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// stripTopLevelKeys removes keys from the top level of a TOML document, so
// the instance's replacements do not collide with the copied values. A key
// inside a table is a different key and is left alone.
func stripTopLevelKeys(raw []byte, keys ...string) []byte {
	if len(keys) == 0 {
		return raw
	}
	names := make(map[string]bool, len(keys))
	for _, key := range keys {
		names[key] = true
	}
	lines := strings.SplitAfter(string(raw), "\n")
	out := lines[:0]
	inTable := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inTable = true
		}
		if !inTable {
			key, _, found := strings.Cut(trimmed, "=")
			if found && names[strings.TrimSpace(key)] {
				continue
			}
		}
		out = append(out, line)
	}
	return []byte(strings.Join(out, ""))
}

// instanceTmuxDir is a short private socket directory. The path is under
// /tmp because tmux's unix socket path is capped near 100 bytes, and the
// instance home under the operator's config directory is already long.
func instanceTmuxDir(name string) (string, error) {
	dir := filepath.Join("/tmp", "gi-"+strconv.Itoa(os.Getuid()), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}
