package ui

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// lastToolSetting remembers the CLI the last spawn ran, so the next one opens
// on it. It is deliberately not default_tool: that setting is a choice the
// operator made in settings and expects to stay put, while this one is a
// record of what they actually did.
const lastToolSetting = "last_tool"

// Asking every time is right for somebody who moves between CLIs and wrong
// for somebody who has one and answers the same box all day: for them n is
// two keys where one would do, every single time.
//
// So the question becomes a setting. It stays on ask, because a box that
// opens on the last CLI used is already one keystroke; what the other modes
// add is the choice to stop being asked, and which answer to stand in for
// the one nobody is giving any more -- the CLI the last spawn used, which
// follows what is actually being run, or the settings default, which does
// not move until it is moved.
//
// Nothing is lost by turning it off: new_session_pick (ctrl+n) still opens
// the box, whatever the setting says, and the form's CLI picker is there for
// the spawn that wants everything asked. So new_session (ctrl+j) is never
// asked to open the box except on ask: a mode that skips it starts a CLI or
// says why it could not.
const (
	newSessionAgentSetting = "new_session_agent"
	// newSessionAgentAsk opens the box on the quick key. It is the default
	// in a build with nobody to ask for auto.
	newSessionAgentAsk = "ask"
	// newSessionAgentLast skips the box and starts the CLI the last spawn
	// used.
	newSessionAgentLast = "last used"
	// newSessionAgentDefault skips the box and starts the settings default
	// tool.
	newSessionAgentDefault = "default tool"
	// newSessionAgentAuto skips the box and starts the CLI the build decides
	// on (see autoDecider), or the default tool when it cannot; settings
	// offers it only in a build that can decide, and it is the default
	// there.
	newSessionAgentAuto = "auto"
)

// newSessionAgentModes is the setting's cycle order.
var newSessionAgentModes = []string{newSessionAgentAsk, newSessionAgentLast, newSessionAgentDefault, newSessionAgentAuto}

// storedNewSessionAgent reads new_session_agent. Unset is auto in a build
// that can decide (defaultNewSessionAgent); an unreadable store or an unknown
// value asks.
func storedNewSessionAgent(st *store.Store) string {
	chosen, err := st.Setting(newSessionAgentSetting)
	if err != nil {
		return newSessionAgentAsk
	}
	if chosen == "" {
		return defaultNewSessionAgent()
	}
	return normalizeNewSessionAgent(chosen)
}

// defaultNewSessionAgent is new_session_agent when the operator never set it:
// auto in a build with an extension that decides or chooses a CLI, else ask.
func defaultNewSessionAgent() string {
	if _, ok := autoDecider(); ok {
		return newSessionAgentAuto
	}
	return newSessionAgentAsk
}

func normalizeNewSessionAgent(chosen string) string {
	for _, mode := range newSessionAgentModes {
		if chosen == mode {
			return mode
		}
	}
	return newSessionAgentAsk
}

// startNewSession is the quick new-session key: the box on ask, or the agent
// the operator already said the key should start.
//
// The automatic modes resolve through the same two readers the box opens on,
// so a CLI turned off in settings is not launched behind anybody's back --
// last used falls through to the default, and the default falls through to
// the first CLI still enabled.
func (m *Model) startNewSession() (tea.Model, tea.Cmd) {
	m.leaveReviewsTab(false)
	switch m.newSessionAgent {
	case newSessionAgentLast:
		return m.spawnInstant(m.lastTool())
	case newSessionAgentDefault:
		return m.spawnInstant(m.defaultTool())
	case newSessionAgentAuto:
		return m.startAutoRoute()
	}
	m.openAgentPick()
	return m, nil
}

// startNewSessionPick is the always-ask key: the box whatever
// new_session_agent says. A board whose setting spawns without asking still
// reaches the CLI box this way, for the spawn that wants a choice, without a
// trip to settings and back.
func (m *Model) startNewSessionPick() (tea.Model, tea.Cmd) {
	m.leaveReviewsTab(false)
	m.openAgentPick()
	return m, nil
}

type autoRouteMsg struct {
	name    string
	request extension.ToolRequest
	group   string
	mode    string
	err     error
	hosts   []placement.Load
	// reason is the chooser's account of its answer, when it gives one.
	reason string
	// remoded marks a request already asked again because the launch-account
	// mode changed under it, so a mode that keeps moving is asked once more,
	// not forever.
	remoded bool
	// gen is the holding box the route waits in (see placing.go); zero is
	// a route no box held.
	gen uint64
}

