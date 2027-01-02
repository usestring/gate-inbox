package config

import (
	"os"
	"path/filepath"
	"testing"
)

// PR feedback and the finish check's closeout ship on, and a file that sets
// either false keeps it off. The review batch a mixed triage keeps is two
// unless set; a reviews-only triage keeps ten.
func TestShippedDefaultsYieldToTheFile(t *testing.T) {
	for _, tt := range []struct {
		name     string
		raw      string
		feedback bool
		closeout bool
		batch    int
	}{
		{name: "first run", feedback: true, closeout: true, batch: DefaultReviewBatch},
		{name: "older config", raw: "poll_interval = \"5s\"\n", feedback: true, closeout: true, batch: DefaultReviewBatch},
		{name: "set off", raw: "[work]\npr_feedback = false\n[finish_check]\ncloseout = false\n[integrations.reviews]\nlook_ahead = 5\n", batch: 5},
		{name: "set on", raw: "[work]\npr_feedback = true\n[finish_check]\ncloseout = true\n[integrations.reviews]\nbatch = 7\n", feedback: true, closeout: true, batch: 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.raw != "" {
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tt.raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			if got := cfg.Work.FeedsBackPRs(); got != tt.feedback {
				t.Errorf("FeedsBackPRs() = %t, want %t", got, tt.feedback)
			}
			if got := cfg.FinishCheck.ClosesOut(); got != tt.closeout {
				t.Errorf("ClosesOut() = %t, want %t", got, tt.closeout)
			}
			if got := cfg.Integrations.Reviews.BatchSize(false); got != tt.batch {
				t.Errorf("BatchSize(false) = %d, want %d", got, tt.batch)
			}
		})
	}
	if DefaultReviewBatch != 2 || DefaultReviewBatchReviewsOnly != 10 {
		t.Errorf("review batches = %d and %d, want 2 and 10", DefaultReviewBatch, DefaultReviewBatchReviewsOnly)
	}
	cfg, _, err := Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Work.FeedsBackPRs() {
		t.Error("the layered config with no overrides leaves PR feedback off")
	}
	cfg, _, err = Resolve(Overrides{"work.pr_feedback": false})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Work.FeedsBackPRs() {
		t.Error("a stored false did not turn PR feedback off")
	}
}
