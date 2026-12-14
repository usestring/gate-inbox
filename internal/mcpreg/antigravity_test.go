package mcpreg

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// useAntigravityConfig points the style at a config file under a temp dir.
func useAntigravityConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config", "mcp_config.json")
	previous := antigravityConfigPath
	antigravityConfigPath = func() (string, error) { return path, nil }
	t.Cleanup(func() { antigravityConfigPath = previous })
	return path
}

func readAntigravityConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, data)
	}
	return config
}

func TestAntigravityResolvesToItsOwnStyle(t *testing.T) {
	if got := Style("antigravity", ""); got != "antigravity" {
		t.Fatalf("Style(antigravity) = %q", got)
	}
	if got := Style("my-agy", "antigravity"); got != "antigravity" {
		t.Fatalf("Style(my-agy, antigravity) = %q", got)
	}
	if !KnownSteering("antigravity") {
		t.Fatal("the mcp verb would refuse --steering antigravity")
	}
}

// A preview composes the same environment and writes nothing, the global
// config included.
func TestAntigravityPreviewWritesNothing(t *testing.T) {
	path := useAntigravityConfig(t)
	env := map[string]string{hooks.EnvSessionID: "s1"}
	command, err := PreviewProfile("antigravity", "/opt/bin/gate-inbox", t.TempDir(), "agy", env, "", ProfileCore, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if command != "agy" {
		t.Fatalf("command = %q, want it untouched", command)
	}
	if env[antigravitySessionEnv] != "s1" || env[antigravityFlagsEnv] != "--profile core --steering antigravity" ||
		env[hooks.EnvExecutable] != "/opt/bin/gate-inbox" {
		t.Fatalf("env = %v", env)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("preview touched %s: %v", path, err)
	}
}

func TestAntigravityApplyRegistersTheGuardedEntry(t *testing.T) {
	path := useAntigravityConfig(t)
	env := map[string]string{hooks.EnvSessionID: "s1", hooks.EnvExecutable: "/launch/gate-inbox"}
	command, err := Apply("antigravity", "/opt/bin/gate-inbox", t.TempDir(), "agy --model x", env, "")
	if err != nil {
		t.Fatal(err)
	}
	if command != "agy --model x" {
		t.Fatalf("command = %q", command)
	}
	// The launch's own binary wins: it is what the entry runs.
	if env[hooks.EnvExecutable] != "/launch/gate-inbox" || env[antigravityFlagsEnv] != "--steering antigravity" {
		t.Fatalf("env = %v", env)
	}
	server := readAntigravityConfig(t, path)["mcpServers"].(map[string]any)[ServerName].(map[string]any)
	if server["command"] != "/bin/sh" || server["disabled"] != false {
		t.Fatalf("entry = %v", server)
	}
	args := server["args"].([]any)
	if len(args) != 2 || args[0] != "-c" || args[1] != antigravityServerScript {
		t.Fatalf("args = %v", args)
	}
	// Nothing build- or board-specific lands in the shared file, and the
	// shell line reads as written.
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `] && [`) {
		t.Fatalf("entry is escaped:\n%s", data)
	}
	for _, leak := range []string{"/opt/bin", "/launch/", "s1"} {
		if strings.Contains(string(data), leak) {
			t.Fatalf("global config carries %q:\n%s", leak, data)
		}
	}
}

// agy creates the file empty; the operator's other servers and keys stay.
func TestAntigravityApplyKeepsTheOperatorsConfig(t *testing.T) {
	path := useAntigravityConfig(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, ""); err != nil {
		t.Fatalf("empty file: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want the file's own 0600 kept", info.Mode().Perm())
	}
	own := `{"mcpServers":{"fs":{"command":"npx","args":["fs"]}},"other":1}`
	if err := os.WriteFile(path, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, ""); err != nil {
		t.Fatal(err)
	}
	config := readAntigravityConfig(t, path)
	servers := config["mcpServers"].(map[string]any)
	if servers["fs"] == nil || servers[ServerName] == nil || config["other"] != float64(1) {
		t.Fatalf("config = %v", config)
	}
}