// toolChooser is the build's chooser for a new session's CLI, when its
// account chooser offers one. Without it "auto" has nobody to ask, and the
// quick key starts the default tool instead.
func toolChooser() (extension.ToolChooser, bool) {
	chooser, err := accounts.Chooser()
	if err != nil || chooser == nil {
		return nil, false
	}
	tools, ok := chooser.(extension.ToolChooser)
	return tools, ok
}

// chooseTool asks chooser for a CLI, with its reason when it can give one.
func chooseTool(ctx context.Context, chooser extension.ToolChooser, req extension.ToolRequest) (name, reason string, err error) {
	if explainer, ok := chooser.(extension.ToolChoiceExplainer); ok {
		return explainer.ExplainToolChoice(ctx, req)
	}
	name, err = chooser.ChooseTool(ctx, req)
	return name, "", err
}

// autoDecider is who auto and the box's recommendation ask for a new
// session's CLI: the build's ToolDecider when it has one, since a build adds
// one to take that decision from its account chooser, else the chooser's
// ToolChooser. ok is false when the build has neither, and auto has nobody
// to ask.
func autoDecider() (decide func(context.Context, extension.ToolRequest) (extension.ToolDecision, error), ok bool) {
	if decider := accounts.ToolDecider(); decider != nil {
		return decider.DecideTool, true
	}
	chooser, ok := toolChooser()
	if !ok {
		return nil, false
	}
	return func(ctx context.Context, req extension.ToolRequest) (extension.ToolDecision, error) {
		name, reason, err := chooseTool(ctx, chooser, req)
		return extension.ToolDecision{Name: name, Reason: reason}, err
	}, true
}

// startAutoRoute asks the build which CLI the quick key starts (autoDecider).
// Every way it cannot answer ends in a launch of the default tool, never the
// box: the operator chose auto to stop being asked, and new_session_pick is
// the key that asks.
func (m *Model) startAutoRoute() (tea.Model, tea.Cmd) {
	if m.autoRouting {
		return m, nil
	}
	group := m.contextGroup()
	if _, ok := autoDecider(); !ok {
		return m.autoFallback(group, "", "no extension chooses a CLI", "", nil)
	}
	mode, err := accounts.Mode(m.store)
	if err != nil {
		return m.autoFallback(group, "", "launch accounts unavailable", "", err)
	}
	req := m.toolRequest(mode)
	if len(req.Candidates) == 0 {
		return m.autoFallback(group, "", "no CLI to choose from", "", nil)
	}
	// The chooser and the workers are asked off the loop, and the holding
	// box is where the operator waits: anything typed there rides the
	// launch (see placing.go).
	m.openPlacing("", "auto: asking which CLI to start…")
	return m, m.autoRouteCmd(autoRouteMsg{request: req, group: group, mode: mode, gen: m.placing.gen})
}

// toolRequest is what a chooser is asked about: every enabled CLI, with the
// account settings of those that can run on a named account.
func (m *Model) toolRequest(mode string) extension.ToolRequest {
	var candidates []extension.ToolCandidate
	for _, name := range m.enabledToolNames() {
		candidate := extension.ToolCandidate{Name: name}
		if tool := m.cfg.Tools[name]; tool.AccountEnv != "" {
			account := accounts.Tool(tool)
			candidate.Account = &account
		}
		candidates = append(candidates, candidate)
	}
	return extension.ToolRequest{Candidates: candidates, Active: m.activeByTool(), ChoosingAccounts: mode == accounts.Extension}
}

// agentPickQuotaMsg is what the build's chooser said about the CLIs in the
// box: each one's quota left, and the one it would start.
type agentPickQuotaMsg struct {
	generation  uint64
	quotas      map[string]string
	recommended string
	reason      string
	// focus is the row keys go to (pickFocusAgent and on).
	focus int
	// provider and model are the provider and model rows' values (see
	// providerRow.chosen); modelSet says the model was arrowed to rather than
	// taken from the default. defaults are the build chooser's previewed
	// defaults; orderAsked the model orders in flight.
	provider   string
	model      string
	modelSet   bool
	defaults   map[string]string
	orderAsked map[string]bool
}

