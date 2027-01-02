// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
)

// defaultToolSelection returns enabled tool names with the index of
// the configured default, ready to seed a tool picker.
func (m *Model) defaultToolSelection() ([]string, int) {
	names := m.enabledToolNames()
	current := m.defaultTool()
	index := 0
	for i, name := range names {
		if name == current {
			index = i
		}
	}
	return names, index
}

// toolSettings mirrors the settings the CLI pickers read: the quick-spawn
// default, the CLIs turned off and the order they are offered in. View draws
// from them on every frame, and a settings read there waits on the store's
// one connection for as long as anything else holds it. The settings card is
// the only thing that changes them, through saveToolSetting, so New reads
// them once.
type toolSettings struct {
	defaultTool string
	hidden      string
	order       string
}

// loadToolSettings reads the mirror. A setting it cannot read keeps its
// fallback, and the error says which.
func loadToolSettings(st *store.Store) (toolSettings, error) {
	var out toolSettings
	var errs []error
	for _, setting := range []struct {
		key, label string
		value      *string
	}{
		{defaultToolSetting, "default tool", &out.defaultTool},
		{hiddenToolsSetting, "hidden tools", &out.hidden},
		{toolOrderSetting, "tool order", &out.order},
	} {
		value, err := st.Setting(setting.key)
		if err != nil {
			errs = append(errs, fmt.Errorf("reading %s setting: %w", setting.label, err))
			continue
		}
		*setting.value = value
	}
	return out, errors.Join(errs...)
}

// saveToolSetting writes one of the settings toolSettings mirrors, to the
// store's queue and then the mirror, so the next frame draws what was saved.
func (m *Model) saveToolSetting(key, value string) error {
	if err := m.queueSetting(key, value); err != nil {
		return err
	}
	switch key {
	case defaultToolSetting:
		m.toolSettings.defaultTool = value
	case hiddenToolsSetting:
		m.toolSettings.hidden = value
	case toolOrderSetting:
		m.toolSettings.order = value
	}
	return nil
}

// defaultTool is the CLI quick spawn launches: the settings choice when it
// is still enabled, else the first enabled tool.
func (m *Model) defaultTool() string {
	names := m.enabledToolNames()
	if len(names) == 0 {
		return ""
	}
	if chosen := m.toolSettings.defaultTool; chosen != "" {
		for _, name := range names {
			if name == chosen {
				return chosen
			}
		}
	}
	return names[0]
}

const ownLogin = "own login"

func (s settingsState) launchAccountValue() string {
	if !s.chooserAvailable {
		return "own login (no extension chooses accounts)"
	}
	if s.accountRouting == accounts.Extension {
		return "chosen by extension"
	}
	return ownLogin
}

// hiddenTools returns the set of CLI names the user turned off for new
// sessions. The map is the caller's own: it is parsed fresh on every call.
func (m *Model) hiddenTools() map[string]bool {
	return parseHiddenTools(m.toolSettings.hidden)
}

