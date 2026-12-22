package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func loadText(t *testing.T, text string) Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	return cfg
}

// The trial is off unless enabled, and a slip in its section is clamped
// rather than refused, so the board still reads its config; the section
// reads beside the list form of a Pi operation rule.
func TestPiGateProposalsDefaultOffAndClamp(t *testing.T) {
	off := loadText(t, "")
	want := PiGateProposals{Threshold: 3, Window: Duration{Duration: 7 * 24 * time.Hour}, DailyCap: 5, Model: "openai/gpt-6-luna"}
	if off.PiGateProposals != want {
		t.Errorf("an empty config: %+v, want %+v", off.PiGateProposals, want)
	}

	cfg := loadText(t, `[pi_operation_rules]
linear_issue_create = ['/tools/linear.sh', '/linked/linear.sh']

[pi_gate_proposals]
enabled = true
threshold = 1
window = "48h"
daily_cap = 1000
model = "  anthropic/claude-sonnet-5.5 "
`)
	want = PiGateProposals{Enabled: true, Threshold: 2, Window: Duration{Duration: 48 * time.Hour}, DailyCap: 100, Model: "anthropic/claude-sonnet-5.5"}
	if cfg.PiGateProposals != want {
		t.Errorf("clamped: %+v, want %+v", cfg.PiGateProposals, want)
	}
	if got := cfg.PiOperationRules.LinearIssueCreate; !slices.Equal(got, CommandPaths{"/tools/linear.sh", "/linked/linear.sh"}) {
		t.Errorf("linear_issue_create = %q", got)
	}

	recordOnly := loadText(t, "[pi_gate_proposals]\nenabled = true\ndaily_cap = -1\n")
	if recordOnly.PiGateProposals.DailyCap != -1 {
		t.Errorf("a negative cap, which records and never calls, became %d", recordOnly.PiGateProposals.DailyCap)
	}
}
