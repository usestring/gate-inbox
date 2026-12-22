package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

func TestCountToolsRecordsEachResultUnderItsTool(t *testing.T) {
	dir := tmuxtest.ScratchDir(t)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	text := strings.Repeat("x", 230)
	handler := countTools(dir)(func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	})
	args, _ := json.Marshal(map[string]string{"session_id": "target01"})
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "read_session", Arguments: args}}
	ctx := extension.ContextWithCaller(context.Background(), "caller01")
	if _, err := handler(ctx, "tools/call", req); err != nil {
		t.Fatal(err)
	}
	tokentelemetry.ForDir(dir).Flush(5 * time.Second)
	days, err := st.TokenDays(time.Now().Add(-time.Hour))
	if err != nil || len(days) != 1 {
		t.Fatalf("days = %+v, %v", days, err)
	}
	if d := days[0]; d.Feature != tokentelemetry.FeatureMCP || d.Detail != "read_session" || d.Chars != 230 || d.Tokens != 100 {
		t.Fatalf("day = %+v", d)
	}
}
