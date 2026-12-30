package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// create_session promises only the news of a child that [delivery] sends.
func TestCreateSessionDescribesTheRelaysThatAreOn(t *testing.T) {
	const (
		all     = "its questions, rests and finishes are relayed here"
		none    = "its questions, rests and finishes are not relayed here, so check on it"
		dialogs = "its questions are relayed here, its rests and finishes are not"
		rests   = "its rests and finishes are relayed here, its questions are not"
	)
	for _, tc := range []struct{ name, delivery, want string }{
		{"default", "", all},
		{"both off", "child_dialogs = false\nchild_rests = false\n", none},
		{"automatic messages off", "automatic_agent_messages = false\n", none},
		{"rests off", "child_rests = false\n", dialogs},
		{"dialogs off", "child_dialogs = false\n", rests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[delivery]\n"+tc.delivery), 0o600); err != nil {
				t.Fatal(err)
			}
			listed, err := connect(t, dir, "abc123").ListTools(context.Background(), &mcp.ListToolsParams{})
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range listed.Tools {
				if tool.Name == "create_session" {
					if !strings.Contains(tool.Description, tc.want) {
						t.Fatalf("description lacks %q: %s", tc.want, tool.Description)
					}
					return
				}
			}
			t.Fatal("create_session is not served")
		})
	}
}
