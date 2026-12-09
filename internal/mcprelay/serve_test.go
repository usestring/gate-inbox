package mcprelay

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// The relay in front of the real `gate-inbox mcp`: a session whose pane the
// board marks as adopted gets the board's tools without restarting, and loses
// them when the marker goes.
func TestServeGivesAnAdoptedSessionTheBoardsTools(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "gate-inbox")
	build := exec.Command("go", "build", "-o", bin, "../..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	configDir := t.TempDir()
	t.Setenv(hooks.EnvSessionID, "")
	t.Setenv(hooks.EnvStatusFile, "")
	t.Setenv("TMUX", "/run/tmux-test/default,4242,0")
	t.Setenv("TMUX_PANE", "%7")
	// The relay's parent stands in for the claude the marker names.
	manager := hooks.NewManager(configDir)
	adopt := func(on bool) {
		t.Helper()
		var panes []hooks.AdoptedPane
		if on {
			panes = append(panes, hooks.AdoptedPane{ID: "a1b2c3d4", ServerPID: 4242, PaneID: "%7", AgentPID: os.Getppid()})
		}
		if err := manager.SyncAdopted(panes); err != nil {
			t.Fatal(err)
		}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(inR, outW, configDir, bin, "test"); outW.Close() }()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not end when stdin closed")
		}
	})
	lines := make(chan string, 16)
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	send := func(line string) {
		if _, err := inW.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	read := func(within time.Duration) map[string]any {
		t.Helper()
		select {
		case line := <-lines:
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Fatalf("relay wrote %q", line)
			}
			return msg
		case <-time.After(within):
			t.Fatal("the relay wrote nothing")
			return nil
		}
	}
	tools := func(id int) []string {
		t.Helper()
		raw, _ := json.Marshal(id)
		send(`{"jsonrpc":"2.0","id":` + string(raw) + `,"method":"tools/list"}`)
		msg := read(10 * time.Second)
		var names []string
		for _, tool := range msg["result"].(map[string]any)["tools"].([]any) {
			names = append(names, tool.(map[string]any)["name"].(string))
		}
		return names
	}

	send(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`)
	read(5 * time.Second)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if names := tools(1); len(names) != 0 {
		t.Fatalf("tools before adoption = %v", names)
	}

	adopt(true)
	if msg := read(15 * time.Second); msg["method"] != "notifications/tools/list_changed" {
		t.Fatalf("after adoption the relay wrote %v", msg)
	}
	names := tools(2)
	for _, want := range []string{"send_session", "read_session", "answer_session", "list_sessions", "create_session"} {
		if !strings.Contains(" "+strings.Join(names, " ")+" ", " "+want+" ") {
			t.Fatalf("adopted tools = %v, missing %s", names, want)
		}
	}

	adopt(false)
	if msg := read(10 * time.Second); msg["method"] != "notifications/tools/list_changed" {
		t.Fatalf("after the marker went the relay wrote %v", msg)
	}
	if names := tools(3); len(names) != 0 {
		t.Fatalf("tools after the marker went = %v", names)
	}
}

// Serve returns once its worker has exited, not just once it has told it to:
// a worker on its way out still writes to configDir, which whoever ran Serve
// may remove next.
func TestServeReturnsOnceItsWorkerHasExited(t *testing.T) {
	configDir := t.TempDir()
	// Stands in for `gate-inbox mcp`: it says it is up, and when its stdin
	// ends takes a moment before its last write, as the real one logs its
	// exit.
	bin := filepath.Join(t.TempDir(), "worker")
	script := "#!/bin/sh\ntouch \"$GATE_INBOX_HOME/started\"\ncat >/dev/null\nsleep 0.5\ntouch \"$GATE_INBOX_HOME/exited\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(hooks.EnvSessionID, "")
	t.Setenv(hooks.EnvStatusFile, "")
	t.Setenv("TMUX", "/run/tmux-test/default,4242,0")
	t.Setenv("TMUX_PANE", "%7")
	// The relay's parent stands in for the claude the marker names.
	adopted := []hooks.AdoptedPane{{ID: "a1b2c3d4", ServerPID: 4242, PaneID: "%7", AgentPID: os.Getppid()}}
	if err := hooks.NewManager(configDir).SyncAdopted(adopted); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(inR, io.Discard, configDir, bin, "test") }()
	handshake := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	if _, err := inW.Write([]byte(handshake)); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(configDir, "started")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the relay never started its worker")
		}
	}

	inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not end when stdin closed")
	}
	if _, err := os.Stat(filepath.Join(configDir, "exited")); err != nil {
		t.Fatalf("Serve returned while its worker was still exiting: %v", err)
	}
}

// The relay is a claude's: a codex or opencode adopted in the pane, even one
// the relay's claude was started under, does not give that claude its row.
func TestServeTakesOnlyAClaudesMarker(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("TMUX", "/run/tmux-test/default,4242,0")
	t.Setenv("TMUX_PANE", "%7")
	manager := hooks.NewManager(configDir)
	caller := claudeCaller(manager, false)
	for _, c := range []struct {
		tool string
		want bool
	}{{"", true}, {"codex", false}, {"opencode", false}} {
		// This process's parent stands in for the agent the marker names.
		if err := manager.SyncAdopted([]hooks.AdoptedPane{{ID: "a1b2c3d4", ServerPID: 4242, PaneID: "%7", AgentPID: os.Getppid(), Tool: c.tool}}); err != nil {
			t.Fatal(err)
		}
		if id, ok := caller(); ok != c.want || (ok && id != "a1b2c3d4") {
			t.Errorf("tool %q: caller = %q, %v; want adopted %v", c.tool, id, ok, c.want)
		}
	}
	if _, ok := claudeCaller(manager, true)(); ok {
		t.Error("a launched session's relay took the marker")
	}
}
