package app

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"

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
func runInstance(version, commit string, registry *extension.Registry, name string) error {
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

	tmuxDir, err := instanceTmuxDir(dir)
	if err != nil {
		return err
	}
	if err := os.Setenv("TMUX_TMPDIR", tmuxDir); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Instance %s: home %s\nIts review queue and sessions are separate from the first board.\n\n", name, dir)
	return runBoard(version+" instance "+name, commit, registry, true)
}

// prepareInstance creates the instance home and, on first use, writes a
// config copied from the main board with its tmux server and adoption list
// replaced. A later edit to the instance config is left alone.
func prepareInstance(mainDir, name string) (string, error) {
	dir, err := filepath.Abs(filepath.Join(mainDir, "instances", name))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "config.toml")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		document, err := mainSettings(mainDir)
		if err != nil {
			return "", err
		}
		document["tmux_socket"] = "gi-" + name
		document["adopt_sockets"] = []string{}
		var body bytes.Buffer
		fmt.Fprintf(&body, "# Board instance %s, started with --instance.\n"+
			"# The main board's settings on first use; the instance's first start imports\n"+
			"# them into its own store, and its settings stay its own from then on.\n", name)
		if err := toml.NewEncoder(&body).Encode(document); err != nil {
			return "", fmt.Errorf("encode instance config: %w", err)
		}
		if err := writeInstanceFile(path, body.Bytes()); err != nil {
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

// copyInstanceSettings publishes the new database after SQLite closes it, so
// another launch can only see a completed seed and a failed copy can retry.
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
	settings, err := src.InstancePreferences()
	if err := errors.Join(err, src.Close()); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, "state.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	dst, err := store.Open(path)
	if err != nil {
		return err
	}
	for key, value := range settings {
		if err := dst.SetSetting(key, value); err != nil {
			return errors.Join(err, dst.Close())
		}
	}
	// Closing the only connection checkpoints the WAL before the database
	// file is linked into the instance home.
	if err := dst.Close(); err != nil {
		return err
	}
	return linkInstanceFile(path, filepath.Join(dir, "state.db"))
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
	return writeInstanceFile(path, raw)
}

func writeInstanceFile(path string, body []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(body)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return linkInstanceFile(file.Name(), path)
}

// linkInstanceFile publishes a complete file without replacing a copy another
// launch created or an existing file the operator edited.
func linkInstanceFile(source, dest string) error {
	err := os.Link(source, dest)
	if errors.Is(err, os.ErrExist) {
		_, err = os.Stat(dest)
	}
	return err
}

// instanceTmuxDir uses the canonical home to distinguish equal instance names
// under different config roots. The short path leaves space for tmux's socket
// name within the Unix socket path limit.
func instanceTmuxDir(home string) (string, error) {
	sum := sha256.Sum256([]byte(home))
	uid := os.Getuid()
	dir := filepath.Join("/tmp", fmt.Sprintf("gi-%d-%x", uid, sum[:10]))
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != uint32(uid) {
		return "", fmt.Errorf("the instance tmux directory %s needs to be owned by this user with mode 0700", dir)
	}
	return dir, nil
}

// mainSettings is the main board's settings as a config.toml document, for
// a new instance to start from: what it changed from the defaults, so the
// instance follows the defaults wherever the main board does.
func mainSettings(mainDir string) (map[string]any, error) {
	if !store.HasBoardConfig(mainDir) {
		return map[string]any{}, nil
	}
	st, err := store.Open(filepath.Join(mainDir, "state.db"))
	if err != nil {
		return nil, err
	}
	defer st.Close()
	overrides, err := st.CurrentConfigOverrides(mainDir)
	if err != nil {
		return nil, err
	}
	return overrides.Table()
}
