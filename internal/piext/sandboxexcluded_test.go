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

// bashHarness loads the extension with a pi that keeps its handlers and the
// bash tool it registers, then runs one bash call through the gate and the
// tool. It prints the command that reached pi's local operations, which is
// the wrapped one when the sandbox ran it.
const bashHarness = `const { default: ext } = await import(process.argv[2]);
const handlers = {}, tools = [];
const pi = new Proxy({}, {
  get(_, key) {
    if (key === "on") return (name, fn) => { (handlers[name] ??= []).push(fn); };
    if (key === "registerTool") return (def) => { tools.push(def); };
    if (key === "getAllTools") return () => [];
    return () => {};
  },
});
ext(pi);
const ctx = {
  cwd: process.argv[3], hasUI: true, isIdle: () => true,
  sessionManager: { getBranch: () => [], getSessionId: () => "s1" },
  ui: { custom: async () => undefined, notify: () => {}, select: async () => undefined },
};
for (const h of handlers.session_start ?? []) await h({}, ctx);
const call = JSON.parse(process.argv[4]);
for (const h of handlers.tool_call ?? []) {
  const blocked = await h({ toolName: "bash", input: { command: call.command }, toolCallId: call.id }, ctx);
  if (blocked) throw new Error("the gate blocked the call: " + JSON.stringify(blocked));
}
const bash = tools.find((t) => t.name === "bash");
await bash.execute(call.id, { command: call.command }, undefined, () => {}, ctx);
console.log(JSON.stringify({ executed: globalThis.__executed }));
`

// bashStubs is pi's module cut down to the bash tool, recording the command
// that reached its local operations.
var bashStubs = map[string]string{
	"@earendil-works/pi-coding-agent/package.json": `{"type":"module","exports":"./index.js"}`,
	"@earendil-works/pi-coding-agent/index.js": `export const createLocalBashOperations = () => ({
  exec: async (command) => { globalThis.__executed = command; return { exitCode: 0 }; },
});
export const createBashToolDefinition = (cwd, options = {}) => ({
  name: "bash",
  description: "bash",
  parameters: { properties: {} },
  execute: async (id, input) => {
    const ops = options.operations ?? createLocalBashOperations();
    await ops.exec(input.command, cwd, {});
    return {};
  },
});
`,
	"typebox/package.json": `{"type":"module","exports":"./index.js"}`,
	"typebox/index.js":     `const any = new Proxy(function () {}, { get: () => any, apply: () => ({}) }); export const Type = any;`,
}

// sandboxRuntime is the bundled runtime cut down to what the extension calls.
const sandboxRuntime = `export const SandboxManager = {
  isSupportedPlatform: () => true,
  checkDependencies: () => ({ errors: [], warnings: [] }),
  initialize: async () => {},
  wrapWithSandbox: async (command) => "sandboxed " + command,
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
`

// The board gives the extension a sandbox, and one answer per call.
const bashBoard = `#!/bin/sh
case "$3" in
  sandbox)
    echo "{\"mode\":\"on\",\"runtime\":\"$RUNTIME\",\"tmpDir\":\"$TMPDIR_PLAN\",\"allowUnsandboxed\":true,\"config\":{\"network\":{},\"filesystem\":{}}}"
    ;;
  PreToolUse)
    echo "$DECISION"
    ;;
  *)
    echo '{}'
    ;;
esac
`

// runBashCall runs one bash call through the extension and returns the
// command pi's local operations were handed: the sandbox's wrapper around it
// when the sandbox ran it, the bare command when it ran uncontained.
func runBashCall(t *testing.T, decision, call string) string {
	t.Helper()
	node, dir, write := harnessDir(t)
	for rel, body := range bashStubs {
		write(filepath.Join("node_modules", rel), body)
	}
	write("harness.mjs", bashHarness)
	write("runtime.mjs", sandboxRuntime)
	write("board", bashBoard)
	if err := os.Chmod(filepath.Join(dir, "board"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, filepath.Join(dir, "harness.mjs"), filepath.Join(dir, "extension.ts"), dir, call)
	cmd.Dir = dir
	cmd.Env = append(tmuxtest.Environ(),
		"GATE_INBOX_BIN="+filepath.Join(dir, "board"),
		"GATE_INBOX_STATUS_FILE="+filepath.Join(dir, "status"),
		"PI_CODING_AGENT_DIR="+filepath.Join(dir, "agent"),
		"RUNTIME="+filepath.Join(dir, "runtime.mjs"),
		"TMPDIR_PLAN="+dir,
		"DECISION="+decision,
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("harness: %v\n%s%s", err, out, stderr.String())
	}
	var got struct{ Executed string }
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("harness output %q: %v", out, err)
	}
	return got.Executed
}

// A command the operator's sandbox.excludedCommands cover is what Claude Code
// runs outside its own sandbox, so the board's answer says so and the tool
// runs it uncontained instead of inside the sandbox, where it would fail and
// the model would be told to retry it and ask the user.
func TestAnAllowedExcludedCallRunsOutsideTheSandbox(t *testing.T) {
	call := `{"id":"call_1","command":"gh pr view 1"}`
	if got := runBashCall(t, `{"permissionDecision":"allow","runOutside":true}`, call); got != "gh pr view 1" {
		t.Errorf("excluded call ran %q, want it uncontained", got)
	}
	if got := runBashCall(t, `{"permissionDecision":"allow"}`, call); got != "sandboxed gh pr view 1" {
		t.Errorf("call no entry excludes ran %q, want it inside the sandbox", got)
	}
}
