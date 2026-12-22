package mcpserver

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

// ledgerDrain is how long a server that is shutting down waits for its
// queued ledger rows to be written.
const ledgerDrain = 2 * time.Second

// closeLedger stops the token ledger writer countTools started for
// configDir, once the server takes no more calls: the write is queued off
// the call's goroutine, so without it the last calls' rows land after the
// server has returned, or are lost when the process exits.
func closeLedger(configDir string) {
	tokentelemetry.CloseDir(configDir, ledgerDrain)
}

// countTools puts every tool result's text in the token ledger, under the
// tool's name. The caller is the session that reads it; the session_id the
// call named, if any, is whose text it is (a read_session screen, a wait's
// digest). The write is queued off this goroutine, so a result is never
// held for it.
func countTools(configDir string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			params, isCall := req.GetParams().(*mcp.CallToolParamsRaw)
			called, _ := result.(*mcp.CallToolResult)
			if !isCall || called == nil {
				return result, err
			}
			text := toolResultText(called)
			if text == "" {
				return result, err
			}
			var target struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params.Arguments, &target)
			tokentelemetry.ForDir(configDir).Record(tokentelemetry.Event(tokentelemetry.FeatureMCP, params.Name,
				target.SessionID, callerOf(ctx), tokentelemetry.ToolResult, text))
			return result, err
		}
	}
}

// toolResultText is the text content the model is shown. Structured content
// rides beside it for clients that read it, and is not counted twice.
func toolResultText(result *mcp.CallToolResult) string {
	var text string
	for _, content := range result.Content {
		if t, ok := content.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	return text
}
