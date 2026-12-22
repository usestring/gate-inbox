package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestCtrlJWithAutoChoosesTheAgentAndHost(t *testing.T) {
	for _, tt := range []struct {
		name     string
		options  string
		snapshot string
		localCPU float64
		remote   bool
	}{
		{name: "fewer live sessions", options: `{"tools":["claude","claude-hooked"],"live_agents":0,"cpu_percent":65}`, remote: true},
		{name: "controller wins a tie", options: `{"tools":["claude-hooked"],"live_agents":1,"cpu_percent":5}`},
		{name: "busy worker", options: `{"tools":["claude-hooked"],"live_agents":0,"cpu_percent":95}`},
		{name: "busy controller", options: `{"tools":["claude-hooked"],"live_agents":2,"cpu_percent":30}`, localCPU: 95, remote: true},
		{name: "chosen agent unavailable", options: `{"tools":["claude"],"live_agents":0}`},
		{name: "worker unreachable"},
		{name: "older worker", options: `{"tools":["claude-hooked"]}`, snapshot: `{"sessions":[{"id":"stopped","running":false}],"matched":1}`, remote: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := buildModel(t)
			m.newSessionAgent = newSessionAgentAuto
			m.autoPlacement = true
			m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
			m.snap.CPUOK, m.snap.CPUPercent = true, tt.localCPU
			m.sessions = []store.Session{
				{ID: "resting", Tool: "claude", Status: status.Idle},
				{ID: "sleeping", Tool: "claude", Status: status.Hibernating},
				{ID: "filed", Tool: "claude", Archived: true},
			}
			useToolChooser(t, func(_ extension.ToolRequest) (string, error) { return "claude-hooked", nil })
			requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), tt.options, tt.snapshot)

			_, choose := m.handleKey(ctrlJ())
			if choose == nil || !m.autoRouting || m.mode == modeForm {
				t.Fatal("ctrl+j opened a form instead of routing automatically")
			}
			_, launch := m.update(choose())
			if !tt.remote {
				// A local launch runs in a background command now:
				// land it before looking for its row.
				if launch != nil {
					m.applyCmd(t, launch)
				}
				rows, err := m.store.ListSessions(true)
				if err != nil || len(rows) != 1 || rows[0].Tool != "claude-hooked" || m.autoRouting {
					t.Fatalf("local launch recorded %d sessions, routing = %v, message = %q, store error = %v", len(rows), m.autoRouting, m.errBar.text, err)
				}
				if _, err := os.Stat(requestFile); !os.IsNotExist(err) {
					t.Fatalf("unexpected remote launch attempt: %v", err)
				}
				return
			}
			if launch == nil || !m.autoRouting {
				t.Fatalf("expected a remote launch, mode = %v, message = %q", m.mode, m.errBar.text)
			}
			_, duplicate := m.handleKey(ctrlJ())
			if duplicate != nil {
				t.Fatal("ctrl+j requested a second launch before the first was confirmed")
			}
			m.update(launch())
			rows, err := m.store.ListSessions(true)
			if err != nil || m.mode != modeRemoteSessions || m.remote.selected != (remoteSessionKey{"worker", "new-session"}) || len(rows) != 0 || m.autoRouting {
				t.Fatalf("worker selection = %+v, mode = %v, message = %q", m.remote.selected, m.mode, m.errBar.text)
			}
			body, err := os.ReadFile(requestFile)
			if err != nil {
				t.Fatal(err)
			}
			var request sessioncmd.HostLaunchRequest
			if err := json.Unmarshal(body, &request); err != nil || request.Tool != "claude-hooked" || request.Model != "" || request.Prompt != "" {
				t.Fatalf("unexpected auto launch request for CLI %q, model %q: %v", request.Tool, request.Model, err)
			}
		})
	}
}

// While the Auto placement experiment is off — its default — ctrl+j starts
// the chosen CLI on this machine even when a worker is less busy, and asks
// no worker to launch anything.
func TestCtrlJWithAutoPlacementOffStartsHere(t *testing.T) {
	m := buildModel(t)
	m.newSessionAgent = newSessionAgentAuto
	if m.autoPlacement {
		t.Fatal("a fresh board has automatic placement on")
	}
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.snap.CPUOK, m.snap.CPUPercent = true, 95
	m.sessions = []store.Session{{ID: "resting", Tool: "claude", Status: status.Idle}}
	if host := m.autoLaunchHost([]placement.Load{{Name: "worker", LiveAgents: 0, Steering: true}}); host != "" {
		t.Fatalf("autoLaunchHost = %q while automatic placement is off, want this machine", host)
	}
	useToolChooser(t, func(_ extension.ToolRequest) (string, error) { return "claude-hooked", nil })
	requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), `{"tools":["claude-hooked"],"live_agents":0,"cpu_percent":5}`, "")

	_, choose := m.handleKey(ctrlJ())
	if choose == nil || !m.autoRouting {
		t.Fatal("ctrl+j did not route automatically")
	}
	_, spawn := m.update(choose())
	// The local launch runs in a background command: land it before
	// looking for its row.
	if spawn != nil {
		m.applyCmd(t, spawn)
	}
	rows, err := m.store.ListSessions(true)
	if err != nil || len(rows) != 1 || rows[0].Tool != "claude-hooked" || m.autoRouting {
		t.Fatalf("local launch recorded %d sessions, routing = %v, message = %q, store error = %v", len(rows), m.autoRouting, m.errBar.text, err)
	}
	if _, err := os.Stat(requestFile); !os.IsNotExist(err) {
		t.Fatalf("a worker was asked to launch while automatic placement is off: %v", err)
	}
}

func fakeAutoHost(t *testing.T, configDir, options, snapshot string) string {
	t.Helper()
	keys := filepath.Join(configDir, "channel-keys", "remote-launch")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "worker-token"), []byte(strings.Repeat("01", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	ssh := `#!/bin/sh
for arg do
    last=$arg
done
case "$last" in
    *launch-options*)
        cat >/dev/null
        test -n "$TEST_WORKER_OPTIONS" || exit 255
        printf '%s\n' "$TEST_WORKER_OPTIONS" ;;
    *sessions*) printf '%s\n' "$TEST_WORKER_SESSIONS" ;;
    *launch*)
        cat > "$TEST_WORKER_REQUEST"
        printf '%s\n' '{"id":"new-session","running":true}' ;;
    *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	requestFile := filepath.Join(bin, "request.json")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_WORKER_OPTIONS", options)
	t.Setenv("TEST_WORKER_SESSIONS", snapshot)
	t.Setenv("TEST_WORKER_REQUEST", requestFile)
	return requestFile
}
