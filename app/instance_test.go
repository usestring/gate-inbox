package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/usestring/gate-inbox/internal/config"

	"github.com/usestring/gate-inbox/internal/store"
)

func TestPrepareInstanceCopiesConfigWithItsOwnTmux(t *testing.T) {
	main := t.TempDir()
	source := `"tmux_socket" = "main"
adopt_sockets = [
  "other",
  "another",
]
poll_interval = "250ms"

[tools.demo]
command = "demo"

[integrations.reviews]
tool = "opencode"

[extensions.demo]
tmux_socket = "extension-value"
`
	if err := os.WriteFile(filepath.Join(main, "config.toml"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := prepareInstance(main, "review")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TmuxSocket != "gi-review" || len(cfg.AdoptSockets) != 0 {
		t.Fatalf("instance socket = %q, adopted = %v", cfg.TmuxSocket, cfg.AdoptSockets)
	}
	if cfg.PollInterval.Duration != 250*time.Millisecond || cfg.Tools["demo"].Command != "demo" {
		t.Errorf("copied preferences differ from the main config")
	}
	var document struct {
		Integrations map[string]map[string]string
		Extensions   map[string]map[string]string
	}
	if _, err := toml.DecodeFile(filepath.Join(dir, "config.toml"), &document); err != nil {
		t.Fatal(err)
	}
	if reviews := document.Integrations["reviews"]; reviews["tool"] != "opencode" {
		t.Errorf("instance integration settings = %v", reviews)
	}
	// Only the top-level socket is the instance's own; a key of the same
	// name in a section is copied as it is.
	if demo := document.Extensions["demo"]; demo["tmux_socket"] != "extension-value" {
		t.Errorf("instance extension settings = %v", demo)
	}
}

func TestPrepareInstanceCopiesPreferencesButNotSessionKeys(t *testing.T) {
	main := t.TempDir()
	st, err := store.Open(filepath.Join(main, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	preferences := map[string]string{
		"experimental_review_queue": "on",
		"theme":                     "classic",
		"theme:device":              "classic",
		"layout:device":             "mobile",
	}
	runtime := map[string]string{
		"migration_link/ses_old":      "https://example.test/pr/1",
		store.PollerHeartbeatKey:      "1234",
		store.SizingHoldsSetting:      `{"session":true}`,
		"pane_size":                   "80x24",
		"parked_sessions":             `["session"]`,
		"outside_panes_decided":       `["pane"]`,
		"pi_operation_rule.read_only": "1",
	}
	for _, values := range []map[string]string{preferences, runtime} {
		for key, value := range values {
			if err := st.SetSetting(key, value); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Both first launches must be able to read the entire published copy.
	for range 2 {
		t.Run("first launch", func(t *testing.T) {
			t.Parallel()
			dir, err := prepareInstance(main, "review")
			if err != nil {
				t.Fatal(err)
			}
			instance, err := store.OpenReadOnly(filepath.Join(dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer instance.Close()
			for key, want := range preferences {
				if got, err := instance.Setting(key); err != nil || got != want {
					t.Errorf("instance %s = %q, %v, want %q", key, got, err, want)
				}
			}
			for key := range runtime {
				if got, err := instance.Setting(key); err != nil || got != "" {
					t.Errorf("instance copied runtime setting %s = %q, %v", key, got, err)
				}
			}
		})
	}
}

func TestCopyInstanceSettingsRetriesAfterFailedPublish(t *testing.T) {
	main, dir := t.TempDir(), t.TempDir()
	st, err := store.Open(filepath.Join(main, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting("theme", "classic"); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(dir, "state.db")
	if err := os.Symlink(filepath.Join(dir, "missing", "state.db"), statePath); err != nil {
		t.Fatal(err)
	}
	if err := copyInstanceSettings(main, dir); !os.IsNotExist(err) {
		t.Fatalf("publishing over an unreadable destination returned %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("failed publish left temporary files: %v, %v", entries, err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := copyInstanceSettings(main, dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("state.db permissions = %04o, want 0600", got)
	}
	if err := st.SetSetting("theme", "changed"); err != nil {
		t.Fatal(err)
	}
	if err := copyInstanceSettings(main, dir); err != nil {
		t.Fatal(err)
	}
	instance, err := store.OpenReadOnly(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	if got, err := instance.Setting("theme"); err != nil || got != "classic" {
		t.Errorf("instance theme = %q, %v, want classic", got, err)
	}
}

func TestPrepareInstanceCopiesFilesPrivately(t *testing.T) {
	main := t.TempDir()
	for _, name := range []string{"keys.toml", "snippets.json", "launch_snippets.json"} {
		if err := os.WriteFile(filepath.Join(main, name), []byte("source value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := prepareInstance(main, "review")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.toml", "keys.toml", "snippets.json", "launch_snippets.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s permissions = %04o, want 0600", name, got)
		}
	}
	path := filepath.Join(dir, "keys.toml")
	// Model another first launch winning the race to publish this file.
	if err := writeInstanceFile(path, []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "source value" {
		t.Errorf("keys.toml = %q, %v, want source value", body, err)
	}
}

func TestInstanceTmuxDirScopesEqualNamesToTheirHomes(t *testing.T) {
	main := t.TempDir()
	socketDir := func(main string) string {
		t.Helper()
		home, err := prepareInstance(main, "review")
		if err != nil {
			t.Fatal(err)
		}
		dir, err := instanceTmuxDir(home)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(dir) })
		return dir
	}
	first, second := socketDir(main), socketDir(t.TempDir())
	if first == second {
		t.Fatalf("different homes share the tmux directory %q", first)
	}
	alias := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(main, alias); err != nil {
		t.Fatal(err)
	}
	if got := socketDir(alias); got != first {
		t.Errorf("alias for the same home uses %q, want %q", got, first)
	}
}

func TestPrepareInstanceLeavesAnEditedConfigAlone(t *testing.T) {
	main := t.TempDir()
	if err := os.WriteFile(filepath.Join(main, "config.toml"), []byte("poll_interval = \"250ms\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := prepareInstance(main, "review")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("# edited in the instance\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareInstance(main, "review"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "# edited in the instance\n" {
		t.Fatalf("prepareInstance overwrote the instance config: %q", raw)
	}
}

func TestInstanceFlag(t *testing.T) {
	for _, tc := range []struct {
		args []string
		name string
		ok   bool
	}{
		{args: nil},
		{args: []string{"help"}},
		{args: []string{"--instance", "review"}, name: "review", ok: true},
		{args: []string{"--instance=review"}, name: "review", ok: true},
	} {
		name, ok, err := instanceFlag(tc.args)
		if err != nil || name != tc.name || ok != tc.ok {
			t.Errorf("instanceFlag(%v) = %q %v %v, want %q %v", tc.args, name, ok, err, tc.name, tc.ok)
		}
	}
	for _, args := range [][]string{
		{"--instance"},
		{"--instance="},
		{"--instance", "Review"},
		{"--instance", "../review"},
		{"--instance", "review", "extra"},
	} {
		if _, ok, err := instanceFlag(args); !ok || err == nil {
			t.Errorf("instanceFlag(%v) should fail with ok true, got %v %v", args, ok, err)
		}
	}
}