// agentPickQuotaCmd asks the build, off the event loop, how much quota each
// CLI in the box has left and which auto would start, so the box can show
// why auto would pick what it picks. A decider's note fills in a CLI the
// chooser reports no quota for. A build auto cannot ask asks nothing.
func (m *Model) agentPickQuotaCmd() tea.Cmd {
	decide, ok := autoDecider()
	if !ok {
		return nil
	}
	reporter := m.headroomReporter()
	mode, err := accounts.Mode(m.store)
	if err != nil {
		return nil
	}
	generation := m.agentPick.generation
	req := m.toolRequest(mode)
	names := make([]string, 0, len(req.Candidates))
	for _, candidate := range req.Candidates {
		names = append(names, candidate.Name)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		msg := agentPickQuotaMsg{generation: generation}
		if reporter != nil {
			msg.quotas = reporter.ToolQuotaSummaries(ctx, names)
		}
		decision, err := decide(ctx, req)
		if err == nil {
			msg.recommended = decision.Name
		}
		msg.reason = decision.Reason
		for name, note := range decision.Notes {
			if _, reported := msg.quotas[name]; reported || note == "" || !slices.Contains(names, name) {
				continue
			}
			if msg.quotas == nil {
				msg.quotas = map[string]string{}
			}
			msg.quotas[name] = note
		}
		return msg
	}
}

func (m *Model) finishAgentPickQuota(msg agentPickQuotaMsg) {
	if m.mode != modeAgentPick || msg.generation != m.agentPick.generation {
		return
	}
	m.agentPick.quotas, m.agentPick.recommended, m.agentPick.reason = msg.quotas, msg.recommended, msg.reason
	// The box opened on the last CLI used only because the chooser had not
	// answered yet. Until the operator presses a key, auto's pick replaces
	// it, so n then enter starts what auto would.
	if !m.agentPick.touched && slices.Contains(m.agentPick.names, msg.recommended) {
		m.setAgentPick(msg.recommended)
	}
}

// activeByTool counts the sessions each CLI already has in flight, which a
// chooser may weigh.
func (m *Model) activeByTool() map[string]int {
	active := map[string]int{}
	for _, session := range m.sessions {
		if !session.Archived && (session.Status == status.Working || session.Status == status.Starting || session.Status == status.Waiting) {
			active[session.Tool]++
		}
	}
	return active
}

