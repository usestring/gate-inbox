package search

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/workspec"
)

func testPageHost(t *testing.T) workspec.PageHost {
	t.Helper()
	host, err := workspec.NewPageHost("pages", `pagectl (pages )?publish`,
		`https://pages\.example\.com/review\?artifact=(?P<id>[A-Za-z0-9_]+)[^\s"]*`, `"name":\s*"([^"]+)"`, "")
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// publishOutput is what a configured host's publish command prints: JSON naming the page and
// linking to it three ways, only the review link matching the host's url. Like the JavaScript
// CLI it stands for, it writes & as is.
func publishOutput(id, version, name string) string {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{
		"artifact": map[string]any{"id": id, "name": name},
		"links": map[string]any{
			"artifact": "https://pages.example.com/artifacts/" + id,
			"review":   "https://pages.example.com/review?artifact=" + id + "&version=" + version,
			"version":  "https://" + version + ".content.example.com/",
		},
	})
	return out.String()
}

// A shell call whose command matches a configured host's publish pattern publishes a page: its own
// result's matching address is recorded, titled from the result. The same address printed by any
// other command, or written in prose, is a mention. Publishing a new version of the page replaces
// the address rather than adding a second page.
func TestConfiguredHostPagesComeFromThePublishingShellCall(t *testing.T) {
	x := openTest(t, Options{PageHosts: []workspec.PageHost{testPageHost(t)}})
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, path,
		userLine("see https://pages.example.com/review?artifact=art_mentioned"),
		toolUseLine("cat", "cat notes.md"),
		toolResultLine("cat", publishOutput("art_catted", "ver_1", "Catted")),
		toolUseLine("list", "pagectl pages list"),
		toolResultLine("list", publishOutput("art_listed", "ver_1", "Listed")),
		toolUseLine("p1", "pagectl publish ./fleet.html"),
	)
	targets := []Target{{Key: "k", Tool: ToolClaude, Path: path}}
	refreshAll(t, x, targets)
	if got := x.Published("k"); got != "" {
		t.Fatalf("nothing has come back from a publish yet, got %q", got)
	}

	writeLines(t, path,
		toolResultLine("p1", publishOutput("art_1", "ver_1", "Fleet audit")),
		toolUseLine("p2", "cd /tmp && pagectl pages publish ./other.html"),
		toolResultLine("p2", publishOutput("art_2", "ver_1", "Other")),
		toolUseLine("p3", "pagectl publish ./fleet.html --artifact art_1"),
		toolResultLine("p3", publishOutput("art_1", "ver_2", "Fleet audit v2")),
	)
	refreshAll(t, x, targets)
	want := "https://pages.example.com/review?artifact=art_2&version=ver_1\tOther\thost:pages:art_2\n" +
		"https://pages.example.com/review?artifact=art_1&version=ver_2\tFleet audit v2\thost:pages:art_1\n"
	if got := x.Published("k"); got != want {
		t.Errorf("published = %q, want %q", got, want)
	}

	// The same session with no host configured publishes nothing it can see.
	bare := openTest(t, Options{})
	refreshAll(t, bare, targets)
	if got := bare.Published("k"); got != "" {
		t.Errorf("no hosts configured, published = %q", got)
	}
}

// Codex's shell calls and their outputs pair by call id the same way.
func TestConfiguredHostPagesFromCodexShellCalls(t *testing.T) {
	x := openTest(t, Options{PageHosts: []workspec.PageHost{testPageHost(t)}})
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	call := func(id, cmd string) string {
		args, _ := json.Marshal(map[string]any{"cmd": cmd})
		line, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "exec_command", "call_id": id, "arguments": string(args)}})
		return string(line)
	}
	output := func(id, out string) string {
		line, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": id, "output": out}})
		return string(line)
	}
	writeLines(t, path,
		call("c1", "cat page.json"),
		output("c1", publishOutput("art_catted", "ver_1", "Catted")),
		call("c2", "pagectl publish ./fleet.html"),
		output("c2", publishOutput("art_1", "ver_1", "Fleet audit")),
	)
	refreshAll(t, x, []Target{{Key: "k", Tool: ToolCodex, Path: path}})
	want := "https://pages.example.com/review?artifact=art_1&version=ver_1\tFleet audit\thost:pages:art_1\n"
	if got := x.Published("k"); got != want {
		t.Errorf("published = %q, want %q", got, want)
	}
}

// OpenCode carries a shell call and its output in one item.
func TestConfiguredHostPagesFromOpenCodeShellCalls(t *testing.T) {
	hosts := []workspec.PageHost{testPageHost(t)}
	var s session
	s.recordCreations(opencodeMessageCalls("m1", openCodeToolMessage("bash", "completed", "cat page.json", publishOutput("art_catted", "ver_1", "Catted")), hosts), hosts)
	s.recordCreations(opencodeMessageCalls("m2", openCodeToolMessage("bash", "completed", "pagectl publish ./fleet.html", publishOutput("art_1", "ver_1", "Fleet audit")), hosts), hosts)
	want := "https://pages.example.com/review?artifact=art_1&version=ver_1\tFleet audit\thost:pages:art_1\n"
	if got := string(s.published); got != want {
		t.Errorf("published = %q, want %q", got, want)
	}
}
