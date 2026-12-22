package app

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/opencode"
)

// Every part of a profile a standby is wired from, and its key, changes
// its fingerprint; another profile's edit does not, and the key never
// appears in it.
func TestStandbyFingerprint(t *testing.T) {
	base := func() config.Config {
		return config.Config{
			Providers: map[string]config.Provider{
				"acme":  {BaseURL: "https://a.example", Models: []string{"m"}, Headers: map[string]string{"X": "1"}},
				"other": {BaseURL: "https://o.example"},
			},
			Tools: map[string]config.Tool{"opencode": {Command: "opencode"}},
		}
	}
	want := standbyFingerprint(base(), "acme", "key-1")
	if want == "" || standbyFingerprint(base(), "acme", "key-1") != want {
		t.Fatal("fingerprint is empty or not stable")
	}
	if standbyFingerprint(base(), "acme", "key-2") == want {
		t.Error("rotating the key left the fingerprint unchanged")
	}
	if strings.Contains(want, "key-1") {
		t.Error("the fingerprint carries the key")
	}
	for name, edit := range map[string]func(*config.Config){
		"base_url": func(c *config.Config) {
			p := c.Providers["acme"]
			p.BaseURL = "https://b.example"
			c.Providers["acme"] = p
		},
		"headers": func(c *config.Config) { c.Providers["acme"].Headers["X"] = "2" },
		"model_prefix": func(c *config.Config) {
			p := c.Providers["acme"]
			p.ModelPrefix = "r/"
			c.Providers["acme"] = p
		},
		"tool command": func(c *config.Config) { c.Tools["opencode"] = config.Tool{Command: "/opt/opencode"} },
	} {
		cfg := base()
		edit(&cfg)
		if standbyFingerprint(cfg, "acme", "key-1") == want {
			t.Errorf("editing %s left the fingerprint unchanged", name)
		}
	}
	cfg := base()
	cfg.Providers["other"] = config.Provider{BaseURL: "https://changed.example"}
	if standbyFingerprint(cfg, "acme", "key-1") != want {
		t.Error("editing another profile changed this one's fingerprint")
	}
}

// The warmer keeps only a standby it started itself, on the provider it
// warms for: one an earlier board run left is retired, since its key may
// have been rotated since.
func TestOwnStandby(t *testing.T) {
	state := opencode.StandbyState{PID: 10, Supervisor: 7, Provider: "acme"}
	for _, tc := range []struct {
		name     string
		provider string
		warming  int
		want     bool
	}{
		{"started by this warmer", "acme", 7, true},
		{"left by an earlier board run", "acme", 0, false},
		{"started by another supervisor", "acme", 8, false},
		{"another provider", "other", 7, false},
		{"no provider warmed", "", 7, false},
	} {
		if got := ownStandby(state, tc.provider, tc.warming); got != tc.want {
			t.Errorf("%s: ownStandby = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStandbyHasModel(t *testing.T) {
	cfg := config.Config{Providers: map[string]config.Provider{
		"fixed":  {Models: []string{"a"}},
		"prefix": {ModelPrefix: "route/", Models: []string{"listed"}},
	}}
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"fixed", "a", true},
		{"fixed", "other", true},
		{"prefix", "listed", true},
		{"prefix", "unlisted", false},
		{"missing", "a", false},
	} {
		if got := standbyHasModel(cfg, tc.provider, tc.model); got != tc.want {
			t.Errorf("standbyHasModel(%q, %q) = %v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
}