func (m *Model) autoRouteCmd(req autoRouteMsg) tea.Cmd {
	m.autoRouting = true
	hosts, hostConfigs := m.launchHostNames(), m.cfg.Hosts
	// With automatic placement off the workers are not asked at all: the
	// launch starts here whatever they would have answered.
	placementOn := m.autoPlacement
	configDir := m.hooks.ConfigDir()
	return func() tea.Msg {
		msg := req
		decide, ok := autoDecider()
		if !ok {
			msg.err = errors.New("no extension chooses a CLI")
			return msg
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		decision, err := decide(ctx, req.request)
		msg.name, msg.reason, msg.err = decision.Name, decision.Reason, err
		if placementOn && msg.err == nil && msg.name != "" {
			msg.hosts = placement.ReadLoads(configDir, hostConfigs, hosts, msg.name)
		}
		return msg
	}
}

func (m *Model) finishAutoRoute(msg autoRouteMsg) (tea.Model, tea.Cmd) {
	if !m.autoRouting {
		return m, nil
	}
	m.autoRouting = false
	if msg.gen != 0 && !m.placingLive(msg.gen) {
		logging.Info("auto route dropped: the holding box closed while the chooser answered", "chosen", msg.name, "reason", msg.reason)
		return m, nil
	}
	if msg.gen == 0 && m.mode != modeList && m.mode != modeFocus && m.mode != modePlacing {
		logging.Info("auto route dropped: the screen changed while the chooser answered", "chosen", msg.name, "reason", msg.reason)
		return m, nil
	}
	// Checked before anything launches into the captured group, so a launch
	// cannot recreate a group renamed or archived meanwhile: it starts at the
	// top level instead.
	group, closed := msg.group, ""
	if !m.groupStillOpen(msg.group) {
		group, closed = "", msg.group
	}
	// The chooser answered for the launch-account mode read when the key was
	// pressed; a mode changed in settings since then may launch its CLI on an
	// account it was not asked about. So it is asked again, once, against the
	// mode as it is now.
	mode, err := accounts.Mode(m.store)
	if err != nil {
		return m.autoFallbackPlacing(msg, group, closed, "launch accounts unavailable", "", err)
	}
	if mode != msg.mode {
		if msg.remoded {
			return m.autoFallbackPlacing(msg, group, closed, "launch accounts changed again while the chooser answered", "", nil)
		}
		req := m.toolRequest(mode)
		if len(req.Candidates) == 0 {
			return m.autoFallbackPlacing(msg, group, closed, "no CLI to choose from", "", nil)
		}
		logging.Info("auto route asks again: launch accounts changed", "from", msg.mode, "to", mode)
		return m, m.autoRouteCmd(autoRouteMsg{request: req, group: msg.group, mode: mode, remoded: true, gen: msg.gen})
	}
	if msg.err != nil || msg.name == "" {
		return m.autoFallbackPlacing(msg, group, closed, noCLIChosen, msg.reason, msg.err)
	}
	// Work that started while the chooser was answering changes what it was
	// told, so it is asked again against the counts as they are now.
	if active := m.activeByTool(); !maps.Equal(active, msg.request.Active) {
		logging.Info("auto route asks again: active sessions changed", "chosen", msg.name)
		msg.request.Active = active
		return m, m.autoRouteCmd(msg)
	}
	if !slices.Contains(m.enabledToolNames(), msg.name) {
		return m.autoFallbackPlacing(msg, group, closed, msg.name+" is turned off or not installed", msg.reason, nil)
	}
	if host := m.autoLaunchHost(msg.hosts); host != "" {
		if m.placingLive(msg.gen) {
			m.placing.tool = msg.name
			status := host + " is less busy — starting there"
			model, cmd := m.decidePlacing(status, true, func(prompt string) (tea.Model, tea.Cmd) {
				logging.Info("auto route chose", "tool", msg.name, "reason", msg.reason, "host", host)
				m.autoRouting = true
				m.beginPlacingStart(msg.gen, msg.name)
				m.autoNoticeGen = msg.gen
				m.placing.status = "starting on " + host + "…"
				return m, m.launchOnHostGen(host, sessioncmd.HostLaunchRequest{Tool: msg.name, Prompt: prompt}, msg.name, msg.gen)
			})
			return model, cmd
		}
		logging.Info("auto route chose", "tool", msg.name, "reason", msg.reason, "host", host)
		m.autoRouting = true
		return m, m.launchOnHost(host, sessioncmd.HostLaunchRequest{Tool: msg.name}, msg.name)
	}
	if m.placingLive(msg.gen) {
		m.placing.tool = msg.name
		model, cmd := m.decidePlacing("starting here", false, func(prompt string) (tea.Model, tea.Cmd) {
			logging.Info("auto route chose", "tool", msg.name, "reason", msg.reason, "group", group, "closed_group", closed)
			model, cmd := m.spawnInstantWithPromptGen(msg.name, group, "", "", "", prompt, msg.gen, autoStatus(msg.reason, msg.name, closed, false))
			m.autoNoticeGen = m.placing.gen
			return model, cmd
		})
		return model, cmd
	}
	logging.Info("auto route chose", "tool", msg.name, "reason", msg.reason, "group", group, "closed_group", closed)
	model, cmd := m.spawnInstantIn(msg.name, group)
	m.autoNoticeGen = m.placing.gen
	if m.errBar.text == "" {
		if text := autoStatus(msg.reason, msg.name, closed, false); text != "" {
			m.reportDone(text)
		}
	}
	return model, cmd
}

// autoFallback is what auto starts when the chooser's answer cannot be used:
// the default tool, which falls through to the first enabled CLI, in group,
// or at the top level when the captured group closed meanwhile. why says what
// went wrong and reason is the chooser's own account, when it gave one. Only a
// board with no CLI enabled at all is told so on the status bar, and even
// then no box opens.
func (m *Model) autoFallback(group, closed, why, reason string, err error) (tea.Model, tea.Cmd) {
	return m.autoFallbackPrompt(group, closed, why, reason, err, "")
}

func (m *Model) autoFallbackPrompt(group, closed, why, reason string, err error, prompt string) (tea.Model, tea.Cmd) {
	return m.autoFallbackPromptGen(group, closed, why, reason, err, prompt, 0)
}

func (m *Model) autoFallbackPromptGen(group, closed, why, reason string, err error, prompt string, gen uint64) (tea.Model, tea.Cmd) {
	tool := m.defaultTool()
	if tool == "" {
		logging.Info("auto route fell back: no CLI enabled", "why", why, "reason", reason, logging.Err(err))
		if m.placingLive(gen) {
			m.clearPlacing()
		}
		m.errBar.text = m.noCLIText()
		return m, nil
	}
	logging.Info("auto route fell back", "tool", tool, "why", why, "reason", reason, "group", group, "closed_group", closed, logging.Err(err))
	// The fallback's account of itself rides the launch and is reported
	// when it lands (see instantasync.go), not before it exists.
	return m.spawnInstantWithPromptGen(tool, group, "", "", "", prompt, gen, autoStatus(autoFallbackText(why, reason, err), tool, closed, true))
}

// autoFallbackPlacing is autoFallback landing in the holding box: the
// fallback launch becomes the box's decided launch, fired now or on its
// Enter like any other (see placing.go). A route no box held falls back
// as it always did.
func (m *Model) autoFallbackPlacing(msg autoRouteMsg, group, closed, why, reason string, err error) (tea.Model, tea.Cmd) {
	if !m.placingLive(msg.gen) {
		return m.autoFallback(group, closed, why, reason, err)
	}
	model, cmd := m.decidePlacing("auto could not choose — starting the default", false, func(prompt string) (tea.Model, tea.Cmd) {
		return m.autoFallbackPromptGen(group, closed, why, reason, err, prompt, msg.gen)
	})
	return model, cmd
}

// noCLIChosen is the fallback for a chooser that answered with an error or
// with nothing.
const noCLIChosen = "no CLI chosen"

// autoFallbackText is why a fallback started what it did, as the status bar
// gives it: the chooser's own reason for choosing nothing when it gave one,
// and otherwise what went wrong, after the reason for a pick that could not
// be used.
func autoFallbackText(why, reason string, err error) string {
	if why != noCLIChosen {
		return joinNonEmpty("; ", reason, why)
	}
	if reason != "" {
		return reason
	}
	if err != nil {
		return why + ": " + err.Error()
	}
	return why
}

// autoStatus is the status bar's account of an auto start: why, then what
// started, and where when it is not the group the key was pressed in. A
// launch of the chooser's own pick with nothing to explain says nothing.
func autoStatus(why, tool, closed string, always bool) string {
	if why == "" && closed == "" && !always {
		return ""
	}
	started := "started " + tool
	if closed != "" {
		started += " at the top level, as " + closed + " closed"
	}
	return "auto: " + joinNonEmpty("; ", why, started)
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), sep)
}

