package config

import "testing"

// A pinned Tool is the whole list when Tools is unset; Tools wins when the
// operator names a cascade.
func TestReviewToolList(t *testing.T) {
	pinned := Reviews{Tool: "opencode"}
	if got := pinned.ToolList(); len(got) != 1 || got[0] != "opencode" {
		t.Fatalf("ToolList with Tool = %v, want [opencode]", got)
	}
	cascade := Reviews{Tool: "opencode", Tools: []string{"claude", "codex"}}
	if got := cascade.ToolList(); len(got) != 2 || got[0] != "claude" || got[1] != "codex" {
		t.Fatalf("ToolList with Tools = %v, want [claude codex]", got)
	}
	if got := (Reviews{}).ToolList(); got != nil {
		t.Fatalf("ToolList with nothing set = %v, want nil", got)
	}
}

func TestReviewModelFor(t *testing.T) {
	reviews := Reviews{Model: "shared-model", Models: map[string]string{"opencode": "opencode-go/deepseek-v4.1-flash"}}
	if got := reviews.ModelFor("opencode"); got != "opencode-go/deepseek-v4.1-flash" {
		t.Errorf("ModelFor(opencode) = %q", got)
	}
	if got := reviews.ModelFor("claude"); got != "shared-model" {
		t.Errorf("ModelFor(claude) = %q, want the shared model", got)
	}
	if got := (Reviews{}).ModelFor("opencode"); got != "" {
		t.Errorf("ModelFor with nothing set = %q, want the CLI default", got)
	}
}
