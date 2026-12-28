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

// exposureHarness loads the extension the way pi does, with a pi whose
// registerMcpServer records the exposure each server was registered with,
// and prints those as one JSON object.
const exposureHarness = `const { default: ext } = await import(process.argv[2]);
const servers = {};
const pi = new Proxy({}, {
  get(_, key) {
    if (key === "registerMcpServer") return (name, config) => { servers[name] = config.exposure; };
    return () => {};
  },
});
ext(pi);
console.log(JSON.stringify(servers));
`

// The modules the extension imports, cut down to what it touches while it
// registers.
var exposureStubs = map[string]string{
	"@earendil-works/pi-coding-agent/package.json": `{"type":"module","exports":"./index.js"}`,
	"@earendil-works/pi-coding-agent/index.js":     `export const createBashToolDefinition = () => ({ parameters: { properties: {}, toJsonSchema: () => ({ properties: {} }) } });`,
	"typebox/package.json":                         `{"type":"module","exports":"./index.js"}`,
	"typebox/index.js":                             `const any = new Proxy(function () {}, { get: () => any, apply: () => ({}) }); export const Type = any;`,
}

// harnessDir is a directory holding the extension and stubs of the modules
// it imports, write to add files to it, and the node to load it with. It
// skips the test where node cannot load TypeScript.
func harnessDir(t *testing.T) (node, dir string, write func(rel, body string)) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "-p", "process.features.typescript").Output(); err != nil || !strings.Contains(string(out), "strip") && !strings.Contains(string(out), "transform") {
		t.Skip("this node cannot load TypeScript")
	}
	dir = t.TempDir()
	write = func(rel, body string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, body := range exposureStubs {
		write(filepath.Join("node_modules", rel), body)
	}
	write("extension.ts", string(Source()))
	return node, dir, write
}

// The servers mirrored from Claude Code are deferred behind pi's tool search
// (registerClaudeServers says why), and the board's own server stays direct.
func TestClaudeCodeServersAreDeferred(t *testing.T) {
	node, dir, write := harnessDir(t)
	write("harness.mjs", exposureHarness)
	write("board.json", `{"mcpServers":{"gate-inbox":{"url":"http://127.0.0.1:1/mcp"}}}`)
	write("claude.json", `{"mcpServers":{"remote":{"url":"https://example.invalid/mcp"},"local":{"command":"true"}}}`)

	cmd := exec.Command(node, filepath.Join(dir, "harness.mjs"), filepath.Join(dir, "extension.ts"))
	cmd.Dir = dir
	cmd.Env = append(tmuxtest.Environ(),
		"GATE_INBOX_BIN="+filepath.Join(dir, "no-board"),
		"GATE_INBOX_STATUS_FILE="+filepath.Join(dir, "status"),
		MCPConfigEnv+"="+filepath.Join(dir, "board.json"),
		ClaudeMCPEnv+"="+filepath.Join(dir, "claude.json"),
		"PI_CODING_AGENT_DIR="+filepath.Join(dir, "agent"),
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("harness: %v\n%s%s", err, out, stderr.String())
	}
	var got map[string]string
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
		t.Fatalf("harness output %q: %v", out, err)
	}
	want := map[string]string{"gate-inbox": "direct", "remote": "deferred", "local": "deferred"}
	for name, exposure := range want {
		if got[name] != exposure {
			t.Errorf("%s registered with exposure %q, want %q (all: %v)", name, got[name], exposure, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("registered %v, want exactly %v", got, want)
	}
}
