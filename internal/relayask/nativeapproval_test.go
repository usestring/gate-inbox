package relayask

import (
	"os"
	"path/filepath"
	"testing"
)

// The recorded Codex screens split three ways: every numbered permission
// prompt is an approval the board opens, only the four-choice one is beyond a
// Codex parent's own question tool, and nothing else is either.
func TestApprovalScreenCoversBothCodexOptionSets(t *testing.T) {
	cases := []struct {
		fixture          string
		choices          int
		approval, native bool
	}{
		{"codex-0.157.0-exec-approval-w100.txt", 3, true, false},
		{"codex-0.157.0-exec-approval-w40.txt", 3, true, false},
		{"codex-0.157.0-patch-approval-w60.txt", 3, true, false},
		{"codex-0.157.0-mcp-tool-approval-w100.txt", 4, true, true},
		{"codex-0.157.0-mcp-tool-approval-w40.txt", 4, true, true},
		{"codex-0.157.0-trust-w100.txt", 0, false, false},
		{"codex-0.157.0-update-prompt-w60.txt", 0, false, false},
		{"codex-0.157.0-elicit-f2-w100.txt", 0, false, false},
		{"codex-0.157.0-ask2-last-first.txt", 0, false, false},
		{"codex-0.162.1-hook-review.txt", 0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "dialog", "testdata", "codex", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			screen, approval := ApprovalScreen("codex", string(raw))
			if approval != tc.approval {
				t.Fatalf("ApprovalScreen = %v, want %v", approval, tc.approval)
			}
			if approval && len(screen.Choices) != tc.choices {
				t.Fatalf("approval has %d choices, want %d", len(screen.Choices), tc.choices)
			}
			if _, native := NativeScreen("codex", string(raw)); native != tc.native {
				t.Fatalf("NativeScreen = %v, want %v", native, tc.native)
			}
			if _, other := ApprovalScreen("claude", string(raw)); other {
				t.Fatal("a non-Codex session read as a Codex approval")
			}
		})
	}
}