// groupStillOpen reports whether group can still take a new session: the top
// level, or a group that exists and is not archived. The store is read rather
// than the last poll, because a rename or archive finished while the chooser
// was answering may not have reached the model yet.
func (m *Model) groupStillOpen(group string) bool {
	if group == "" {
		return true
	}
	groups, err := m.store.Groups()
	if err != nil {
		return false
	}
	names := make([]string, len(groups))
	archived := make(map[string]bool, len(groups))
	for i, g := range groups {
		names[i] = g.Name
		archived[g.Name] = g.Archived
	}
	return groupClosure(names, m.sessions)[group] && !store.EffectivelyArchived(archived, group)
}

// agentPick is the one question n asks: which agent starts here.
//
// It is a text box rather than a picker because the answer is almost always
// already known -- the CLI the last spawn used -- and the box opens on it, so
// the whole interaction is n then enter. What makes it worth asking at all is
// the other case: a box is where "codex" can just be typed, without arrowing
// through a list or going to settings to move the default and back again.
//
// The value and the selection are the same thing. Typing filters and snaps the
// selection to the best match; the arrows cycle the selection and write it back
// into the box. So the box always shows what enter would start.
type agentPick struct {
	generation uint64
	input      textinput.Model
	names      []string
	index      int
	// fresh marks the text as put there by this program rather than typed:
	// the prefill, or a name an arrow key wrote. The first character typed
	// against fresh text replaces the whole of it, which is what makes a
	// prefilled box overridable without a backspace per character.
	fresh bool
	// touched marks a box the operator has pressed a key in, after which a
	// late recommendation no longer moves the selection.
	touched bool
	// quotas, recommended and reason are the build chooser's answer, once
	// it lands: each CLI's quota left, the CLI auto would start, and why.
	quotas      map[string]string
	recommended string
	reason      string
	// focus is the row keys go to (pickFocusAgent and on).
	focus int
	// provider and model are the provider and model rows' values (see
	// providerRow.chosen); modelSet says the model was arrowed to rather
	// than taken from the default. defaults are the build chooser's
	// previewed defaults; orderAsked the model orders in flight.
	provider   string
	piProvider string
	model      string
	modelSet   bool
	// rowSearch is what was typed on the provider or model row, matched
	// against that row's choices as it grows. Moving focus clears it.
	rowSearch  string
	defaults   map[string]string
	orderAsked map[string]bool
	// account is the account row's value, "" for auto; accounts are
	// accountsTool's named accounts, ranked, and advice the advisor's
	// reading of each. accountsAsked are the listings in flight or done.
	account       string
	accounts      []string
	accountsTool  string
	advice        map[string]extension.AccountState
	accountsAsked map[string]bool
}

