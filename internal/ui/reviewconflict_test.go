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
