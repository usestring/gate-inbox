package sessioncmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// modelHarness is a harness whose fake-claude tool is read as Claude Code
// (its MCP style) and prints the arguments it was launched with, so a pane
// shows the --model its launch carried. It also has a provider that lists
// its models, as the proxy's non-Claude profiles do, and one that lists none.
func modelHarness(t *testing.T) *sessionHarness {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\"\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return newSessionHarnessWithConfig(t, sessionConfig+fmt.Sprintf(`
[tools.fake-claude]
command = %q
mcp = "claude"
model_flag = "--model"
revive_command = "%s resumed"
default_model = "opus"
default_status = "idle"
activity_cutoff = "(?m)^\u276f"

[providers.listed]
wire = "anthropic"
base_url = "https://listed.invalid"
models = ["glm-5.3", "kimi-k3"]

[providers.open]
wire = "anthropic"
base_url = "https://open.invalid"
`, bin, bin))
}

func modelOf(t *testing.T, h *sessionHarness, id string) string {
	t.Helper()
	row, err := h.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return row.Model
}

// A model the session switched to is kept on its row, and a restart and a
// wake from hibernation both come back on it.
func TestAModelPickedInsideTheSessionSurvivesARestartAndAWake(t *testing.T) {
	t.Parallel()
	h := modelHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "fake-claude", Name: "picks-sonnet"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := modelOf(t, h, created.ID); got != "" {
		t.Fatalf("a session nobody picked a model for has %q on its row", got)
	}

	ModelPickedHook(h.sessions.configDir, created.ID, []byte(`{"model":"sonnet"}`))
	if got := modelOf(t, h, created.ID); got != "sonnet" {
		t.Fatalf("row model = %q after /model sonnet, want sonnet", got)
	}
	if _, err := h.sessions.Kill(h.caller.ID, created.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if _, err := h.sessions.Revive(h.caller.ID, created.ID); err != nil {
		t.Fatalf("Revive: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, created.ID, "resumed --model sonnet")

	// Switched again just before it is hibernated, from the picker this time.
	ModelPickedHook(h.sessions.configDir, created.ID, []byte(`{"model":"opus[1m]"}`))
	if err := h.store.UpdateStatus(created.ID, status.Idle); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.Hibernate(h.caller.ID, created.ID, false); err != nil {
		t.Fatalf("Hibernate: %v", err)
	}
	if h.driver.Exists(created.ID) {
		t.Fatal("hibernate left the pane running")
	}
	if _, err := h.sessions.Send(h.caller.ID, created.ID, "wake up", "", false); err != nil {
		t.Fatalf("Send to wake: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, created.ID, "resumed --model opus[1m]")
}

// Only a model a later launch can start on is kept: on the CLI's own login a
// Claude model or alias, on a provider that lists its models one of them.
// The default clears the pick, a row waiting to go back on a provider keeps
// what it has, and a model only seen that is the default_model of a row
// with no pick writes nothing.
func TestModelPickedKeepsOnlyAModelTheNextLaunchCanStartOn(t *testing.T) {
	t.Parallel()
	h := modelHarness(t)
	dir := h.sessions.configDir
	for i, tc := range []struct {
		name, provider, fallbackFrom, model, payload, want string
	}{
		{"an alias on the own login", "", "", "", `{"model":"sonnet"}`, "sonnet"},
		{"a full id on the own login", "", "", "", `{"model":"claude-haiku-5-5"}`, "claude-haiku-5-5"},
		{"a proxy model on the own login", "", "", "", `{"model":"glm-5.3"}`, ""},
		{"the default clears the pick", "", "", "sonnet", `{"model":""}`, ""},
		{"a listed provider's own model", "listed", "", "glm-5.3", `{"model":"kimi-k3"}`, "kimi-k3"},
		{"a Claude alias on a listed provider", "listed", "", "glm-5.3", `{"model":"opus"}`, "glm-5.3"},
		{"a Claude model on an open provider", "open", "", "", `{"model":"claude-opus-5-5"}`, "claude-opus-5-5"},
		{"a provider that is not configured", "gone", "", "", `{"model":"sonnet"}`, ""},
		{"a row waiting to go back on its provider", "", "listed", "claude-opus-5-5", `{"model":"sonnet"}`, "claude-opus-5-5"},
		{"the default only seen on an unpicked row", "", "", "", `{"model":"opus","seen":true}`, ""},
		{"not json", "", "", "sonnet", `not json`, "sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := store.Session{ID: fmt.Sprintf("mdl%05d", i), Name: tc.name, Tool: "fake-claude",
				Cwd: h.caller.Cwd, Group: h.caller.Group, Status: status.Dead, Model: tc.model, Provider: tc.provider}
			if err := h.store.CreateSession(row); err != nil {
				t.Fatal(err)
			}
			if tc.fallbackFrom != "" {
				if err := h.store.SetFallbackTarget(row.ID, tc.fallbackFrom, tc.provider, "", tc.model); err != nil {
					t.Fatal(err)
				}
			}
			ModelPickedHook(dir, row.ID, []byte(tc.payload))
			if got := modelOf(t, h, row.ID); got != tc.want {
				t.Fatalf("row model = %q, want %q", got, tc.want)
			}
		})
	}
}

// Codex shows a model it moved to in its rollout as it shows a level: the
// Stop of a turn on another model than the last earlier finished turn keeps
// it on the row, and a model Codex's own login does not serve is dropped.
func TestCodexTurnHookKeepsAModelTheRolloutMovedTo(t *testing.T) {
	t.Parallel()
	const thread = "019b0000-0000-7000-8000-0000000000a1"
	for _, tc := range []struct {
		name  string
		turns string
		want  string
	}{
		{"moved", "gpt-6.1-sol|gpt-6.1-luna", "gpt-6.1-luna"},
		{"unchanged", "gpt-6.1-sol|gpt-6.1-sol", ""},
		{"a model the own login does not serve", "gpt-6.1-sol|glm-5.3", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := modelHarness(t)
			row := store.Session{ID: "cdxm0001", Name: "codex-row", Tool: "codex", Cwd: h.caller.Cwd,
				Group: h.caller.Group, Status: status.Idle}
			if err := h.store.CreateSession(row); err != nil {
				t.Fatal(err)
			}
			from, to, _ := strings.Cut(tc.turns, "|")
			rollout := filepath.Join(t.TempDir(), "rollout-2026-12-28T10-00-00-"+thread+".jsonl")
			lines := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"turn_context","payload":{"turn_id":"t1","root_turn_id":"t1","model":%q,"effort":"high","collaboration_mode":{"mode":"default"}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}
{"type":"turn_context","payload":{"turn_id":"t2","root_turn_id":"t2","model":%q,"effort":"high","collaboration_mode":{"mode":"default"}}}
`, thread, from, to)
			if err := os.WriteFile(rollout, []byte(lines), 0o644); err != nil {
				t.Fatal(err)
			}
			CodexTurnHook(h.sessions.configDir, row.ID, thread, rollout)
			if got := modelOf(t, h, row.ID); got != tc.want {
				t.Fatalf("row model = %q, want %q", got, tc.want)
			}
		})
	}
}