func (m *Model) openAgentPick() {
	names := m.boxNames()
	if len(m.startableOnly(names)) == 0 {
		m.errBar.text = m.noCLIText()
		return
	}
	input := textinput.New()
	input.Prompt = ""
	input.CharLimit = 40
	input.SetWidth(28)
	input.Focus()
	m.agentPick = agentPick{
		generation: m.agentPick.generation + 1, input: input, names: names, fresh: true,
		defaults: m.previewDefaults(names), piProvider: m.lastPiProvider(),
	}
	start := m.lastTool()
	if start == "" {
		start = firstOf(m.startableOnly(names))
	}
	m.setAgentPick(start)
	m.errBar.text = ""
	m.mode = modeAgentPick
}

// lastTool is the CLI the box opens on: the one the last spawn used while it
// is still enabled, and otherwise the settings default. A CLI turned off since
// it was last used is not offered back.
func (m *Model) lastTool() string {
	names := m.enabledToolNames()
	if len(names) == 0 {
		return ""
	}
	last, err := m.store.Setting(lastToolSetting)
	if err != nil {
		m.errBar.text = "reading last tool setting: " + err.Error()
		return m.defaultTool()
	}
	for _, name := range names {
		if name == last {
			return last
		}
	}
	return m.defaultTool()
}

// rememberTool records the CLI a spawn used, so the next box opens on it.
// A store that refuses is surfaced and nothing more: a session that launched
// is not unlaunched over a preference that failed to stick.
func (m *Model) rememberTool(name string) {
	if name == "" || m.store == nil {
		return
	}
	if err := m.queueSetting(lastToolSetting, name); err != nil {
		m.errBar.text = "remembering the last CLI: " + err.Error()
	}
}

// selectAgentPick moves the selection onto a name, leaving it where it was
// when the name is not one of the CLIs on offer.
func (m *Model) selectAgentPick(name string) {
	for i, candidate := range m.agentPick.names {
		if candidate == name {
			m.agentPick.index = i
			return
		}
	}
}

// setAgentPick puts a name in the box and on the selection together, and
// leaves the text fresh so it is still one keystroke from being replaced.
func (m *Model) setAgentPick(name string) {
	m.selectAgentPick(name)
	m.agentPick.input.SetValue(name)
	m.agentPick.input.SetCursor(len(name))
	m.agentPick.fresh = true
}

func (m *Model) agentPickName() string {
	if m.agentPick.index >= 0 && m.agentPick.index < len(m.agentPick.names) {
		return m.agentPick.names[m.agentPick.index]
	}
	return ""
}

// agentPickMatches is the CLIs the typed text still allows -- and every CLI
// while the box still holds text this program put there.
//
// Fresh text is a value, not a filter. Treating it as one would narrow the box
// to the very name it opened on: the alternatives would be invisible in the
// only state the box is ever opened in, which is the state they exist for, and
// the arrows would cycle a list of one and appear dead.
//
// A CLI that cannot start -- not on PATH, or turned off in settings -- is
// never a match; agentPickShown still draws it, disabled.
func (m *Model) agentPickMatches() []string {
	return m.startableOnly(m.agentPickShown())
}

// agentPickShown is what the box draws: the matches plus, grayed, the CLIs
// the same text would match were they able to start.
func (m *Model) agentPickShown() []string {
	if m.agentPick.fresh {
		return m.agentPick.names
	}
	return matchTools(m.agentPick.names, m.agentPick.input.Value())
}

// agentPickDisabled is the drawn CLIs the box cannot start, and so strikes
// through: the ones the PATH lookup did not find and the ones turned off in
// settings. Drawing them is what makes turning a CLI off read as "still there,
// not available" rather than as it disappearing from the board.
func (m *Model) agentPickDisabled() map[string]bool {
	disabled := m.hiddenTools()
	if disabled == nil {
		disabled = map[string]bool{}
	}
	for name, missing := range m.missingTools {
		if missing {
			disabled[name] = true
		}
	}
	return disabled
}

// snapAgentPick keeps the selection on the best match for what has been typed.
// An empty box selects nothing new -- backspacing to empty means they are
// still deciding, not that they asked for the first CLI in the list.
func (m *Model) snapAgentPick() {
	if strings.TrimSpace(m.agentPick.input.Value()) == "" {
		return
	}
	if matches := m.agentPickMatches(); len(matches) > 0 {
		m.selectAgentPick(matches[0])
	}
}

// cycleAgentPick steps the selection through the CLIs the filter allows,
// wrapping at the ends, and writes the new name into the box.
func (m *Model) cycleAgentPick(delta int) {
	matches := m.agentPickMatches()
	if len(matches) == 0 {
		matches = m.startableOnly(m.agentPick.names)
	}
	if len(matches) == 0 {
		return
	}
	at := 0
	current := m.agentPickName()
	for i, name := range matches {
		if name == current {
			at = i
		}
	}
	m.setAgentPick(matches[(at+delta+len(matches))%len(matches)])
}

