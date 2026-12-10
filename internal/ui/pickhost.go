package ui

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// A launch from the new-session box goes where the quick key's auto launch
// would put it, when a worker holds a launch grant and the box's choices are
// ones a worker can honor: the CLI, and the provider and model its rows
// show. An account, and the own login the provider row can show, are this
// machine's, so a launch on either starts here as it always did.

// pickPlaceMsg is a box launch held while the workers say how busy they
// are: request is what a worker would start, and group, model and provider
// what this machine would.
type pickPlaceMsg struct {
	request         sessioncmd.HostLaunchRequest
	group           string
	model, provider string
	hosts           []placement.Load
}

// pickHostRequest is the launch a worker would make for the box's pick of
// name on model and account, and whether placement may send it to one.
func (m *Model) pickHostRequest(name, model, account string) (sessioncmd.HostLaunchRequest, bool) {
	// One placement at a time, as the quick key keeps: the flag is cleared
	// when a placed launch lands, so a second would lose the first's.
	if len(m.launchHostNames()) == 0 || account != "" || m.autoRouting {
		return sessioncmd.HostLaunchRequest{}, false
	}
	request := sessioncmd.HostLaunchRequest{Tool: name}
	if m.pickShowsProvider() {
		// The row's target rather than its value: a value of "" is the
		// default, which a worker would resolve to its own rather than to
		// the provider the row shows.
		target := m.pickRow().target()
		if target == "" {
			return sessioncmd.HostLaunchRequest{}, false
		}
		request.Provider, request.Model = target, model
	}
	return request, true
}

// pickPlaceCmd reads the workers' loads for msg's CLI off the event loop.
func (m *Model) pickPlaceCmd(msg pickPlaceMsg) tea.Cmd {
	m.autoRouting = true
	hosts, hostConfigs, configDir := m.launchHostNames(), m.cfg.Hosts, m.hooks.ConfigDir()
	return func() tea.Msg {
		msg.hosts = placement.ReadLoads(configDir, hostConfigs, hosts, msg.request.Tool)
		return msg
	}
}

// finishPickPlace starts the box's launch on the worker placement picks
// among those offering its provider, or here.
func (m *Model) finishPickPlace(msg pickPlaceMsg) (tea.Model, tea.Cmd) {
	m.autoRouting = false
	if m.mode != modeList && m.mode != modeFocus {
		logging.Info("box launch dropped: the screen changed while the workers answered", "tool", msg.request.Tool)
		return m, nil
	}
	hosts := msg.hosts
	if provider := msg.request.Provider; provider != "" {
		hosts = slices.DeleteFunc(slices.Clone(hosts), func(load placement.Load) bool { return !load.Offers(provider) })
	}
	if host := m.autoLaunchHost(hosts); host != "" {
		logging.Info("box launch placed", "tool", msg.request.Tool, "provider", msg.request.Provider, "host", host)
		m.autoRouting = true
		return m, m.launchOnHost(host, msg.request, msg.request.Tool)
	}
	// Checked as the quick key checks it: a group closed while the workers
	// answered is not recreated by the launch.
	group := msg.group
	if !m.groupStillOpen(group) {
		group = ""
	}
	return m.spawnInstantWith(msg.request.Tool, group, msg.model, msg.provider, "")
}
