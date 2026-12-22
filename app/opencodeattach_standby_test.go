package app

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// Every part of a profile a standby is wired from changes its
// fingerprint; another profile's edit does not.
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
	want := standbyFingerprint(base(), "acme")
	if want == "" || standbyFingerprint(base(), "acme") != want {
		t.Fatal("fingerprint is empty or not stable")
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
		if standbyFingerprint(cfg, "acme") == want {
			t.Errorf("editing %s left the fingerprint unchanged", name)
		}
	}
	cfg := base()
	cfg.Providers["other"] = config.Provider{BaseURL: "https://changed.example"}
	if standbyFingerprint(cfg, "acme") != want {
		t.Error("editing another profile changed this one's fingerprint")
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