// replacesFreshText reports whether a keypress should wipe the prefill first.
// Printable text does, because typing over a selected value is what every
// other box that opens on a value does. So does a delete key: on text that
// reads as selected, backspace means "get rid of it", not "trim a character".
func replacesFreshText(msg tea.KeyPressMsg) (wipe, consume bool) {
	switch msg.String() {
	case "backspace", "delete", "ctrl+u", "ctrl+w":
		return true, true
	}
	if msg.Key().Text != "" {
		return true, false
	}
	return false, false
}

func (m *Model) handleAgentPickKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.errBar.text = ""
		m.mode = modeList
		return m, nil
	case "enter":
		return m.submitAgentPick()
	}
	if action, bound := m.action(keymap.ContextList, msg); bound && action == keymap.NewSessionForm {
		return m, m.openFormFromAgentPick()
	}
	m.agentPick.touched = true
	if m.handlePickRowKey(msg) {
		return m, m.pickCmds()
	}
	if m.pickShowsProvider() || m.pickShowsAccount() {
		switch msg.String() {
		case "tab":
			m.movePickFocus(1)
			return m, m.pickCmds()
		case "shift+tab":
			m.movePickFocus(-1)
			return m, m.pickCmds()
		}
	}
	switch msg.String() {
	case "tab", "down", "right":
		m.cycleAgentPick(1)
		m.refitPick()
		return m, m.pickCmds()
	case "shift+tab", "up", "left":
		m.cycleAgentPick(-1)
		m.refitPick()
		return m, m.pickCmds()
	}
	if m.agentPick.fresh {
		if wipe, consume := replacesFreshText(msg); wipe {
			m.agentPick.input.SetValue("")
			m.agentPick.fresh = false
			if consume {
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	m.agentPick.input, cmd = m.agentPick.input.Update(msg)
	m.agentPick.fresh = false
	m.snapAgentPick()
	m.refitPick()
	return m, tea.Batch(cmd, m.pickCmds())
}

func (m *Model) openFormFromAgentPick() tea.Cmd {
	typed := strings.TrimSpace(m.agentPick.input.Value())
	if typed != "" && len(m.agentPickMatches()) == 0 {
		m.errBar.text = m.noMatchText(m.agentPick.names, typed)
		return nil
	}
	return m.openFormFor(m.contextGroup(), m.agentPickName())
}

// submitAgentPick starts the agent the box is showing, or a plain terminal
// when that is the pick -- the same shell T opens. A filter that matches
// nothing refuses rather than launching whatever was selected before it was
// typed, so nobody gets an agent they did not name.
func (m *Model) submitAgentPick() (tea.Model, tea.Cmd) {
	typed := strings.TrimSpace(m.agentPick.input.Value())
	if typed != "" && len(m.agentPickMatches()) == 0 {
		m.errBar.text = m.noMatchText(m.agentPick.names, typed)
		return m, nil
	}
	name := m.agentPickName()
	if name == "" || m.toolMissing(name) {
		m.errBar.text = m.noCLIText()
		m.mode = modeList
		return m, nil
	}
	// A CLI turned off in settings is drawn and can be typed, so this is one
	// refusal that leaves the box open: another CLI is a key away and the
	// setting is what has to change.
	if m.toolHidden(name) {
		m.errBar.text = m.noMatchText(m.agentPick.names, name)
		return m, nil
	}
	m.mode = modeList
	if m.isShell(name) {
		return m.openTerminal()
	}
	// The rows say where the session runs and on what; on a CLI they are
	// not drawn for, the launch takes its defaults as it always did.
	var model, provider string
	if m.pickShowsProvider() {
		model, provider = m.pickModel(), m.pickRow().provider()
	}
	// With a worker to place it on, the launch waits for the workers'
	// loads in the holding box, where the first prompt can be typed while
	// they answer; see pickhost.go and placing.go.
	account := m.pickAccount()
	if request, ok := m.pickHostRequest(name, model, account); ok {
		m.openPlacing(name, "asking the workers how busy they are…")
		return m, m.pickPlaceCmd(pickPlaceMsg{request: request, group: m.contextGroup(), model: model, provider: provider, gen: m.placing.gen})
	}
	return m.spawnInstantWith(name, m.contextGroup(), model, provider, account)
}

// newSessionFromAnywhere lets the list's new-session keys start a session
// from inside any box: the box closes the way esc closes it, then the key does
// what it does on the screen underneath, the form on the list and the CLI box
// in a focused session. The form and the CLI box are already starting one,
// and a key-map capture is waiting for exactly this key to bind it.
func (m *Model) newSessionFromAnywhere(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if action, bound := m.action(keymap.ContextList, msg); !bound ||
		(action != keymap.NewSessionForm && action != keymap.NewSessionPick) {
		return nil, nil, false
	}
	if !m.inBox() || m.mode == modeForm || m.mode == modeAgentPick || m.mode == modePlacing ||
		(m.mode == modeHelp && (m.help.capturing || m.help.clash != nil)) {
		return nil, nil, false
	}
	cmds := m.dismissShortcutBoxes()
	if !m.inBox() {
		_, cmd := m.handleKey(msg)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...), true
}

// killFromAnywhere makes the current screen's kill binding reach the
// session from every screen that is not taking typed text: the list, the
// search field, the hotkey menu, the legend peek, help and the pickers drawn
// over a pane. Each box is closed the way newSessionFromAnywhere closes them,
// and the kill then lands on the focused session or the row under the cursor,
// asking first as it always does. A confirm dialog already up keeps the key.
func (m *Model) killFromAnywhere(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.onReviewsTab() {
		return nil, nil, false
	}
	ctx := keymap.ContextList
	if m.mode == modeFocus || m.mode == modeHeadPane ||
		(m.mode == modeHelp && (m.help.returnMode == modeFocus || m.help.returnMode == modeHeadPane)) ||
		(m.mode == modePanePicker && m.panePicker.fromFocus) {
		ctx = keymap.ContextFocus
	}
	action, bound := m.action(ctx, msg)
	// The default kill chord also works on the list when it has no list binding.
	// Custom focus bindings must not claim unrelated list keys.
	if ctx == keymap.ContextList && !bound && keyName(msg) == "ctrl+x" {
		action, bound = m.action(keymap.ContextFocus, msg)
	}
	if !bound || action != keymap.Archive {
		return nil, nil, false
	}
	// A plain list key stays with the screen it was pressed on: the list's own
	// dispatch already handles it there, and every other screen owns its letters.
	if ctx == keymap.ContextList && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
		return nil, nil, false
	}
	if m.mode == modeForm || m.mode == modeCleared || m.mode == modeGroupForm || m.mode == modeRename ||
		m.mode == modeAgentPick || m.mode == modePlacing || m.mode == modeFork || m.mode == modeMigrate || m.mode == modeConfirmDelete ||
		(m.mode == modeSettings && m.settings.jevPasting) ||
		(m.mode == modeNameSweep && m.nameSweep.sending) ||
		(m.mode == modeHelp && (m.help.capturing || m.help.clash != nil)) ||
		((m.mode == modeExtensionView || m.mode == modeHeadPane) && m.typingInView()) {
		return nil, nil, false
	}
	menu := m.quick
	cmds := m.dismissShortcutBoxes()
	if m.inBox() {
		return m, tea.Batch(cmds...), true
	}
	var cmd tea.Cmd
	if sess, ok := m.selected(); ok && m.mode == modeFocus {
		_, cmd = m.archiveFocused(sess)
	} else {
		_, cmd = m.archiveSelected()
	}
	if m.mode == modeConfirmDelete {
		m.confirm.snippetMenu = menu
	} else {
		m.restoreQuickMode(menu)
	}
	return m, tea.Batch(append(cmds, cmd)...), true
}

// dismissShortcutBoxes uses the regular cancel path for each stacked box.
// A box that remains open keeps the shortcut from acting behind it.
func (m *Model) dismissShortcutBoxes() []tea.Cmd {
	var cmds []tea.Cmd
	for range 4 {
		if !m.inBox() {
			break
		}
		_, cmd := m.handleScreenKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		cmds = append(cmds, cmd)
	}
	return cmds
}

// inBox reports whether something is drawn over the list or the focused
// session and owns the keyboard.
func (m *Model) inBox() bool {
	return (m.mode != modeList && m.mode != modeFocus) ||
		m.searching || m.quick.active || m.legendPeek.visible
}

// tapAgentPickRows makes the CLI names on the given body lines tap targets:
// a tap picks a CLI, and a tap on the picked one starts it, as ↵ would.
func (m *Model) tapAgentPickRows(words map[int]bool) {
	names := m.agentPick.names
	startable := m.agentPickMatches()
	m.tapModalRows(modalRows{words: words, selected: m.agentPick.index,
		at: func(x int, line string) (int, bool) { return wordAt(line, x, names) },
		pick: func(i int) {
			if !slices.Contains(startable, names[i]) {
				m.errBar.text = names[i] + " cannot start here"
				return
			}
			m.agentPick.touched = true
			m.setAgentPick(names[i])
			m.refitPick()
		}})
}
