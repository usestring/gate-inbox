// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/store"
)

const jevAutoSuggestSetting = "experimental_jev_auto_suggest"
const promptSuggestionsSetting = "experimental_prompt_suggestions"
const reviewQueueSetting = store.ReviewQueueSetting
const arrowsStaySetting = "experimental_arrows_stay_in_session"
const replyAlternativesSetting = "experimental_reply_alternatives"
const waitForRepliesSetting = "experimental_wait_for_replies"

// experiment is one opt-in feature on the Experimental card: the setting it
// persists under and the settingsState flag the card toggles.
type experiment struct {
	setting     string
	name        string
	description string
	flag        func(*settingsState) *bool
}

var experiments = []experiment{
	{jevAutoSuggestSetting, "Auto Suggest", "Suggest the next reply in an existing session; rank New Session prompts.\nUses the selected provider in Settings → Classifier; sends bounded text to that service.",
		func(s *settingsState) *bool { return &s.jevAutoSuggest }},
	{promptSuggestionsSetting, "Prompt suggestions", "Reuse recurring prompts in New Session.\nReads local history; sends matches to the selected classifier only with Auto Suggest on.",
		func(s *settingsState) *bool { return &s.promptSuggest }},
	{store.FinishCheckSetting, "Finish check", "Checks whether a Claude session fulfilled its original request.\nSends the opening request and recent turns to the selected classifier.\nCollect-only saves candidates. See [finish_check] in config.toml.",
		func(s *settingsState) *bool { return &s.jevFinishCheck }},
	{jevCopySetting, "Smart copy", "On a key, copy the command, link or value the agent left for you in its last message.\nUses the selected classifier; sends that message to that service.",
		func(s *settingsState) *bool { return &s.jevCopyOn }},
	{autoGroupSetting, "Auto group", "File a session left at the root into the group its task belongs to, a preset or a new one-off group.\nUses the selected classifier; sends its name, directory and first prompt to that service.",
		func(s *settingsState) *bool { return &s.autoGroupOn }},
	{store.LaunchOverlapSetting, "Launch overlap check", "Warn when the first prompt of a new Claude or Codex session looks like active work.\nSends the opening prompt and bounded work descriptions to the selected classifier.",
		func(s *settingsState) *bool { return &s.launchOverlap }},
	{reviewQueueSetting, "Review queue", "Fetch the pull requests you were asked to review on GitHub onto a Reviews tab (]).\nRuns on the ingest key only; [integrations.reviews] sets what counts as an ask.",
		func(s *settingsState) *bool { return &s.reviewQueue }},
	{store.CIFeedbackSetting, "PR CI feedback", "Return failed CI checks to the live agent that opened the pull request.\nAllows up to two repair prompts until CI passes; requires the GitHub integration.",
		func(s *settingsState) *bool { return &s.ciFeedback }},
	{store.MemoryGuardSetting, "Memory guard", "Refuse queued relaunches while macOS reports warning or critical memory pressure.\nCovers account switches, repairs, revives and unpark; new sessions are never refused.",
		func(s *settingsState) *bool { return &s.memoryGuard }},
	{arrowsStaySetting, "Arrows stay in sessions", "Send Left and Right to the focused session at the prompt's edges too.\nOff, Left at the prompt's head and Right at its end go back to the list.",
		func(s *settingsState) *bool { return &s.arrowsStay }},
	{nextStepSetting, "Next step", "On a finished session, suggest the next instruction from its pull request's checks and reviews.\nShown in the hotkey menu; ctrl+y inserts it unsent. Asks no model and fetches nothing.",
		func(s *settingsState) *bool { return &s.nextStep }},
	{store.SnoozeSetting, "Timed snooze", "Snooze a session: a mute that lifts on its own after 1h, 4h or a day, or sooner if it asks or errors.\nAdds the snooze key and mute --for/--until. Off, a snooze already set still lifts on time.",
		func(s *settingsState) *bool { return &s.snoozeOn }},
	{store.FollowUpSetting, "Scheduled follow-ups", "Let a session that only waits on CI, a deploy, a review or a set time schedule a follow-up and hibernate; the board wakes it with its note when the time or condition comes.\nChecks run on the board through gh, with no model. Adds the follow-up keys and the schedule_follow_up tool.",
		func(s *settingsState) *bool { return &s.followUpsOn }},
	{replyAlternativesSetting, "Reply alternatives", "Draft two replies to a finished turn in the Respond menu.\nUses Gemma 3 4B in Ollama on this machine.",
		func(s *settingsState) *bool { return &s.replyAlternatives }},
	{waitForRepliesSetting, "Wait for replies in triage", "Give in-progress reply drafts a moment to finish during automatic triage.\nApplies when Reply alternatives is on.",
		func(s *settingsState) *bool { return &s.waitForReplies }},
	{store.AutoPlacementSetting, "Auto placement", "Start a new session on a less-busy worker automatically.\nCovers an agent's create_session with host auto, the new-session box, the auto quick launch, and the New Session card's suggested destination.\nOff, those start on this machine; naming a worker explicitly still launches there.",
		func(s *settingsState) *bool { return &s.autoPlacement }},
	{store.OpenCodeStandbySetting, "OpenCode standby server", "Keep one OpenCode server warmed for the next session on the default provider, when the machine has spare CPU and such a session was launched in the last 3 hours.\nThat server carries the provider's key for every session it starts, and spends a session's worth of memory while it waits.\nOff, or after 3 quiet hours, each such session cold-starts its own server before its TUI opens.",
		func(s *settingsState) *bool { return &s.opencodeStandby }},
	{store.ReadyAgentSetting, "Ready agent", "Keep one Claude Code and one Codex agent started for the next New Session launch of a CLI used in the last 3 hours, while memory use is under [ready_agent] memory_limit and the CPU is spare.\nA launch takes it only when everything it would start with matches; otherwise it cold-starts.\nEach waiting agent holds about 300 MB.",
		func(s *settingsState) *bool { return &s.readyAgent }},
}

