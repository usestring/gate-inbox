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
// gives that answer, or none for null.
const gateHarness = `const { default: ext } = await import(process.argv[2]);
const handlers = {};
const pi = new Proxy({}, {
  get(_, key) {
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
	node, dir, write := harnessDir(t)
	write("harness.mjs", gateHarness)
	calls := filepath.Join(dir, "calls.log")
	write("board", "#!/bin/sh\nprintf '%s %s\\n' \"$3\" \"$(cat)\" >> '"+calls+"'\n"+
		"[ \"$3\" = PreToolUse ] && echo '{\"permissionDecision\":\"ask\",\"title\":\"Bash command\",\"block\":\"git push\"}' || echo '{}'\n")
	if err := os.Chmod(filepath.Join(dir, "board"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(node, filepath.Join(dir, "harness.mjs"), filepath.Join(dir, "extension.ts"), `["yes","no",null]`)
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
	var asked []map[string]any
	var resolved []map[string]string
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
	if len(asked) != 3 {
		t.Fatalf("PreToolUse calls:\n%s", raw)
	}
	if p := asked[0]; p["user_turns"] != 2.0 || p["brief"] != "tidy the readme" || len(p["recent"].([]any)) != 2 {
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
