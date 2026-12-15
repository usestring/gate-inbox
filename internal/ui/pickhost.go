package ui

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// A launch from the new-session box goes where the quick key's auto launch
// would put it, when the Auto placement experiment is on, a worker holds a
// launch grant and the box's choices are ones a worker can honor: the CLI,
// and the provider and model its rows show. An account, and the own login
// the provider row can show, are this machine's, so a launch on either
// starts here as it always did — as every box launch does while the
// experiment is off.

// pickPlaceMsg is a box launch held while the workers say how busy they
// are: request is what a worker would start, and group, model and provider
// what this machine would. gen is the holding box the launch waits in
// (see placing.go); zero is a launch no box held.
type pickPlaceMsg struct {
	request         sessioncmd.HostLaunchRequest
	group           string
	model, provider string
	hosts           []placement.Load
	gen             uint64
}

// pickHostRequest is the launch a worker would make for the box's pick of
// name on model and account, and whether placement may send it to one.
func (m *Model) pickHostRequest(name, model, account string) (sessioncmd.HostLaunchRequest, bool) {
	// One placement at a time, as the quick key keeps: the flag is cleared
	// when a placed launch lands, so a second would lose the first's.
	// With the Auto placement experiment off there is no placement to ask
	// for: the launch starts here at once, as a launch on this machine's
	// own choices already does.
	if len(m.launchHostNames()) == 0 || account != "" || m.autoRouting || !m.autoPlacement {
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
// among those offering its provider, or here. A launch the holding box
// held (msg.gen) lands there instead: its decision is kept in the box,
// and fires at once only when nobody is typing in it (see placing.go).
func (m *Model) finishPickPlace(msg pickPlaceMsg) (tea.Model, tea.Cmd) {
	m.autoRouting = false
	if msg.gen != 0 {
		if !m.placingLive(msg.gen) {
			logging.Info("box launch dropped: the holding box closed while the workers answered", "tool", msg.request.Tool)
			return m, nil
		}
		return m.finishPickPlacePlacing(msg)
	}
	if m.mode != modeList && m.mode != modeFocus {
		logging.Info("box launch dropped: the screen changed while the workers answered", "tool", msg.request.Tool)
		return m, nil
	}
	return m.startPlacedLaunch(msg, "")
}

// finishPickPlacePlacing is finishPickPlace for a launch the holding box
// held: placement's pick becomes the box's decided launch, fired now or
// on the box's Enter.
func (m *Model) finishPickPlacePlacing(msg pickPlaceMsg) (tea.Model, tea.Cmd) {
	gen := msg.gen
	if host := m.placedHost(msg); host != "" {
		request := msg.request
		status := host + " is less busy — starting there"
		model, cmd := m.decidePlacing(status, true, func(prompt string) (tea.Model, tea.Cmd) {
			logging.Info("box launch placed", "tool", request.Tool, "provider", request.Provider, "host", host)
			m.autoRouting = true
			request.Prompt = prompt
			m.beginPlacingStart(gen, request.Tool)
			m.placing.status = "starting on " + host + "…"
			return m, m.launchOnHostGen(host, request, request.Tool, gen)
		})
		return model, cmd
	}
	group := m.placedGroup(msg)
	status := "starting here"
	if len(msg.hosts) > 0 {
		status = "no worker is less busy — starting here"
	}
	model, cmd := m.decidePlacing(status, false, func(prompt string) (tea.Model, tea.Cmd) {
		return m.spawnInstantWithPromptGen(msg.request.Tool, group, msg.model, msg.provider, "", prompt, gen, "")
	})
	return model, cmd
}

// startPlacedLaunch starts a box launch placement has settled: on the
// worker it picks among those offering its provider, or here with
// prompt as its first message.
func (m *Model) startPlacedLaunch(msg pickPlaceMsg, prompt string) (tea.Model, tea.Cmd) {
	if host := m.placedHost(msg); host != "" {
		logging.Info("box launch placed", "tool", msg.request.Tool, "provider", msg.request.Provider, "host", host)
		m.autoRouting = true
		msg.request.Prompt = prompt
		return m, m.launchOnHost(host, msg.request, msg.request.Tool)
	}
	return m.spawnInstantWithPrompt(msg.request.Tool, m.placedGroup(msg), msg.model, msg.provider, "", prompt)
}

// placedHost is placement's pick for msg: the less busy worker offering
// its provider, or "" for this machine.
func (m *Model) placedHost(msg pickPlaceMsg) string {
	hosts := msg.hosts
	if provider := msg.request.Provider; provider != "" {
		hosts = slices.DeleteFunc(slices.Clone(hosts), func(load placement.Load) bool { return !load.Offers(provider) })
	}
	return m.autoLaunchHost(hosts)
}

// placedGroup is the group a placed launch starts in: the one captured
// when the box was submitted, or the top level when it closed while the
// workers answered, so a launch cannot recreate it.
func (m *Model) placedGroup(msg pickPlaceMsg) string {
	if !m.groupStillOpen(msg.group) {
		return ""
	}
	return msg.group
}
