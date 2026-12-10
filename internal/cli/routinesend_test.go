package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestCodexOnlyApprovesRoutineMessagesToFamily(t *testing.T) {
	const thread = "124d40b2-a298-44f0-a064-66d9d1932c85"
	const parent = "fixture-parent"
	dir, st := heldFixture(t, parent, "codex")
	for _, session := range []store.Session{
		{ID: "child", Name: "Child", Tool: "claude", Status: status.Working, ParentID: parent, SpawnedBy: parent},
		{ID: "detached", Name: "Detached", Tool: "codex", Status: status.Working, SpawnedBy: parent},
		{ID: "other", Name: "Other", Tool: "claude", Status: status.Working},
	} {
		if err := st.CreateSession(session); err != nil {
			t.Fatal(err)
		}
	}
	if err := hooks.NewManager(dir).SyncCodex([]hooks.CodexRow{{ID: parent, Thread: thread}}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, target, mode, tool, thread string
		extra                            map[string]any
		want                             bool
	}{
		{name: "plain", target: "child", want: true},
		{name: "linked reply", target: "child", extra: map[string]any{"in_reply_to_message_id": 1}, want: true},
		{name: "outside tree", target: "other"},
		{name: "detached", target: "detached"},
		{name: "unknown thread", target: "child", thread: "224d40b2-a298-44f0-a064-66d9d1932c85"},
		{name: "other tool", target: "child", tool: "mcp__other__send_session"},
		{name: "interrupt", target: "child", extra: map[string]any{"interrupt": true}},
		{name: "relay", target: "child", extra: map[string]any{"relay_question": "Approve?"}},
		{name: "file", target: "child", extra: map[string]any{"message_file": "/tmp/message.txt"}},
		{name: "new option", target: "child", extra: map[string]any{"some_new_option": true}},
		{name: "plan mode", target: "child", mode: "plan"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := map[string]any{"session_id": tt.target, "message": "A routine message"}
			for k, v := range tt.extra {
				input[k] = v
			}
			payload := map[string]any{"session_id": thread, "tool_name": hooks.CodexSendSessionTool, "permission_mode": "default", "tool_input": input}
			for key, value := range map[string]string{"session_id": tt.thread, "tool_name": tt.tool, "permission_mode": tt.mode} {
				if value != "" {
					payload[key] = value
				}
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := RunHook(bytes.NewReader(raw), &out, []string{"codex", "PermissionRequest"}, "unrelated-pane", dir); err != nil {
				t.Fatal(err)
			}
			if tt.want && out.String() != allowRoutineSend+"\n" || !tt.want && out.Len() != 0 {
				t.Fatalf("approval output = %q, want allow %v", out.String(), tt.want)
			}
		})
	}
}
