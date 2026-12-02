package config

import "testing"

// Claude Code 2.1.326 still draws its startup workspace-trust dialog under
// --dangerously-skip-permissions, so the built-in claude block names the
// choice a skip-permissions session takes on it. Codex is left without one:
// it opens in place, and nothing measured shows its bypass drawing the
// dialog.
func TestSkipPermissionsTrustOptionDefaults(t *testing.T) {
	cfg := loadFile(t, "")
	if got := cfg.Tools["claude"].SkipPermissionsTrustOption; got != "Yes, I trust this folder" {
		t.Fatalf("claude skip_permissions_trust_option = %q", got)
	}
	if got := cfg.Tools["codex"].SkipPermissionsTrustOption; got != "" {
		t.Fatalf("codex skip_permissions_trust_option = %q, want none", got)
	}
}

// An operator can name a different label, or switch the answer off for a
// tool by clearing the skip flag it depends on.
func TestSkipPermissionsTrustOptionFromTheOperatorsFile(t *testing.T) {
	cfg := loadFile(t, "[tools.claude]\nskip_permissions_trust_option = \"Trust\"\n")
	if got := cfg.Tools["claude"].SkipPermissionsTrustOption; got != "Trust" {
		t.Fatalf("operator's skip_permissions_trust_option = %q, want %q", got, "Trust")
	}
}
