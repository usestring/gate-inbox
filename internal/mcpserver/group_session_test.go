package mcpserver

import (
	"strings"
	"testing"
)

func TestGroupSessionPassesEveryIDAndTheGroup(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, newServer(t.TempDir(), "caller", "test", &fakeTerminalCommands{}, fake))
	result := callTool(t, session, "group_session", map[string]any{
		"session_ids": []string{"a1b2c3d4", "e5f6a7b8"}, "group": "work/payments",
	})
	if result.IsError {
		t.Fatalf("group_session = %s", resultText(result))
	}
	if strings.Join(fake.groupedIDs, ",") != "a1b2c3d4,e5f6a7b8" || fake.groupedTo == nil || *fake.groupedTo != "work/payments" {
		t.Fatalf("engine got ids %v group %v", fake.groupedIDs, fake.groupedTo)
	}
	text := resultText(result)
	for _, id := range []string{"a1b2c3d4", "e5f6a7b8"} {
		if !strings.Contains(text, "moved row-"+id) {
			t.Errorf("text %q does not report %s", text, id)
		}
	}
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok || structured["group"] != "work/payments" || structured["failed"] != float64(0) {
		t.Fatalf("structured = %#v", result.StructuredContent)
	}
}

// An explicit empty group is the root, and is passed on as one rather than
// read as missing.
func TestGroupSessionTakesAnEmptyGroupAsTheRoot(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, newServer(t.TempDir(), "caller", "test", &fakeTerminalCommands{}, fake))
	result := callTool(t, session, "group_session", map[string]any{"session_ids": []string{"a1b2c3d4"}, "group": ""})
	if result.IsError {
		t.Fatalf("group_session to the root = %s", resultText(result))
	}
	if fake.groupedTo == nil || *fake.groupedTo != "" {
		t.Fatalf("engine got group %v, want the root", fake.groupedTo)
	}
}

// Omitting the group is not the root: a caller that forgot it must not
// empty a heading by accident.
func TestGroupSessionRequiresTheGroup(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, newServer(t.TempDir(), "caller", "test", &fakeTerminalCommands{}, fake))
	result := callTool(t, session, "group_session", map[string]any{"session_ids": []string{"a1b2c3d4"}})
	if !result.IsError {
		t.Fatalf("group_session without a group = %s, want an error", resultText(result))
	}
	if fake.groupedTo != nil {
		t.Fatalf("engine was called with group %q", *fake.groupedTo)
	}
}

// One refusal marks the call failed but still reports the session that moved.
func TestGroupSessionReportsAPartialFailure(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, newServer(t.TempDir(), "caller", "test", &fakeTerminalCommands{}, fake))
	result := callTool(t, session, "group_session", map[string]any{
		"session_ids": []string{"a1b2c3d4", "nested01"}, "group": "backend",
	})
	if !result.IsError {
		t.Fatalf("group_session with a refusal = %s, want IsError", resultText(result))
	}
	text := resultText(result)
	if !strings.Contains(text, "moved row-a1b2c3d4") || !strings.Contains(text, "not moved nested01: session nested01 is nested") {
		t.Fatalf("text = %q, want both outcomes", text)
	}
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok || structured["failed"] != float64(1) {
		t.Fatalf("structured = %#v", result.StructuredContent)
	}
}
