package ui

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

// A conflicting ask's review session is told to resolve it, unless the operator turned that off;
// one that merges cleanly is told nothing.
func TestConflictPromptOnlyForConflictingAsks(t *testing.T) {
	off := false
	conflicting := store.ReviewRequest{Conflicting: true, BaseRef: "main"}
	if got := conflictPrompt(config.Reviews{}, conflicting); !strings.Contains(got, "merge the latest main") ||
		!strings.Contains(got, "never force-push") || strings.Contains(got, "{base}") {
		t.Errorf("conflicting prompt = %q", got)
	}
	if got := conflictPrompt(config.Reviews{}, store.ReviewRequest{Conflicting: true}); !strings.Contains(got, "its base branch") {
		t.Errorf("prompt without a base = %q", got)
	}
	if got := conflictPrompt(config.Reviews{ResolveConflicts: &off}, conflicting); got != "" {
		t.Errorf("resolve_conflicts = false still prompts %q", got)
	}
	if got := conflictPrompt(config.Reviews{}, store.ReviewRequest{BaseRef: "main"}); got != "" {
		t.Errorf("clean ask prompts %q", got)
	}
}

// A session started for a Quick Actions request skips the conflict prelude, so
// asking it to explain a conflicting pull request does not first push a merge.
func TestReviewAskLaunchSkipsTheConflictPrelude(t *testing.T) {
	conflicting := store.ReviewRequest{Conflicting: true, BaseRef: "main"}
	if got := reviewPrompt(config.Reviews{}, conflicting, ""); !strings.Contains(got, "merge the latest main") {
		t.Errorf("plain review prompt = %q, want the conflict prelude", got)
	}
	got := reviewPrompt(config.Reviews{}, conflicting, "Explain it. Change nothing.")
	if strings.Contains(got, "merge the latest main") || !strings.HasSuffix(got, "Once the brief is recorded: Explain it. Change nothing.") {
		t.Errorf("ask prompt = %q, want the request without the conflict prelude", got)
	}
}
