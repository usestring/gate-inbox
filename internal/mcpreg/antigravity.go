package mcpreg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// The antigravity style registers the board's server into Google's
// Antigravity CLI (agy).
//
// agy 1.5 has no way to hand one session an MCP server: no launch flag names
// a config, its --settings flag refuses an mcpServers key, and GEMINI_HOME
// does not move where it reads servers from. It reads them from the global
// ~/.gemini/config/mcp_config.json, a workspace's .agents/mcp_config.json
// (the user's repository, not ours to write) and enabled plugins. So the
// server goes in the global file, once, as an entry that is inert in every
// agy the board did not launch, the way the board's global opencode plugin
// is.
//
// agy starts its stdio servers with its own environment, so the entry is a
// shell line that reads the launch's variables: it runs the board's server
// only when antigravitySessionEnv names the same session as
// GATE_INBOX_SESSION_ID, and exits at once otherwise. A plain agy has
// neither. An agy started from the shell of another board session inherits
// that session's id but not this marker, which only an antigravity launch
// sets to its own id, so it gets no server acting as that session either.
// The line names no binary or profile of its own: those ride the launch's
// environment, so every build and every config dir writes the same entry
// and a launch never rewrites the file another build's sessions read.
const (
	// antigravitySessionEnv is the session an antigravity launch was made
	// for; the global entry serves only when it matches the session's id.
	antigravitySessionEnv = "GATE_INBOX_ANTIGRAVITY_SESSION"
	// antigravityFlagsEnv holds the mcp verb's flags for this session:
	// its profile and its steering.
	antigravityFlagsEnv = "GATE_INBOX_ANTIGRAVITY_MCP_FLAGS"
)

// antigravityServerScript is the global entry's shell line. The flags are
// left unquoted on purpose so the shell splits them into arguments; they are
// only ever flag names and fixed profile and style words.
const antigravityServerScript = `[ -n "$` + hooks.EnvSessionID + `" ] && [ "$` + antigravitySessionEnv + `" = "$` + hooks.EnvSessionID +
	`" ] && [ -n "$` + hooks.EnvExecutable + `" ] || exit 0; exec "$` + hooks.EnvExecutable + `" mcp $` + antigravityFlagsEnv

// antigravityConfigPath is agy's global MCP config, a variable so tests can
// point it elsewhere.
var antigravityConfigPath = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "config", "mcp_config.json"), nil
}

// antigravityEntry is the global config's gate-inbox server.
func antigravityEntry() map[string]any {
	return map[string]any{
		"command":  "/bin/sh",
		"args":     []string{"-c", antigravityServerScript},
		"disabled": false,
	}
}

// antigravityCommand is apply for the antigravity style. The command is
// left alone: the session's server comes from the global entry, steered by
// the environment set here.
func antigravityCommand(exe, command string, env map[string]string, profile string, write bool) (string, error) {
	env[antigravitySessionEnv] = env[hooks.EnvSessionID]
	env[antigravityFlagsEnv] = strings.Join(serverArgs(profile, SteeringFlag, "antigravity")[1:], " ")
	if _, set := env[hooks.EnvExecutable]; !set {
		env[hooks.EnvExecutable] = exe
	}
	if !write {
		return command, nil
	}
	path, err := antigravityConfigPath()
	if err != nil {
		return "", fmt.Errorf("mcp style antigravity: %w", err)
	}
	if err := registerAntigravity(path); err != nil {
		return "", fmt.Errorf("mcp style antigravity: registering the board's server in %s: %w", path, err)
	}
	return command, nil
}

// registerAntigravity puts the gate-inbox entry in agy's global MCP config,
// keeping every other server and key. It writes only when the entry differs,
// so a launch with it already in place leaves the file untouched. An empty
// or missing file is a config with no servers yet: agy itself creates it
// empty.
func registerAntigravity(path string) error {
	// A dotfiles manager may keep the file as a symlink; the rename below
	// would replace the link with a copy, so the write goes to its target.
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	config := map[string]any{}
	mode := os.FileMode(0o644)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if info, statErr := os.Stat(path); statErr == nil {
			mode = info.Mode().Perm()
		}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &config); err != nil {
				// The operator's file is not ours to clobber over a
				// syntax error; refusing names it.
				return fmt.Errorf("not valid JSON: %w", err)
			}
		}
	case os.IsNotExist(err):
	default:
		return err
	}
	servers, _ := config["mcpServers"].(map[string]any)
	if servers == nil {
		if _, present := config["mcpServers"]; present {
			return fmt.Errorf("mcpServers is not an object")
		}
		servers = map[string]any{}
	}
	want := antigravityEntry()
	if sameJSON(servers[ServerName], want) {
		return nil
	}
	servers[ServerName] = want
	config["mcpServers"] = servers
	// Unescaped, so the entry's && reads as itself to whoever opens the
	// file; agy's own writer does the same.
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(config); err != nil {
		return err
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Renamed into place, so an agy reading the file never sees half of it.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mcp_config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// sameJSON reports whether a and b encode to the same JSON, which compares
// a decoded entry with a freshly built one regardless of their Go types.
func sameJSON(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}