func parseHiddenTools(raw string) map[string]bool {
	if raw == "" {
		return nil
	}
	hidden := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name != "" {
			hidden[name] = true
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	return hidden
}

func formatHiddenTools(hidden map[string]bool) string {
	if len(hidden) == 0 {
		return ""
	}
	names := make([]string, 0, len(hidden))
	for name, on := range hidden {
		if on {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// storedComfortableRows reads the persisted list density. Compact is the
// default; a stored "comfortable" choice gives every entry a second line.
func storedComfortableRows(st *store.Store) bool {
	chosen, err := st.Setting(listDensitySetting)
	if err != nil {
		return false
	}
	return chosen == "comfortable"
}

// enterFocuses reports which key opens a session where. Enter focuses the
// preview and ctrl+a attaches full screen by default; a stored "attach" choice
// swaps the pair. Cached on the model because the footer reads it every
// frame.
func (m *Model) enterFocuses() bool {
	return m.focusOnEnter
}

// storedFocusOnEnter reads the persisted key choice. A read failure yields
// the default pairing.
func storedFocusOnEnter(st *store.Store) bool {
	chosen, err := st.Setting(focusKeySetting)
	if err != nil {
		return true
	}
	return chosen != "attach"
}

// claudeSetupSwitch reads the Settings half of the Claude Code setup choice:
// the hooks/global-hooks.disabled file the board's setup loop watches, the
// same one `claude-hooks uninstall` writes. The board picks a change up
// within seconds and adds or removes its entries to match.
func (m *Model) claudeSetupSwitch() bool {
	return m.hooks == nil || !m.hooks.GlobalDisabled()
}

func claudeSetupLabel(configOn, on bool) string {
	switch {
	case !configOn:
		return "off in config.toml"
	case on:
		return "automatic"
	}
	return "off: entries removed"
}

// Keep the stored key so existing Skip Inbox Zero preferences carry over.
const skipInboxZeroSetting = "experimental_skip_inbox_zero"

func storedSkipInboxZero(st *store.Store) bool {
	value, err := st.Setting(skipInboxZeroSetting)
	return err == nil && value == "on"
}

func (m *Model) openSettings() {
	if len(m.cfg.Tools) == 0 {
		m.errBar.text = "no tools configured"
		return
	}
	m.errBar.text = ""
	names, index := m.defaultToolSelection()
	routing, err := accounts.Mode(m.store)
	if err != nil {
		m.errBar.text = err.Error()
	}
	// A stored extension mode with no extension to ask refuses every
	// unnamed launch; shown and saved as own, closing settings is the way
	// out.
	chooser := accounts.ChooserAvailable()
	if !chooser && routing == accounts.Extension {
		routing = accounts.Own
	}
	m.settings = settingsState{
		search:               textinput.New(),
		hibernateSensitivity: m.hibernateSensitivity(),
		toolNames:            names,
		toolIndex:            index,
		accountRouting:       routing,
		chooserAvailable:     chooser,
		themeIndex:           themeIndex(current.Name),
		quickCloseSend:       m.quickCloseAfterSend(),
		enterFocuses:         m.enterFocuses(),
		comfortableRows:      m.comfortableRows,
		layout:               normalizeLayout(m.layout),
		sidebar:              normalizeSidebar(m.sidebar),
		palette:              normalizePalette(m.palette),
		glyphs:               normalizeGlyphs(m.glyphs),
		rowDetail:            normalizeRowDetail(m.rowDetail),
		textScroll:           m.textScroll,
		priorityScale:        normalizePriorityScale(m.priorityScale),
		archiveConfirm:       normalizeArchiveConfirm(m.archiveConfirm),
		deleteConfirm:        normalizeConfirmAsk(m.deleteConfirm),
		restartConfirm:       normalizeConfirmAsk(m.restartConfirm),
		reviveConfirm:        normalizeConfirmAsk(m.reviveConfirm),
		listSort:             normalizeListSort(m.listSort),
		listConsistency:      normalizeListConsistency(m.listConsistency),
		chrome:               normalizeChrome(m.chrome),
		leaveMode:            normalizeLeaveMode(m.leaveMode),
		newSessionAgent:      normalizeNewSessionAgent(m.newSessionAgent),
		autoProceed:          m.autoProceed,
		smartTriage:          m.smartTriage,
		triageOrder:          normalizeTriageOrder(m.triageOrder),
		triageContent:        normalizeTriageContent(m.triageContent),
		reviewAutoOpen:       m.reviewAutoOpen,
		triageKeepAlives:     m.triageKeepAlives,
		idleSwitch:           m.idleSwitch,
		confirmLaunches:      m.store.ConfirmLaunches(),
		piAutoMode:           m.store.PiAutoMode(),
		piSkipPermissions:    m.store.PiSkipPermissions(),
		reopenSessions:       m.reopenSessionsMode(),
		outsidePanes:         m.outsidePanesMode(),
		claudeSetup:          m.claudeSetupSwitch(),
		jevAutoSuggest:       m.jevAutoSuggest,
		jevFinishCheck:       m.jevFinishCheck,
		autoPlacement:        m.autoPlacement,
		opencodeStandby:      storedExperiment(m.store, store.OpenCodeStandbySetting),
		readyAgent:           readyagent.Enabled(m.cfg, m.store.ReadyAgentChoice()),
		jevCopyOn:            m.jevCopyOn,
		autoGroupOn:          m.autoGroupOn,
		launchOverlap:        storedExperiment(m.store, store.LaunchOverlapSetting),
		promptSuggest:        m.promptSuggest,
		nextStep:             m.nextStepOn,
		replyAlternatives:    m.replyAlternatives,
		waitForReplies:       m.waitForReplies,
		reviewQueue:          m.reviewQueue,
		ciFeedback:           storedExperiment(m.store, store.CIFeedbackSetting),
		memoryGuard:          storedExperiment(m.store, store.MemoryGuardSetting),
		arrowsStay:           m.arrowsStay,
		snoozeOn:             m.snoozeOn,
		followUpsOn:          m.followUpsOn,
		skipInboxZero:        m.skipInboxZero,
		backdropSync:         storedBackdrop(m.store) == backdropSync,
	}
	m.settings.search.Prompt = ""
	m.settings.search.Placeholder = "Filter settings"
	m.settings.search.CharLimit = 100
	// Settings opens with the filter ready, so typing narrows the list
	// without a key to enter the field first.
	m.settings.search.Focus()
	m.mode = modeSettings
}

// settingsSubpanelOpen reports whether one of Settings' own cards owns the
// keys, leaving the filter to keep whatever it held on the way in.
func (m *Model) settingsSubpanelOpen() bool {
	return m.settings.cliPicker || m.settings.experimentalPicker || m.settings.jevPanel
}

func (m *Model) handleSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.settings.cliPicker {
		return m.handleCLIPickerKey(msg)
	}
	if m.settings.experimentalPicker {
		m.handleExperimentalKey(msg)
		return m, nil
	}
	if m.settings.jevPanel {
		return m.handleJevSettingsKey(msg)
	}
	// The filter is always live: arrows navigate and change a value, enter
	// runs a row's action, and every other key types into the query.
	switch msg.String() {
	case "up":
		m.moveSetting(-1)
	case "down":
		m.moveSetting(1)
	case "left":
		if len(m.matchingSettings()) == 0 {
			return m, nil
		}
		cmd := m.cycleSetting(-1)
		m.selectMatchingSetting()
		return m, cmd
	case "right":
		if len(m.matchingSettings()) == 0 {
			return m, nil
		}
		cmd := m.cycleSetting(1)
		m.selectMatchingSetting()
		return m, cmd
	case "enter":
		if len(m.matchingSettings()) == 0 {
			return m, nil
		}
		switch m.settings.field {
		case settingsFieldJev:
			m.settings.jevPanel = true
			m.settings.jevCursor = 0
			m.loadPiProposals()
			return m, nil
		case settingsFieldExperimental:
			m.settings.experimentalPicker = true
			return m, nil
		case settingsFieldSnippets:
			return m.openSnippetEditor()
		case settingsFieldRestartFlags:
			return m.openRestartFlagEditor()
		case settingsFieldCLIs:
			m.openCLIPicker()
			return m, nil
		case settingsFieldGuide:
			// Saved and closed first: the guide returns to the list rather
			// than to settings, so anything cycled on the way here would
			// otherwise be dropped.
			model, cmd := m.saveAndCloseSettings()
			return model, tea.Batch(cmd, m.openWelcome())
		case settingsFieldKeys:
			// Saved first so anything cycled on the way here survives the
			// detour: the key map returns to settings rather than to the
			// list, so the operator lands back where they left off.
			cmd := m.persistSettings()
			m.openHelp()
			return m, cmd
		}
		return m.saveAndCloseSettings()
	case "esc":
		if m.settings.search.Value() != "" {
			m.settings.search.SetValue("")
			return m, nil
		}
		return m.saveAndCloseSettings()
	default:
		var cmd tea.Cmd
		m.settings.search, cmd = m.settings.search.Update(msg)
		m.selectMatchingSetting()
		return m, cmd
	}
	return m, nil
}

func settingsSection(field int) string {
	switch {
	case field < settingsFieldTool:
		return "Sessions"
	case field < settingsFieldTheme:
		return "Launch & tools"
	case field < settingsFieldAutoProceed:
		return "Board appearance"
	case field < settingsFieldChrome:
		return "Triage"
	case field < settingsFieldJev:
		return "Keyboard & snippets"
	case field < settingsFieldGuide:
		return "Advanced"
	default:
		return "About"
	}
}

func (m *Model) matchingSettings() []int {
	terms := strings.Fields(strings.ToLower(m.settings.search.Value()))
	fields := make([]int, 0, settingsFieldCount)
	if len(terms) == 0 {
		for field := range settingsFieldCount {
			fields = append(fields, field)
		}
		return fields
	}
	for field, row := range m.settingsRows(true) {
		text := strings.ToLower(settingsSection(field) + " " + ansi.Strip(row))
		if field == settingsFieldHibernate {
			text += " memory sensitivity active sessions age"
		}
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(text, term) }) {
			continue
		}
		fields = append(fields, field)
	}
	return fields
}

func (m *Model) selectMatchingSetting() {
	fields := m.matchingSettings()
	if len(fields) > 0 && !slices.Contains(fields, m.settings.field) {
		m.settings.field = fields[0]
	}
}

func (m *Model) moveSetting(step int) {
	fields := m.matchingSettings()
	if len(fields) == 0 {
		return
	}
	index := slices.Index(fields, m.settings.field)
	if index < 0 {
		index = 0
	}
	m.settings.field = fields[(index+step+len(fields))%len(fields)]
}

func (m *Model) saveAndCloseSettings() (tea.Model, tea.Cmd) {
	cmd := m.persistSettings()
	m.loadSnippets()
	if m.snipErr != "" {
		m.errBar.text = "snippets could not be read: " + m.snipErr
	}
	m.loadRestartFlags()
	if m.restartFlagErr != "" {
		m.errBar.text = "restart flags could not be read: " + m.restartFlagErr
	}
	m.rebuildRows()
	m.mode = modeList
	return m, tea.Batch(cmd, m.startActivityTick())
}

// touch records that this visit changed key's row.
func (s *settingsState) touch(key string) {
	if s.touched == nil {
		s.touched = map[string]bool{}
	}
	s.touched[key] = true
}

// keepUnset reports whether saving must leave key unstored: it has no stored
// value and this visit did not change its row. Writing the default shown
// there would turn it into a choice the operator never made, which would
// also skip the notice that default is owed. An unreadable row is written as
// before.
func (m *Model) keepUnset(key string) bool {
	if m.settings.touched[key] || m.store == nil {
		return false
	}
	value, err := m.store.Setting(key)
	return err == nil && value == ""
}

func (m *Model) persistSettings() tea.Cmd {
	// A row showing something other than the board's value was changed;
	// one stepped back to it was too, and is stored as chosen.
	if m.settings.touched[hibernateSensitivitySetting] || m.settings.hibernateSensitivity != m.hibernateSensitivity() {
		if err := m.queueSetting(hibernateSensitivitySetting, m.settings.hibernateSensitivity); err != nil {
			m.errBar.text = err.Error()
		} else {
			m.hibernateSweptAt = time.Time{}
		}
	}
	startPromptSnips := !m.promptSuggest && m.settings.promptSuggest
	if m.settings.accountRouting != "" {
		if err := m.queueSetting(store.AccountRoutingSetting, m.settings.accountRouting); err != nil {
			m.errBar.text = err.Error()
		}
	}
	if len(m.settings.toolNames) > 0 {
		if err := m.saveToolSetting(defaultToolSetting, m.settings.toolNames[m.settings.toolIndex]); err != nil {
			m.errBar.text = err.Error()
		}
	}
	if err := m.queueSetting(m.themeSettingKey(), themes[m.settings.themeIndex].Name); err != nil {
		m.errBar.text = err.Error()
	}
	backdrop := backdropInherit
	if m.settings.backdropSync {
		backdrop = backdropSync
	}
	if err := m.queueSetting(backdropSetting, backdrop); err != nil {
		m.errBar.text = err.Error()
	}
	quickClose := "stay"
	if m.settings.quickCloseSend {
		quickClose = "close"
	}
	if err := m.queueSetting(quickCloseSetting, quickClose); err != nil {
		m.errBar.text = err.Error()
	}
	focusKey := "focus"
	if !m.settings.enterFocuses {
		focusKey = "attach"
	}
	if err := m.queueSetting(focusKeySetting, focusKey); err != nil {
		m.errBar.text = err.Error()
	}
	density := "compact"
	if m.settings.comfortableRows {
		density = "comfortable"
	}
	if err := m.queueSetting(listDensitySetting, density); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(m.layoutSettingKey(), normalizeLayout(m.settings.layout)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(sidebarSetting, sidebarOverride(m.settings.sidebar, m.cfg.Board.Sidebar)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(paletteSetting, normalizePalette(m.settings.palette)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(glyphsSetting, normalizeGlyphs(m.settings.glyphs)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(rowDetailSetting, normalizeRowDetail(m.settings.rowDetail)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(workingActivitySetting, m.settings.textScroll); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(priorityScaleSetting, normalizePriorityScale(m.settings.priorityScale)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(archiveConfirmSetting, normalizeArchiveConfirm(m.settings.archiveConfirm)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(deleteConfirmSetting, normalizeConfirmAsk(m.settings.deleteConfirm)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(restartConfirmSetting, normalizeConfirmAsk(m.settings.restartConfirm)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(reviveConfirmSetting, normalizeConfirmAsk(m.settings.reviveConfirm)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(listSortSetting, normalizeListSort(m.settings.listSort)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(listConsistencySetting, normalizeListConsistency(m.settings.listConsistency)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(chromeSetting, normalizeChrome(m.settings.chrome)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(leaveSetting, normalizeLeaveMode(m.settings.leaveMode)); err != nil {
		m.errBar.text = err.Error()
	}
	if !m.keepUnset(newSessionAgentSetting) {
		if err := m.queueSetting(newSessionAgentSetting, normalizeNewSessionAgent(m.settings.newSessionAgent)); err != nil {
			m.errBar.text = err.Error()
		}
	}
	autoProceed := "off"
	if m.settings.autoProceed {
		autoProceed = "on"
	}
	if err := m.queueSetting(autoProceedSetting, autoProceed); err != nil {
		m.errBar.text = err.Error()
	}
	if m.settings.skipInboxZero != m.skipInboxZero {
		value := "off"
		if m.settings.skipInboxZero {
			value = "on"
		}
		if err := m.queueSetting(skipInboxZeroSetting, value); err != nil {
			m.errBar.text = err.Error()
		} else {
			m.skipInboxZero = m.settings.skipInboxZero
		}
	}
	smartTriage := "off"
	if m.settings.smartTriage {
		smartTriage = "on"
	}
	if err := m.queueSetting(smartTriageSetting, smartTriage); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(triageOrderSetting, normalizeTriageOrder(m.settings.triageOrder)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.saveTriageContent(normalizeTriageContent(m.settings.triageContent)); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(reviewAutoOpenSetting, onOff(m.settings.reviewAutoOpen)); err != nil {
		m.errBar.text = err.Error()
	}
	triageKeepAlives := "off"
	if m.settings.triageKeepAlives {
		triageKeepAlives = "on"
	}
	if err := m.queueSetting(triageKeepAlivesSetting, triageKeepAlives); err != nil {
		m.errBar.text = err.Error()
	}
	idleSwitch := "off"
	if m.settings.idleSwitch {
		idleSwitch = "on"
	}
	if err := m.queueSetting(idleSwitchSetting, idleSwitch); err != nil {
		m.errBar.text = err.Error()
	}
	confirmLaunches := "off"
	if m.settings.confirmLaunches {
		confirmLaunches = "on"
	}
	if err := m.queueSetting(store.ConfirmLaunchesKey, confirmLaunches); err != nil {
		m.errBar.text = err.Error()
	}
	piAutoMode := "off"
	if m.settings.piAutoMode {
		piAutoMode = "on"
	}
	if err := m.queueSetting(store.PiAutoModeKey, piAutoMode); err != nil {
		m.errBar.text = err.Error()
	}
	piSkipPermissions := "off"
	if m.settings.piSkipPermissions {
		piSkipPermissions = "on"
	}
	if err := m.queueSetting(store.PiSkipPermissionsKey, piSkipPermissions); err != nil {
		m.errBar.text = err.Error()
	}
	if err := m.queueSetting(reopenSessionsSetting, normalizeReopenSessions(m.settings.reopenSessions)); err != nil {
		m.errBar.text = err.Error()
	}
	if !m.keepUnset(outsidePanesSetting) {
		if err := m.queueSetting(outsidePanesSetting, normalizeOutsidePanes(m.settings.outsidePanes)); err != nil {
			m.errBar.text = err.Error()
		}
	}
	if m.hooks != nil && m.settings.claudeSetup != m.claudeSetupSwitch() {
		if err := m.hooks.SetGlobalDisabled(!m.settings.claudeSetup); err != nil {
			m.errBar.text = "saving claude code setup: " + err.Error()
		}
	}
	m.persistExperiments()
	m.jevFinishCheck = m.settings.jevFinishCheck
	m.refreshFinishCheckWaits()
	m.autoPlacement = m.settings.autoPlacement
	m.autoGroupOn = m.settings.autoGroupOn
	if m.jevCopyOn != m.settings.jevCopyOn {
		// Either way, what JEV picked before the switch is dropped, and a
		// read still in flight lands on a generation that no longer counts.
		m.jevCopy = jevCopyState{generation: m.jevCopy.generation + 1, busy: m.jevCopy.busy, copying: m.jevCopy.copying}
	}
	m.jevCopyOn = m.settings.jevCopyOn
	var reviews tea.Cmd
	switch {
	case m.settings.reviewQueue && !m.reviewQueue:
		reviews = m.loadReviews()
	case !m.settings.reviewQueue && m.reviewQueue:
		// A read already out must not land if the queue comes back on.
		m.dropReviewLoads()
	}
	m.reviewQueue = m.settings.reviewQueue
	if m.promptSuggest != m.settings.promptSuggest {
		m.promptSnipsSeq++
	}
	m.promptSuggest = m.settings.promptSuggest
	if !m.promptSuggest {
		m.promptSnips = nil
	}
	m.nextStepOn = m.settings.nextStep
	m.replyAlternatives = m.settings.replyAlternatives
	m.waitForReplies = m.settings.waitForReplies
	m.reconcileReplies()
	if !m.nextStepOn {
		m.nextStep = nextStepState{}
	}
	m.jevAutoSuggest = m.settings.jevAutoSuggest
	if !m.promptSuggest || !m.jevAutoSuggest {
		m.promptJev = promptJevState{seq: m.promptJev.seq + 1}
	}
	m.autoProceed = m.settings.autoProceed
	m.smartTriage = m.settings.smartTriage
	m.triageOrder = normalizeTriageOrder(m.settings.triageOrder)
	reviews = tea.Batch(reviews, m.applyTriageContent(m.settings.triageContent))
	m.reviewAutoOpen = m.settings.reviewAutoOpen
	m.triageKeepAlives = m.settings.triageKeepAlives
	m.idleSwitch = m.settings.idleSwitch
	m.focusOnEnter = m.settings.enterFocuses
	m.arrowsStay = storedArrowsStay(m.store)
	m.snoozeOn = m.store.SnoozeEnabled()
	m.followUpsOn = m.store.FollowUpsEnabled()
	m.focusView = storedFocusView(m.store)
	m.comfortableRows = m.settings.comfortableRows
	m.layout = normalizeLayout(m.settings.layout)
	m.sidebar = normalizeSidebar(m.settings.sidebar)
	m.palette = normalizePalette(m.settings.palette)
	m.glyphs = normalizeGlyphs(m.settings.glyphs)
	applyGlyphSet(m.glyphs)
	m.rowDetail = normalizeRowDetail(m.settings.rowDetail)
	m.textScroll = m.settings.textScroll
	m.priorityScale = normalizePriorityScale(m.settings.priorityScale)
	m.archiveConfirm = normalizeArchiveConfirm(m.settings.archiveConfirm)
	m.deleteConfirm = normalizeConfirmAsk(m.settings.deleteConfirm)
	m.restartConfirm = normalizeConfirmAsk(m.settings.restartConfirm)
	m.reviveConfirm = normalizeConfirmAsk(m.settings.reviveConfirm)
	m.listSort = normalizeListSort(m.settings.listSort)
	if m.listConsistency != normalizeListConsistency(m.settings.listConsistency) {
		m.listPositions = nil
	}
	m.listConsistency = normalizeListConsistency(m.settings.listConsistency)
	m.chrome = normalizeChrome(m.settings.chrome)
	m.leaveMode = normalizeLeaveMode(m.settings.leaveMode)
	m.newSessionAgent = normalizeNewSessionAgent(m.settings.newSessionAgent)
	if startPromptSnips {
		return tea.Batch(reviews, m.refreshPromptSnips())
	}
	return reviews
}

func (m *Model) openCLIPicker() {
	names := m.orderedToolNames()
	hidden := make(map[string]bool)
	for name, on := range m.hiddenTools() {
		if on {
			if _, ok := m.cfg.Tools[name]; ok {
				hidden[name] = true
			}
		}
	}
	m.settings.cliPicker = true
	m.settings.cliNames = names
	m.settings.cliHidden = hidden
	m.settings.cliCursor = 0
}

func (m *Model) handleCLIPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	count := len(m.settings.cliNames)
	if count < 1 {
		count = 1
	}
	switch msg.String() {
	case "up", "k":
		m.settings.cliCursor = (m.settings.cliCursor + count - 1) % count
	case "down", "j":
		m.settings.cliCursor = (m.settings.cliCursor + 1) % count
	case "shift+up", "K":
		m.moveCLI(-1)
	case "shift+down", "J":
		m.moveCLI(1)
	case " ", "space":
		if m.settings.cliCursor < len(m.settings.cliNames) {
			m.toggleCLIHidden(m.settings.cliNames[m.settings.cliCursor])
		}
	case "enter":
		if m.settings.cliCursor < len(m.settings.cliNames) {
			m.toggleCLIHidden(m.settings.cliNames[m.settings.cliCursor])
		}
	case "esc":
		if err := m.saveToolSetting(hiddenToolsSetting, formatHiddenTools(m.settings.cliHidden)); err != nil {
			m.errBar.text = err.Error()
		}
		if err := m.saveToolSetting(toolOrderSetting, strings.Join(m.settings.cliNames, ",")); err != nil {
			m.errBar.text = err.Error()
		}
		m.settings.cliPicker = false
		// Refresh the quick-spawn tool list so it matches the new filter.
		names, index := m.defaultToolSelection()
		m.settings.toolNames = names
		m.settings.toolIndex = index
	}
	return m, nil
}

// moveCLI swaps the CLI under the cursor with its neighbour and keeps the
// cursor on it, so holding the key walks one CLI through the list. The ends
// do not wrap: a CLI jumping from last to first reads as a glitch.
func (m *Model) moveCLI(delta int) {
	names := m.settings.cliNames
	from := m.settings.cliCursor
	to := from + delta
	if from < 0 || from >= len(names) || to < 0 || to >= len(names) {
		return
	}
	names[from], names[to] = names[to], names[from]
	m.settings.cliCursor = to
}

// toggleCLIHidden flips visibility for one tool. At least one CLI must stay
// enabled so new sessions still have something to launch.
func (m *Model) toggleCLIHidden(name string) {
	if m.settings.cliHidden == nil {
		m.settings.cliHidden = map[string]bool{}
	}
	if m.settings.cliHidden[name] {
		delete(m.settings.cliHidden, name)
		m.errBar.text = ""
		return
	}
	enabled := 0
	for _, toolName := range m.settings.cliNames {
		if !m.settings.cliHidden[toolName] && !m.isShell(toolName) {
			enabled++
		}
	}
	if enabled <= 1 && !m.isShell(name) {
		m.errBar.text = "keep at least one CLI enabled"
		return
	}
	m.settings.cliHidden[name] = true
	m.errBar.text = ""
}

// cycleSetting steps the focused setting by one. The theme applies as it
// is stepped so the picker doubles as a live preview of the palette. A theme
// step pushes the pane background to tmux, which shells out, so it returns a
// command rather than blocking the update path.
func (m *Model) cycleSetting(step int) tea.Cmd {
	switch m.settings.field {
	case settingsFieldHibernate:
		modes := []string{"low", "balanced", "high", "off"}
		index := slices.Index(modes, sessioncmd.NormalizeHibernateSensitivity(m.settings.hibernateSensitivity))
		m.settings.hibernateSensitivity = modes[(index+step+len(modes))%len(modes)]
		m.settings.touch(hibernateSensitivitySetting)
	case settingsFieldTool:
		count := len(m.settings.toolNames)
		if count == 0 {
			return nil
		}
		m.settings.toolIndex = (m.settings.toolIndex + step + count) % count
	case settingsFieldAccountRouting:
		if !m.settings.chooserAvailable {
			return nil
		}
		if m.settings.accountRouting == accounts.Extension {
			m.settings.accountRouting = accounts.Own
		} else {
			m.settings.accountRouting = accounts.Extension
		}
	case settingsFieldTheme:
		m.settings.themeIndex = (m.settings.themeIndex + step + len(themes)) % len(themes)
		if err := m.queueSetting(m.themeSettingKey(), themes[m.settings.themeIndex].Name); err != nil {
			m.errBar.text = "saving theme: " + err.Error()
			m.settings.themeIndex = themeIndex(current.Name)
			return nil
		}
		applyTheme(themes[m.settings.themeIndex])
		SyncTerminalBackground()
		return m.syncPaneTheme()
	case settingsFieldBackdrop:
		m.settings.backdropSync = !m.settings.backdropSync
		mode := backdropInherit
		if m.settings.backdropSync {
			mode = backdropSync
		}
		// The mode changes what every derived tone is mixed from, so the
		// palette is rebuilt before the terminal and the panes are told
		// where the backdrop now is.
		setBackdropMode(mode)
		SyncTerminalBackground()
		return m.syncPaneTheme()
	case settingsFieldDensity:
		m.settings.comfortableRows = !m.settings.comfortableRows
	case settingsFieldLayout:
		index := 0
		for i, mode := range layoutModes {
			if mode == m.settings.layout {
				index = i
			}
		}
		m.settings.layout = layoutModes[(index+step+len(layoutModes))%len(layoutModes)]
	case settingsFieldSidebar:
		// Applied as it is stepped, the way the palette is: the panel is
		// drawn over the board, so the rail moving behind it is the
		// preview. Only the side changes, not the widths, so the panes
		// keep their size and tmux has nothing to be told.
		m.settings.sidebar = cycleMode(sidebarSides, normalizeSidebar(m.settings.sidebar), step)
		m.sidebar = m.settings.sidebar
	case settingsFieldPalette:
		index := 0
		for i, mode := range paletteModes {
			if mode == m.settings.palette {
				index = i
			}
		}
		// Applied as it is stepped, the way the theme is: the choice is
		// about how the board looks, and the only useful answer is seeing
		// it.
		m.settings.palette = paletteModes[(index+step+len(paletteModes))%len(paletteModes)]
		setPalette(m.settings.palette)
	case settingsFieldGlyphs:
		index := 0
		for i, mode := range glyphsModes {
			if mode == m.settings.glyphs {
				index = i
			}
		}
		// Applied as it is stepped, the way the theme is: the panel is
		// drawn over the board, so the picker doubles as a look at what
		// the marks will be before the choice is saved.
		m.settings.glyphs = glyphsModes[(index+step+len(glyphsModes))%len(glyphsModes)]
		applyGlyphSet(m.settings.glyphs)
	case settingsFieldRowDetail:
		m.settings.rowDetail = cycleMode(rowDetailModes, normalizeRowDetail(m.settings.rowDetail), step)
	case settingsFieldWorkingActivity:
		m.settings.textScroll = cycleMode(textScrollModes, m.settings.textScroll, step)
	case settingsFieldPriorityScale:
		m.settings.priorityScale = cycleMode(priorityScaleModes, normalizePriorityScale(m.settings.priorityScale), step)
	case settingsFieldArchiveConfirm:
		index := 0
		for i, mode := range archiveConfirmModes {
			if mode == m.settings.archiveConfirm {
				index = i
			}
		}
		m.settings.archiveConfirm = archiveConfirmModes[(index+step+len(archiveConfirmModes))%len(archiveConfirmModes)]
	case settingsFieldDeleteConfirm:
		m.settings.deleteConfirm = cycleMode(confirmAskModes, normalizeConfirmAsk(m.settings.deleteConfirm), step)
	case settingsFieldRestartConfirm:
		m.settings.restartConfirm = cycleMode(confirmAskModes, normalizeConfirmAsk(m.settings.restartConfirm), step)
	case settingsFieldReviveConfirm:
		m.settings.reviveConfirm = cycleMode(confirmAskModes, normalizeConfirmAsk(m.settings.reviveConfirm), step)
	case settingsFieldListSort:
		index := 0
		for i, mode := range listSortModes {
			if mode == m.settings.listSort {
				index = i
			}
		}
		m.settings.listSort = listSortModes[(index+step+len(listSortModes))%len(listSortModes)]
	case settingsFieldListConsistency:
		m.settings.listConsistency = cycleMode([]string{listConsistencyConditional, listConsistencyPositional}, normalizeListConsistency(m.settings.listConsistency), step)
	case settingsFieldChrome:
		index := 0
		for i, mode := range chromeModes {
			if mode == m.settings.chrome {
				index = i
			}
		}
		m.settings.chrome = chromeModes[(index+step+len(chromeModes))%len(chromeModes)]
	case settingsFieldNewSessionAgent:
		modes := newSessionAgentModes
		// Auto has nobody to ask in a build with no extension that decides or
		// chooses a CLI.
		if _, ok := autoDecider(); !ok {
			modes = slices.DeleteFunc(slices.Clone(modes), func(mode string) bool { return mode == newSessionAgentAuto })
		}
		index := 0
		for i, mode := range modes {
			if mode == m.settings.newSessionAgent {
				index = i
			}
		}
		m.settings.newSessionAgent = modes[(index+step+len(modes))%len(modes)]
		m.settings.touch(newSessionAgentSetting)
	case settingsFieldLeave:
		index := 0
		for i, mode := range leaveModes {
			if mode == m.settings.leaveMode {
				index = i
			}
		}
		m.settings.leaveMode = leaveModes[(index+step+len(leaveModes))%len(leaveModes)]
	case settingsFieldQuickClose:
		m.settings.quickCloseSend = !m.settings.quickCloseSend
	case settingsFieldFocusKey:
		m.settings.enterFocuses = !m.settings.enterFocuses
	case settingsFieldAutoProceed:
		m.settings.autoProceed = !m.settings.autoProceed
	case settingsFieldInboxZero:
		m.settings.skipInboxZero = !m.settings.skipInboxZero
	case settingsFieldSmartTriage:
		m.settings.smartTriage = !m.settings.smartTriage
	case settingsFieldTriageOrder:
		m.settings.triageOrder = cycleMode(triageOrders, normalizeTriageOrder(m.settings.triageOrder), step)
	case settingsFieldTriageContent:
		m.settings.triageContent = cycleMode(triageContents, normalizeTriageContent(m.settings.triageContent), step)
	case settingsFieldReviewAutoOpen:
		m.settings.reviewAutoOpen = !m.settings.reviewAutoOpen
	case settingsFieldTriageKeepAlives:
		m.settings.triageKeepAlives = !m.settings.triageKeepAlives
	case settingsFieldIdleSwitch:
		m.settings.idleSwitch = !m.settings.idleSwitch
	case settingsFieldConfirmLaunches:
		m.settings.confirmLaunches = !m.settings.confirmLaunches
	case settingsFieldReopenSessions:
		m.settings.reopenSessions = cycleMode(reopenSessionsModes, normalizeReopenSessions(m.settings.reopenSessions), step)
	case settingsFieldOutsidePanes:
		m.settings.outsidePanes = cycleMode(outsidePanesModes, normalizeOutsidePanes(m.settings.outsidePanes), step)
		m.settings.touch(outsidePanesSetting)
	case settingsFieldClaudeSetup:
		// config.toml's false outranks the switch, so stepping it would
		// show a choice the board does not follow.
		if !m.cfg.ClaudeCode.SetupOn() {
			m.errBar.text = "claude code setup is off in config.toml ([claude_code] setup = false)"
			return nil
		}
		m.settings.claudeSetup = !m.settings.claudeSetup
	}
	return nil
}

// cycleMode steps a setting through its values.
func cycleMode(modes []string, current string, step int) string {
	index := 0
	for i, mode := range modes {
		if mode == current {
			index = i
		}
	}
	return modes[(index+step+len(modes))%len(modes)]
}
