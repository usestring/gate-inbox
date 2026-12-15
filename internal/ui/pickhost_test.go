package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// A launch from the new-session box goes to a less busy worker the way the
// quick key's auto launch does, on the provider and model the rows show,
// and only to a worker that offers that provider.
func TestTheNewSessionBoxPlacesItsLaunchOnALessBusyWorker(t *testing.T) {
	for _, tt := range []struct {
		name, tool, provider, model, options string
		// remote is whether the launch went to the worker; otherwise it
		// started here, on provider.
		remote bool
	}{
		{name: "a CLI with no provider row", tool: "claude",
			options: `{"tools":["claude"],"live_agents":2,"cpu_percent":30}`, remote: true},
		{name: "a provider the worker offers", tool: "opencode", provider: "proxy-claude", model: "claude-haiku-5-5",
			options: `{"tools":["opencode"],"live_agents":2,"cpu_percent":30,"providers":{"opencode":["proxy-claude"]}}`, remote: true},
		{name: "a provider the worker does not offer", tool: "opencode", provider: "proxy-claude", model: "claude-haiku-5-5",
			options: `{"tools":["opencode"],"live_agents":2,"cpu_percent":30,"providers":{"opencode":["proxy-go"]}}`},
		{name: "a worker that cannot run the CLI", tool: "claude", options: `{"tools":["opencode"],"live_agents":0}`},
		{name: "a worker that does not answer", tool: "claude"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := buildModel(t)
			m.autoPlacement = true
			if tt.provider != "" {
				labelledProviders(t, m)
			}
			groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
			m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
			m.snap.CPUOK, m.snap.CPUPercent = true, 95
			requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), tt.options, "")

			m.openAgentPick()
			m.setAgentPick(tt.tool)
			if tt.provider != "" {
				m.agentPick.provider = tt.provider
				m.agentPick.model, m.agentPick.modelSet = tt.model, true
			}
			_, place := m.submitAgentPick()
			if place == nil || !m.autoRouting || len(m.sessionRows()) != 0 {
				t.Fatalf("the box launched before the workers answered: routing = %v, message = %q", m.autoRouting, m.errBar.text)
			}
			_, launch := m.update(place())
			if !tt.remote {
				// A local launch runs in a background command now: land
				// it before looking for its row.
				if launch != nil {
					m.applyCmd(t, launch)
				}
				m.leaveFocusForFixture(t)
				rows := m.sessionRows()
				if len(rows) != 1 || rows[0].Tool != tt.tool || m.autoRouting {
					t.Fatalf("local launch = %+v, routing = %v, message = %q", rows, m.autoRouting, m.errBar.text)
				}
				if stored, err := m.store.Get(rows[0].ID); err != nil || stored.Provider != tt.provider {
					t.Fatalf("started here on provider %q, want %q: %v", stored.Provider, tt.provider, err)
				}
				if _, err := os.Stat(requestFile); !os.IsNotExist(err) {
					t.Fatalf("the worker was asked to launch as well: %v", err)
				}
				return
			}
			if launch == nil || !m.autoRouting {
				t.Fatalf("expected a launch on the worker, mode = %v, message = %q", m.mode, m.errBar.text)
			}
			m.update(launch())
			if len(m.sessionRows()) != 0 || m.mode != modeRemoteSessions || m.errBar.text != "auto: started "+tt.tool+" on worker" {
				t.Fatalf("after the worker's launch: %d here, mode = %v, message = %q", len(m.sessionRows()), m.mode, m.errBar.text)
			}
			body, err := os.ReadFile(requestFile)
			if err != nil {
				t.Fatal(err)
			}
			var request sessioncmd.HostLaunchRequest
			if err := json.Unmarshal(body, &request); err != nil || request.Tool != tt.tool || request.Provider != tt.provider || request.Model != tt.model {
				t.Fatalf("worker launch request = %+v, %v", request, err)
			}
		})
	}
}

// A launch whose choices only this machine can honor starts here at once,
// without asking a worker anything: the own login the provider row shows,
// a named account, and a launch while another is being placed.
func TestTheNewSessionBoxKeepsThisMachinesChoicesHere(t *testing.T) {
	m := buildModel(t)
	m.autoPlacement = true
	labelledProviders(t, m)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), `{"tools":["opencode","claude"],"live_agents":0}`, "")

	m.openAgentPick()
	m.setAgentPick("opencode")
	if target := m.pickRow().target(); target != "" {
		t.Fatalf("the box opened opencode on %q, want its own login", target)
	}
	pressKey(t, m, enterKey())
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 || m.autoRouting {
		t.Fatalf("an own-login launch was held for placement: %+v, routing = %v", rows, m.autoRouting)
	}
	if _, err := os.Stat(requestFile); !os.IsNotExist(err) {
		t.Fatalf("the worker was asked to launch: %v", err)
	}

	m.openAgentPick()
	m.setAgentPick("opencode")
	m.agentPick.provider = "proxy-go"
	if _, ok := m.pickHostRequest("opencode", "glm-5", "work"); ok {
		t.Fatal("a launch on a named account was offered to a worker")
	}
	m.autoRouting = true
	if _, ok := m.pickHostRequest("opencode", "glm-5", ""); ok {
		t.Fatal("a launch was placed while another was in flight")
	}
	m.autoRouting = false
	if request, ok := m.pickHostRequest("opencode", "glm-5", ""); !ok || request.Provider != "proxy-go" || request.Model != "glm-5" {
		t.Fatalf("a launch on a provider was not offered to a worker: %+v, %v", request, ok)
	}
}

// While the Auto placement experiment is off — its default — a box launch
// starts here at once: no placement is asked for, however busy this machine
// is or how idle the worker is.
func TestTheNewSessionBoxStartsHereWhileAutoPlacementIsOff(t *testing.T) {
	m := buildModel(t)
	if m.autoPlacement {
		t.Fatal("a fresh board has automatic placement on")
	}
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.snap.CPUOK, m.snap.CPUPercent = true, 95
	requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), `{"tools":["claude-hooked"],"live_agents":0,"cpu_percent":5}`, "")

	if _, ok := m.pickHostRequest("claude-hooked", "", ""); ok {
		t.Fatal("a box launch was offered to a worker while automatic placement is off")
	}
	m.openAgentPick()
	m.setAgentPick("claude-hooked")
	pressKey(t, m, enterKey())
	if m.mode == modePlacing {
		t.Fatal("a box launch was held for placement while automatic placement is off")
	}
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 || rows[0].Tool != "claude-hooked" || m.autoRouting {
		t.Fatalf("box launch = %+v, routing = %v, message = %q", rows, m.autoRouting, m.errBar.text)
	}
	if _, err := os.Stat(requestFile); !os.IsNotExist(err) {
		t.Fatalf("the worker was asked to launch while automatic placement is off: %v", err)
	}
}