// A symlinked config stays a symlink, with the entry in its target.
func TestAntigravityApplyWritesThroughASymlink(t *testing.T) {
	path := useAntigravityConfig(t)
	target := filepath.Join(t.TempDir(), "dotfiles-mcp.json")
	if err := os.WriteFile(target, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, ""); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", info, err)
	}
	if readAntigravityConfig(t, target)["mcpServers"].(map[string]any)[ServerName] == nil {
		t.Fatal("entry did not reach the link's target")
	}
}

// A launch with the entry already in place leaves the file alone.
func TestAntigravityApplyIsIdempotent(t *testing.T) {
	path := useAntigravityConfig(t)
	if _, err := Apply("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, ""); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyProfile("antigravity", "/other/build", t.TempDir(), "agy", map[string]string{}, "", ProfileCore, "", false, false); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	if string(before) != string(after) || !info.ModTime().Equal(old) {
		t.Fatal("a second launch, from another build and profile, rewrote the global config")
	}
}

func TestAntigravityApplyRefusesAConfigItCannotRead(t *testing.T) {
	path := useAntigravityConfig(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"mcpServers":`, `{"mcpServers":[]}`} {
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Apply("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, ""); err == nil {
			t.Fatalf("%s: accepted", bad)
		}
		if data, _ := os.ReadFile(path); string(data) != bad {
			t.Fatalf("%s: file rewritten to %s", bad, data)
		}
	}
}

// agy turns its prompts off with its own flag, so the launch never asks this
// style for skip; asking is refused like every style without a config that
// can do it.
func TestAntigravitySkipRidesTheFlagNotTheConfig(t *testing.T) {
	useAntigravityConfig(t)
	if _, err := ApplyProfile("antigravity", "/g", t.TempDir(), "agy --dangerously-skip-permissions", map[string]string{}, "", "", "", false, false); err != nil {
		t.Fatalf("a flag-skipped launch was refused: %v", err)
	}
	if _, err := ApplyProfile("antigravity", "/g", t.TempDir(), "agy", map[string]string{}, "", "", "", true, false); err == nil {
		t.Fatal("config-borne skip accepted for a style that has none")
	}
}

// The entry runs the board's server only for the session an antigravity
// launch was made for. A plain agy, or one started from another board
// session's shell, gets an entry that exits at once.
func TestAntigravityEntryServesOnlyItsOwnLaunch(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "ran")
	bin := filepath.Join(dir, "gate-inbox")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s|' \"$@\" > "+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	launched := map[string]string{hooks.EnvSessionID: "s1", hooks.EnvExecutable: bin}
	if _, err := PreviewProfile("antigravity", bin, dir, "agy", launched, "", ProfileCore, "", false, false); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"plain agy", map[string]string{}, ""},
		{"agy in a claude session's shell", map[string]string{hooks.EnvSessionID: "s2", hooks.EnvExecutable: bin}, ""},
		{"agy under another session's marker", map[string]string{hooks.EnvSessionID: "s2", hooks.EnvExecutable: bin, antigravitySessionEnv: "s1"}, ""},
		{"no binary", map[string]string{hooks.EnvSessionID: "s1", antigravitySessionEnv: "s1"}, ""},
		{"its own launch", launched, "mcp|--profile|core|--steering|antigravity|"},
	}
	for _, c := range cases {
		os.Remove(out)
		cmd := exec.Command("/bin/sh", "-c", antigravityServerScript)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		for key, value := range c.env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want {
			t.Errorf("%s: ran %q, want %q", c.name, got, c.want)
		}
	}
}

// agy has no per-session instruction file, so its delegation steering and
// Rule 2 ride the server's block; naming rides the first prompt instead.
func TestServerSteeringCarriesAntigravityDelegation(t *testing.T) {
	for _, ask := range []bool{true, false} {
		steering, ok := ServerSteering("antigravity", ask)
		if !ok {
			t.Fatal("antigravity has no server steering")
		}
		assertSteers(t, "antigravity", steering, builtinDelegation["antigravity"])
		if !strings.Contains(steering, parentSteeringHeading) || !strings.Contains(steering, ChildReportNote) {
			t.Fatalf("server steering lacks Rule 2 or the report note:\n%s", steering)
		}
		if strings.Contains(steering, "# Session naming") {
			t.Fatalf("server steering asks for a name the first prompt already asks for:\n%s", steering)
		}
	}
	if !LaunchCarriesDelegation("antigravity") {
		t.Fatal("the server block would state the delegation rule twice")
	}
}
