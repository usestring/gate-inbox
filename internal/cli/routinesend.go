package cli

import (
	"bytes"
	"encoding/json"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

const allowRoutineSend = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`

func routineSendApproval(configDir string, manager *hooks.Manager, raw []byte) string {
	var request struct {
		Thread string          `json:"session_id"`
		Mode   string          `json:"permission_mode"`
		Tool   string          `json:"tool_name"`
		Input  json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal(raw, &request) != nil || request.Tool != hooks.CodexSendSessionTool ||
		(request.Mode != "default" && request.Mode != "acceptEdits") {
		return ""
	}
	var input struct {
		SessionID     string `json:"session_id"`
		Message       string `json:"message"`
		MessageFile   string `json:"message_file"`
		Subject       string `json:"subject"`
		Interrupt     bool   `json:"interrupt"`
		RelayQuestion string `json:"relay_question"`
		ReplyTo       *int64 `json:"in_reply_to_message_id"`
	}
	// New send options keep their ordinary approval flow until this hook
	// deliberately opts them in. In particular, reading a file, interrupting
	// a running turn and relaying user approval are distinct actions.
	decoder := json.NewDecoder(bytes.NewReader(request.Input))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || input.Interrupt || input.RelayQuestion != "" || input.MessageFile != "" {
		return ""
	}
	caller, _, known := manager.CodexThreadRow(request.Thread)
	if !known {
		return ""
	}
	sessions := sessioncmd.NewSessions(configDir, sessioncmd.MCPVocabulary())
	if !sessions.RoutineFamilySend(caller, request.Thread, input.SessionID, input.Message, input.Subject) {
		return ""
	}
	return allowRoutineSend
}
