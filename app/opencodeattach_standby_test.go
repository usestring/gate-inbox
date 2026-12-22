package app

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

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
