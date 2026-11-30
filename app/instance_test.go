package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

func TestPrepareInstanceCopiesConfigWithItsOwnTmux(t *testing.T) {
	main := t.TempDir()
	source := `tmux_socket = "main"
adopt_sockets = ["other"]
poll_interval = "250ms"

[tools.demo]
command = "demo"

[integrations.reviews]
tool = "opencode"
`
	if err := os.WriteFile(filepath.Join(main, "config.toml"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := prepareInstance(main, "review")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	config := string(raw)
	for _, want := range []string{
		`tmux_socket = "gi-review"`,
		`adopt_sockets = []`,
		`[tools.demo]`,
		`tool = "opencode"`,
	} {
		if !strings.Contains(config, want) {
			t.Errorf("instance config lacks %q:\n%s", want, config)
		}
	}
	for _, unwanted := range []string{`tmux_socket = "main"`, `adopt_sockets = ["other"]`} {
		if strings.Contains(config, unwanted) {
			t.Errorf("instance config kept the main %q:\n%s", unwanted, config)
		}
	}
}

func TestPrepareInstanceCopiesPreferencesButNotSessionKeys(t *testing.T) {
	main := t.TempDir()
	if err := os.WriteFile(filepath.Join(main, "config.toml"), []byte("poll_interval = \"250ms\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(main, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"experimental_review_queue": "on",
		"theme":                     "classic",
		"migration_link/ses_old":    "https://example.test/pr/1",
	} {
		if err := st.SetSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	dir, err := prepareInstance(main, "review")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := store.OpenReadOnly(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	if got, _ := instance.Setting("experimental_review_queue"); got != "on" {
		t.Errorf("instance review flag = %q, want on", got)
	}
	if got, _ := instance.Setting("theme"); got != "classic" {
		t.Errorf("instance theme = %q, want classic", got)
	}
	if got, _ := instance.Setting("migration_link/ses_old"); got != "" {
		t.Errorf("instance copied a session-scoped setting: %q", got)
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