func storedExperiment(st *store.Store, setting string) bool {
	if setting == store.LaunchOverlapSetting {
		return !st.LaunchOverlapSince().IsZero()
	}
	value, err := st.Setting(setting)
	if setting == waitForRepliesSetting || setting == store.ReadyAgentSetting {
		return value != "off"
	}
	return err == nil && store.SwitchOn(setting, value)
}

func storedJevAutoSuggest(st *store.Store) bool { return storedExperiment(st, jevAutoSuggestSetting) }

func storedPromptSuggestions(st *store.Store) bool {
	return storedExperiment(st, promptSuggestionsSetting)
}

func storedReviewQueue(st *store.Store) bool { return storedExperiment(st, reviewQueueSetting) }

func storedArrowsStay(st *store.Store) bool { return storedExperiment(st, arrowsStaySetting) }

func (m *Model) persistExperiments() {
	for _, feature := range experiments {
		if feature.setting == store.LaunchOverlapSetting {
			on, at := *feature.flag(&m.settings), time.Now()
			if err := m.queueWrite(func(st *store.Store) error { return st.SetLaunchOverlap(on, at) }); err != nil {
				m.errBar.text = err.Error()
			}
			continue
		}
		if m.keepUnset(feature.setting) {
			continue
		}
		value := "off"
		if *feature.flag(&m.settings) {
			value = "on"
		}
		if feature.setting == store.ReadyAgentSetting && *feature.flag(&m.settings) == readyagent.Enabled(m.cfg, m.store.ReadyAgentChoice()) {
			// Unchanged: saving the card leaves [ready_agent] enabled in charge.
			continue
		}
		if err := m.queueSetting(feature.setting, value); err != nil {
			m.errBar.text = err.Error()
		}
	}
	if !storedExperiment(m.store, store.CIFeedbackSetting) {
		at := time.Now()
		if err := m.queueWrite(func(st *store.Store) error { return st.CancelCIFeedback(at) }); err != nil {
			m.errBar.text = err.Error()
		}
	}
}

func (m *Model) handleExperimentalKey(msg tea.KeyMsg) {
	count := len(experiments)
	switch msg.String() {
	case "up", "k":
		m.settings.experimentalCursor = (m.settings.experimentalCursor + count - 1) % count
	case "down", "j":
		m.settings.experimentalCursor = (m.settings.experimentalCursor + 1) % count
	case "left", "right", "h", "l", "space", "enter":
		feature := experiments[m.settings.experimentalCursor]
		flag := feature.flag(&m.settings)
		*flag = !*flag
		m.settings.touch(feature.setting)
	case "esc":
		m.settings.experimentalPicker = false
	}
}

func (m *Model) viewExperimentalSettings() string {
	var body strings.Builder
	for i, feature := range experiments {
		cursor, state := "  ", "off"
		if i == m.settings.experimentalCursor {
			cursor = "> "
		}
		if *feature.flag(&m.settings) {
			state = "on"
		}
		fmt.Fprintf(&body, "%s%s  ◂ %s ▸\n", cursor, feature.name, state)
	}
	body.WriteString("\n" + experiments[m.settings.experimentalCursor].description)
	return m.cardFlex("▣ Experimental features", body.String(), [][2]string{{"↑↓", "feature"}, {"←→/↵", "toggle"}, {"esc", "back"}})
}
