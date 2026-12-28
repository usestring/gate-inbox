package piext

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// gateHarness loads the extension with a pi that keeps its handlers, then
// runs its tool_call handler once per answer in argv[3], with a dialog that
// gives that answer, or none for null. With argv[4] "omp" the pi lacks
// registerMcpServer, as omp's does.
const gateHarness = `const { default: ext } = await import(process.argv[2]);
const handlers = {};
const pi = new Proxy({}, {
  get(_, key) {
    if (key === "registerMcpServer" && process.argv[4] === "omp") return undefined;
    if (key === "on") return (name, fn) => { (handlers[name] ??= []).push(fn); };
    if (key === "getAllTools") return () => [];
    return () => {};
  },
});
ext(pi);
const branch = [
  { type: "message", message: { role: "user", content: "tidy the readme" } },
  { type: "message", message: { role: "assistant", content: "done" } },
  { type: "message", message: { role: "user", content: [{ type: "text", text: "now push it" }] } },
];
for (const choice of JSON.parse(process.argv[3])) {
  const ctx = {
    hasUI: true, cwd: "/work", isIdle: () => true,
    sessionManager: { getBranch: () => branch, getSessionId: () => "s1" },
    ui: { custom: async () => (choice === null ? undefined : { choice }) },
  };
  for (const h of handlers.tool_call ?? []) await h({ toolName: "bash", input: { command: "git push" }, toolCallId: "call_" + choice }, ctx);
}
`

// The board sees how many messages the user has written with each call, and
// the answer at each dialog, which the block log labels its blocks by.
func TestTheGateSendsTheTurnAndTheAnswer(t *testing.T) {
	asked, resolved, raw := runGateHarness(t, `["yes","no",null]`, "pi")
	if len(asked) != 3 {
		t.Fatalf("PreToolUse calls:\n%s", raw)
	}
	if p := asked[0]; p["user_turns"] != 2.0 || p["brief"] != "tidy the readme" || len(p["recent"].([]any)) != 2 || p["omp"] != nil {
		t.Fatalf("PreToolUse payload = %v", p)
	}
	want := []map[string]string{
		{"tool_use_id": "call_yes", "choice": "yes"},
		{"tool_use_id": "call_no", "choice": "no"},
		{"tool_use_id": "call_null", "choice": "cancel"},
	}
	if len(resolved) != len(want) {
		t.Fatalf("permission-resolved calls:\n%s", raw)
	}
	for i := range want {
		if resolved[i]["tool_use_id"] != want[i]["tool_use_id"] || resolved[i]["choice"] != want[i]["choice"] {
			t.Errorf("permission-resolved %d = %v, want %v", i, resolved[i], want[i])
		}
	}
}

// Only an omp session's calls say they come from omp, which is what lets the
// gate treat an xd:// path as a device rather than a file.
func TestTheGateMarksOmpCalls(t *testing.T) {
	asked, _, raw := runGateHarness(t, `["yes"]`, "omp")
	if len(asked) != 1 || asked[0]["omp"] != true {
		t.Fatalf("PreToolUse calls:\n%s", raw)
	}
}

// runGateHarness runs gateHarness as host ("pi" or "omp") and returns the
// PreToolUse payloads and permission-resolved answers the board received.
func runGateHarness(t *testing.T, choices, host string) (asked []map[string]any, resolved []map[string]string, raw []byte) {
	t.Helper()
	node, dir, write := harnessDir(t)
	write("harness.mjs", gateHarness)
	calls := filepath.Join(dir, "calls.log")
	write("board", "#!/bin/sh\nprintf '%s %s\\n' \"$3\" \"$(cat)\" >> '"+calls+"'\n"+
		"[ \"$3\" = PreToolUse ] && echo '{\"permissionDecision\":\"ask\",\"title\":\"Bash command\",\"block\":\"git push\"}' || echo '{}'\n")
	if err := os.Chmod(filepath.Join(dir, "board"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(node, filepath.Join(dir, "harness.mjs"), filepath.Join(dir, "extension.ts"), choices, host)
	cmd.Dir = dir
	cmd.Env = append(tmuxtest.Environ(),
		"GATE_INBOX_BIN="+filepath.Join(dir, "board"),
		"GATE_INBOX_STATUS_FILE="+filepath.Join(dir, "status"),
		"PI_CODING_AGENT_DIR="+filepath.Join(dir, "agent"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("harness: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		verb, payload, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "PreToolUse":
			var p map[string]any
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				t.Fatalf("%s: %v", payload, err)
			}
			asked = append(asked, p)
		case "permission-resolved":
			var p map[string]string
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				t.Fatalf("%s: %v", payload, err)
			}
			resolved = append(resolved, p)
		}
	}
	return asked, resolved, raw
}
