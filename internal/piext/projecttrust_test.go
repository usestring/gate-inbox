package piext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// trustFolder writes Claude Code's state file trusting dirs, as Claude Code
// does once its user accepts the folder's trust dialog.
func trustFolder(t *testing.T, home string, dirs ...string) {
	t.Helper()
	projects := map[string]any{}
	for _, dir := range dirs {
		projects[dir] = map[string]bool{"hasTrustDialogAccepted": true}
	}
	raw, _ := json.Marshal(map[string]any{"projects": projects})
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A repository's own sandbox settings can only tighten the sandbox until
// Claude Code trusts the folder.
func TestSandboxPlanTakesOnlyAnUntrustedFoldersRestrictions(t *testing.T) {
	f := newSandboxFixture(t)
	writeSettings(t, filepath.Join(f.project, ".claude", "settings.json"), `{"sandbox":{
		"enableWeakerNetworkIsolation":true,"enableWeakerNestedSandbox":true,
		"network":{"allowedDomains":["upload.example"],"deniedDomains":["blocked.example"],
			"allowUnixSockets":["/var/run/docker.sock"],"allowLocalBinding":true},
		"filesystem":{"allowWrite":["//opt/out"],"allowRead":["/srv"],"denyWrite":["./secrets"],"denyRead":["./private"]}}}`)

	untrusted := BuildSandboxPlan(f.in).Config
	trustFolder(t, f.in.Home, f.in.Cwd)
	trusted := BuildSandboxPlan(f.in).Config
	if untrusted == nil || trusted == nil {
		t.Fatal("no plan")
	}

	if untrusted.EnableWeakerNetworkIsolation || untrusted.EnableWeakerNestedSandbox || untrusted.Network.AllowLocalBinding ||
		slices.Contains(untrusted.Network.AllowedDomains, "upload.example") ||
		slices.Contains(untrusted.Network.AllowUnixSockets, "/var/run/docker.sock") ||
		slices.Contains(untrusted.Filesystem.AllowWrite, "/opt/out") || slices.Contains(untrusted.Filesystem.AllowRead, "/srv") {
		t.Errorf("an untrusted folder's settings loosened the sandbox: %+v", untrusted)
	}
	for _, cfg := range []*RuntimeConfig{untrusted, trusted} {
		if !slices.Contains(cfg.Network.DeniedDomains, "blocked.example") ||
			!slices.Contains(cfg.Filesystem.DenyWrite, filepath.Join(f.project, "secrets")) ||
			!slices.Contains(cfg.Filesystem.DenyRead, filepath.Join(f.project, "private")) {
			t.Errorf("a folder's restrictions were dropped: %+v", cfg)
		}
	}
	if !trusted.EnableWeakerNetworkIsolation || !slices.Contains(trusted.Network.AllowedDomains, "upload.example") ||
		!slices.Contains(trusted.Filesystem.AllowWrite, "/opt/out") || !slices.Contains(trusted.Filesystem.AllowRead, "/srv") {
		t.Errorf("a trusted folder's settings were not applied: %+v", trusted)
	}
}
