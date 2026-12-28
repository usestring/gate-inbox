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

// effortHarness is a harness whose fake-agy tool prints the arguments it was
// launched with, so a pane shows the --effort its launch carried, and whose
// default_effort is high.
func effortHarness(t *testing.T) *sessionHarness {
	t.Helper()
	agy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(agy, []byte("#!/bin/sh\necho \"$@\"\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return newSessionHarnessWithConfig(t, sessionConfig+fmt.Sprintf(`
[tools.fake-agy]
command = %q
model_flag = "--model"
revive_command = "%s resumed"
default_effort = "high"
default_status = "idle"
activity_cutoff = "(?m)^\u276f"
`, agy, agy))
}

func effortOf(t *testing.T, h *sessionHarness, id string) string {
	t.Helper()
	row, err := h.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return row.Effort
}

// A level the session moves to is kept on its row, and a restart and a wake
// from hibernation both come back at it rather than at default_effort.
func TestALevelPickedInsideTheSessionSurvivesARestartAndAWake(t *testing.T) {
	t.Parallel()
	h := effortHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "fake-agy", Name: "picks-low"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, created.ID, "--effort high")

	EffortPickedHook(h.sessions.configDir, created.ID, []byte(`{"effort":"low"}`))
	if got := effortOf(t, h, created.ID); got != "low" {
		t.Fatalf("row effort = %q after /effort low, want low", got)
	}

	if _, err := h.sessions.Kill(h.caller.ID, created.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if _, err := h.sessions.Revive(h.caller.ID, created.ID); err != nil {
		t.Fatalf("Revive: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, created.ID, "resumed --effort low")

	// Picked again just before it is hibernated, by the picker this time.
	EffortPickedHook(h.sessions.configDir, created.ID, []byte(`{"effort":"max","seen":true}`))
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
	waitForSessionOutput(t, h.sessions, h.caller.ID, created.ID, "resumed --effort max")
}

// `/effort auto` hands the session back to default_effort; a level the CLI
// does not take, and the default only seen on a row that never picked one,
// write nothing, so such a session keeps following the default.
func TestEffortPickedKeepsOnlyTheSessionsOwnPick(t *testing.T) {
	t.Parallel()
	h := effortHarness(t)
	row := store.Session{ID: "eff00001", Name: "unpicked", Tool: "fake-agy", Cwd: h.caller.Cwd,
		Group: h.caller.Group, Status: status.Dead}
	if err := h.store.CreateSession(row); err != nil {
		t.Fatal(err)
	}
	dir := h.sessions.configDir
	for _, step := range []struct {
		payload, want string
	}{
		{`{"effort":"high","seen":true}`, ""},
		{`{"effort":"minimal"}`, ""},
		{`not json`, ""},
		{`{"effort":"high"}`, "high"},
		{`{"effort":"medium","seen":true}`, "medium"},
		{`{"effort":""}`, ""},
	} {
		EffortPickedHook(dir, row.ID, []byte(step.payload))
		if got := effortOf(t, h, row.ID); got != step.want {
			t.Fatalf("after %s the row's effort = %q, want %q", step.payload, got, step.want)
		}
	}
	// Neither an unknown session nor one with no id is written to.
	EffortPickedHook(dir, "nosuch01", []byte(`{"effort":"low"}`))
	EffortPickedHook(dir, "", []byte(`{"effort":"low"}`))
}

// codexRollout writes a Codex rollout for thread, one turn per entry, and
// returns its path. A turn is its id and records: a context at a level and
// mode, a finish, or an interruption.
type codexTurn struct {
	id, effort, mode string
	contexts         int    // how many turn_context records Codex wrote for it, 1 when 0
	root             string // root_turn_id, the turn's own id when empty
	end              string // "complete", "aborted" or "" for a turn still running
}

func writeCodexRollout(t *testing.T, path, thread string, turns ...codexTurn) {
	t.Helper()
	lines := []string{`{"type":"session_meta","payload":{"id":"` + thread + `"}}`}
	for _, turn := range turns {
		root := turn.root
		if root == "" {
			root = turn.id
		}
		if root == turn.id {
			lines = append(lines, fmt.Sprintf(`{"type":"event_msg","payload":{"type":"task_started","turn_id":%q}}`, turn.id))
		}
		for range max(turn.contexts, 1) {
			lines = append(lines, fmt.Sprintf(`{"type":"turn_context","payload":{"turn_id":%q,"root_turn_id":%q,"model":"gpt-5","effort":%q,"collaboration_mode":{"mode":%q}}}`,
				turn.id, root, turn.effort, turn.mode),
				`{"type":"event_msg","payload":{"type":"token_count"}}`)
		}
		switch turn.end {
		case "complete":
			lines = append(lines, fmt.Sprintf(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":%q}}`, turn.id))
		case "aborted":
			lines = append(lines, fmt.Sprintf(`{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":%q,"reason":"interrupted"}}`, turn.id))
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Codex shows a level it moved to in its rollout: the Stop of a turn that ran
// at another level than the last turn before it that finished keeps that
// level on the row. A turn Codex wrote several contexts for is one turn, an
// interrupted turn is no baseline, and a Plan-mode turn, a sub-turn, a
// rollout that is not the thread's and an unchanged level write nothing.
func TestCodexEffortHookKeepsALevelTheRolloutMovedTo(t *testing.T) {
	t.Parallel()
	const thread = "019b0000-0000-7000-8000-000000000001"
	high := codexTurn{id: "t1", effort: "high", mode: "default", end: "complete"}
	for _, tc := range []struct {
		name   string
		thread string
		turns  []codexTurn
		want   string
	}{
		{"unchanged", thread, []codexTurn{high, {id: "t2", effort: "high", mode: "default"}}, ""},
		{"plan mode", thread, []codexTurn{high, {id: "t2", effort: "low", mode: "plan"}}, ""},
		{"a sub-turn", thread, []codexTurn{high, {id: "t2", root: "t1", effort: "low", mode: "default"}}, ""},
		{"another thread's rollout", "019b0000-0000-7000-8000-000000000002",
			[]codexTurn{high, {id: "t2", effort: "xhigh", mode: "default"}}, ""},
		{"moved", thread, []codexTurn{high, {id: "t2", effort: "low", mode: "plan", end: "complete"},
			{id: "t3", effort: "xhigh", mode: "default"}}, "xhigh"},
		{"moved in a turn with several contexts", thread,
			[]codexTurn{high, {id: "t2", effort: "low", mode: "default", contexts: 3}}, "low"},
		{"moved, the first turn at it interrupted", thread, []codexTurn{high,
			{id: "t2", effort: "low", mode: "default", end: "aborted"},
			{id: "t3", effort: "low", mode: "default", end: "complete"}}, "low"},
		{"no earlier turn finished", thread, []codexTurn{{id: "t1", effort: "high", mode: "default", end: "aborted"},
			{id: "t2", effort: "low", mode: "default"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := effortHarness(t)
			row := store.Session{ID: "cdx00001", Name: "codex-row", Tool: "codex", Cwd: h.caller.Cwd,
				Group: h.caller.Group, Status: status.Idle}
			if err := h.store.CreateSession(row); err != nil {
				t.Fatal(err)
			}
			rollout := filepath.Join(t.TempDir(), "rollout-2026-12-28T10-00-00-"+thread+".jsonl")
			writeCodexRollout(t, rollout, thread, tc.turns...)
			CodexEffortHook(h.sessions.configDir, row.ID, tc.thread, rollout)
			if got := effortOf(t, h, row.ID); got != tc.want {
				t.Fatalf("row effort = %q, want %q", got, tc.want)
			}
		})
	}
}
