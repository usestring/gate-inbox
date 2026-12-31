package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// create_session promises only the news of a child that [delivery] sends.
func TestCreateSessionDescribesTheRelaysThatAreOn(t *testing.T) {
	const (
		all     = "its questions, rests and finishes are relayed here"
		none    = "its questions, rests and finishes are not relayed here, so check on it until its work is done; your user answers its questions on the board, so do not ask them again"
		dialogs = "its questions are relayed here, its rests and finishes are not"
		rests   = "its rests and finishes are relayed here, its questions are not, so check on it; your user answers its questions on the board, so do not ask them again"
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
			for _, profile := range []Profile{ProfileAll, ProfileCore} {
				server := NewProfileServer(dir, "abc123", "test", nil, "", profile)
				listed, err := connectServer(t, server).ListTools(context.Background(), &mcp.ListToolsParams{})
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == "create_session" })
				if i < 0 {
					t.Fatalf("profile %v does not serve create_session", profile)
				}
				if got := listed.Tools[i].Description; !strings.Contains(got, tc.want) {
					t.Errorf("profile %v: description lacks %q: %s", profile, tc.want, got)
				}
			}
		})
	}
}

// answer_session tells a parent to ask its user, unless the board already has.
func TestAnswerSessionLeavesDialogsOnTheBoardWhenRelaysAreOff(t *testing.T) {
	const note = "relay only when they tell you to"
	for _, tc := range []struct {
		name, delivery string
		want           bool
	}{
		{"default", "", false},
		{"dialogs off", "child_dialogs = false\n", true},
		{"automatic messages off", "automatic_agent_messages = false\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[delivery]\n"+tc.delivery), 0o600); err != nil {
				t.Fatal(err)
			}
			listed, err := connectServer(t, NewProfileServer(dir, "abc123", "test", nil, "", ProfileAll)).ListTools(context.Background(), &mcp.ListToolsParams{})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == "answer_session" })
			if i < 0 {
				t.Fatal("answer_session is not served")
			}
			if got := listed.Tools[i].Description; strings.Contains(got, note) != tc.want {
				t.Errorf("description has %q = %v, want %v: %s", note, !tc.want, tc.want, got)
			}
		})
	}
}
