package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

type holdingGate struct{}

func (holdingGate) Descriptor() extension.Descriptor { return extension.Descriptor{ID: "holding"} }
func (holdingGate) Configure(extension.Config) error { return nil }
func (holdingGate) GateTurn(context.Context, extension.Turn) (extension.TurnVerdict, error) {
	return extension.TurnVerdict{Hold: true, Requeue: true, Reason: "moving this session first"}, nil
}

func holdEveryTurn(t *testing.T) {
	t.Helper()
	reg, err := extension.NewRegistry([]extension.Extension{holdingGate{}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := reg.SessionHooks(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessionhooks.Use(func() (*extension.SessionHooks, error) { return h, nil }))
}

func heldFixture(t *testing.T, id, tool string) (dir string, st *store.Store) {
	t.Helper()
	dir = t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.CreateSession(store.Session{ID: id, Name: id, Tool: tool, Cwd: dir, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	holdEveryTurn(t)
	return dir, st
}

func requeued(t *testing.T, st *store.Store, id string) []store.InboxMessage {
	t.Helper()
	pending := true
	msgs, err := st.Inbox(id, store.InboxFilter{SenderID: store.RelayedHumanSenderID, Pending: &pending, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// A prompt a turn gate blocks runs no turn and fires no Stop, so the
// working line UserPromptSubmit wrote would stand until someone looked, and
// the board types queued messages only into a resting session: the prompt
// the gate queued sat for minutes. The hook leaves the row idle after the
// working line, which is what lets the requeued prompt go straight in.
func TestPromptSubmitHeldByATurnGateLeavesTheRowIdle(t *testing.T) {
	const id = "a1b2c3d4"
	dir, st := heldFixture(t, id, "claude")
	m := hooks.NewManager(dir)
	statusFile := m.StatusFile(id)
	if err := os.MkdirAll(filepath.Dir(statusFile), 0o755); err != nil {
		t.Fatal(err)
	}
	// What the hook's shell wrote just before running the hook.
	if err := os.WriteFile(statusFile, []byte("finished Stop\nworking UserPromptSubmit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envname.StatusFile, statusFile)
	payload, _ := json.Marshal(map[string]string{"prompt": "run the tests again", "hook_event_name": "UserPromptSubmit"})
	var out bytes.Buffer
	if err := RunHookContext(t.Context(), bytes.NewReader(payload), &out, []string{"prompt-submit"}, id, dir); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"decision":"block"`)) {
		t.Fatalf("hook output %q, want a block", out.String())
	}
	ev, ok := m.ReadEvent(id)
	if !ok || ev.State != status.Idle || ev.Name != hooks.HeldPromptEvent {
		t.Fatalf("newest event %+v, want idle %s", ev, hooks.HeldPromptEvent)
	}
	events, _, _ := m.Events(id, 0)
	if hooks.RanTurn(events[1:]) {
		t.Fatalf("events %+v read as a turn that ran", events)
	}
	if q := requeued(t, st, id); len(q) != 1 || q[0].Body != "run the tests again" {
		t.Fatalf("queued %+v, want the blocked prompt", q)
	}
}

// Codex runs the same gate from its own UserPromptSubmit hook, after
// DispatchCodex logged the prompt's working line in the same process.
func TestCodexPromptHeldByATurnGateLeavesTheRowIdle(t *testing.T) {
	const id = "e5f6a7b8"
	const thread = "124d40b2-a298-44f0-a064-66d9d1932c85"
	dir, st := heldFixture(t, id, "codex")
	threads := filepath.Join(dir, "hooks", "codex", "threads")
	if err := os.MkdirAll(threads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(threads, thread), []byte(id+" launched\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(hooks.CodexPayload{Thread: thread, Prompt: "run the tests again"})
	var out bytes.Buffer
	if err := RunHookContext(t.Context(), bytes.NewReader(payload), &out, []string{"codex", "UserPromptSubmit"}, "", dir); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"decision":"block"`)) {
		t.Fatalf("hook output %q, want a block", out.String())
	}
	m := hooks.NewManager(dir)
	events, _, _ := m.Events(id, 0)
	if len(events) != 2 || events[0].State != status.Working || events[1] != (hooks.Event{State: status.Idle, Name: hooks.HeldPromptEvent}) {
		t.Fatalf("events %+v, want working then idle %s", events, hooks.HeldPromptEvent)
	}
	if q := requeued(t, st, id); len(q) != 1 {
		t.Fatalf("queued %+v, want the blocked prompt", q)
	}
}
