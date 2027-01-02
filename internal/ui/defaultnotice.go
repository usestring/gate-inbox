package ui

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/store"
)

// Several defaults act for the operator without being asked: they leave an
// outside pane as it is, send session text to the classifier, pass PR
// reviews back to the session, pick the CLI for a new session and hibernate
// idle ones. An operator who never chose any of that should hear about each
// once, at the moment it first happens, with where to change it -- and then
// not again, the way the tmux config note is raised once per finding
// (tmuxhint.go). A setting the operator has set, to either value, was their
// choice and gets no notice.
//
// A notice is a line on the status bar, not a card: it lands when the default
// acts, which is rarely at startup, so several never queue up in front of the
// list.

// defaultNoticesSeenSetting holds the notices already shown, comma separated.
const defaultNoticesSeenSetting = "default_notices_seen"

const (
	noticeOutsidePanes = "outside_panes"
	noticeClassifier   = "classifier"
	noticePRFeedback   = "pr_feedback"
	noticeAgentAuto    = "new_session_agent"
	noticeHibernate    = "hibernate"
	noticeReadyAgent   = "ready_agent"
)

// noticeSeen reports whether notice has been shown on this board. The set is
// read once and then kept on the model, since a shown notice is queued to the
// store and may not read back at once.
func (m *Model) noticeSeen(notice string) bool {
	if m.noticesSeen == nil {
		m.noticesSeen = map[string]bool{}
		if m.store != nil {
			seen, _ := m.store.Setting(defaultNoticesSeenSetting)
			for _, key := range strings.Split(seen, ",") {
				if key = strings.TrimSpace(key); key != "" {
					m.noticesSeen[key] = true
				}
			}
		}
	}
	return m.noticesSeen[notice]
}

// showNotice puts text on the status bar and records notice as shown.
func (m *Model) showNotice(notice, text string) {
	if err := m.markNoticeShown(notice); err != nil {
		m.errBar.text = "saving a notice as shown: " + err.Error()
		return
	}
	m.reportDone(text)
}

// markNoticeShown records notice as shown, for a caller that puts its own
// text on the status bar. One that can't be saved stays unshown here too, so
// it comes back rather than counting as read on this run only.
func (m *Model) markNoticeShown(notice string) error {
	m.noticeSeen(notice)
	m.noticesSeen[notice] = true
	if m.store == nil {
		return nil
	}
	keys := make([]string, 0, len(m.noticesSeen))
	for key := range m.noticesSeen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if err := m.queueSetting(defaultNoticesSeenSetting, strings.Join(keys, ",")); err != nil {
		delete(m.noticesSeen, notice)
		return err
	}
	return nil
}

// noticeDue reports whether the default behind notice is acting for the first
// time for an operator who never set it. set is whether they did.
func (m *Model) noticeDue(notice string, set bool) bool {
	return !set && m.store != nil && !m.noticeSeen(notice)
}

// noteDefault shows text once, when noticeDue.
func (m *Model) noteDefault(notice string, set bool, text string) {
	if m.noticeDue(notice, set) {
		m.showNotice(notice, text)
	}
}

// settingSet reports whether the operator stored a value for key. An
// unreadable row counts as set: a notice repeated on every start because the
// store could not say is worse than one never shown.
func (m *Model) settingSet(key string) bool {
	if m.store == nil {
		return true
	}
	value, err := m.store.Setting(key)
	return err != nil || value != ""
}

// settingsKey is where every notice points: the key that opens Settings.
func (m *Model) settingsKey() string {
	return m.keyFor(keymap.ContextList, keymap.Settings)
}

// classifierWaiting reports whether setting is on only because it ships on
// and the classifier notice has not been read yet. An unreadable setting
// counts as waiting: no session text goes out on a guess.
func (m *Model) classifierWaiting(setting string) bool {
	if m.store == nil {
		return false
	}
	value, err := m.store.Setting(setting)
	if err != nil {
		return true
	}
	return value == "" && !m.noticeSeen(noticeClassifier)
}

// classifierHeld reports whether a send to the classifier that setting would
// make must wait, and puts the notice up while it does. A switch the operator
// turned on sends at once. One on only because it ships on sends nothing
// until a key has been pressed with the notice on screen (ackClassifierNotice):
// a notice nobody was there to read, or one another toast covered, holds the
// text back. A key the operator pressed puts it up at once; the finish check
// only over an empty status bar, so it waits out another toast, not hides it.
func (m *Model) classifierHeld(setting string, background bool) bool {
	if !m.classifierWaiting(setting) {
		return false
	}
	if m.classifierNotice == "" || !background || m.errBar.text == "" {
		m.classifierNotice = m.classifierNoticeText()
		m.reportDone(m.classifierNotice)
	}
	return true
}

// ackClassifierNotice runs on every key press, before the key acts: a press
// while the classifier notice is on screen records it as read and lets the
// held sends go, the press itself included. If that can't be saved the notice
// stays unread, so it is shown again, on this run and after a restart.
func (m *Model) ackClassifierNotice() {
	if m.classifierNotice == "" || m.errBar.text != m.classifierNotice || !m.classifierNoticeOnScreen() {
		return
	}
	if err := m.markNoticeShown(noticeClassifier); err != nil {
		m.errBar.text = "saving a notice as shown: " + err.Error()
		return
	}
	m.classifierNotice = ""
	m.refreshFinishCheckWaits()
}

// classifierNoticeOnScreen is whether the status line is drawn and carries
// the notice: the list and a focused pane draw it, and a scrolled pane or a
// resize hint can take its place.
func (m *Model) classifierNoticeOnScreen() bool {
	if m.mode != modeList && m.mode != modeFocus {
		return false
	}
	return strings.Contains(ansi.Strip(m.statusLine()), m.classifierNotice)
}

// refreshFinishCheckWaits caches whether the finish check is waiting on its
// notice, for finishHoldActive, which the view reads too often for a store
// read. It is set at start, on a Settings save and when the notice is read.
func (m *Model) refreshFinishCheckWaits() {
	m.finishCheckWaits = m.jevFinishCheck && m.classifierWaiting(store.FinishCheckSetting)
}

// classifierNoticeText names the switches on only by default, since those are
// the ones the notice is for.
func (m *Model) classifierNoticeText() string {
	var features []string
	if m.jevFinishCheck && !m.settingSet(store.FinishCheckSetting) {
		features = append(features, "the finish check")
	}
	if m.jevCopyOn && !m.settingSet(jevCopySetting) {
		features = append(features, "smart copy")
	}
	subject := strings.Join(features, " and ")
	if subject == "" {
		subject = "this"
	}
	verb := "sends"
	if len(features) > 1 {
		verb = "send"
	}
	return fmt.Sprintf("%s %s session text to %s · %s → Experimental features turns %s off",
		upperFirst(subject), verb, m.classifierProvider().Name(), m.settingsKey(), plural(len(features), "it", "them"))
}

// prFeedbackActs reports whether a PR refresh carries something PR feedback
// passes back to its session: a human review or a merge conflict.
func prFeedbackActs(prs map[string]forge.PR) bool {
	for _, pr := range prs {
		if pr.Feedback != nil && (len(pr.Feedback.Reviews) > 0 || pr.Feedback.Mergeability == "CONFLICTING") {
			return true
		}
	}
	return false
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// watchPRFeedback marks the PR refreshes that carry feedback while
// pr_feedback is on only because it ships on, for notePRFeedback. The
// refresh runs on the tracker's goroutine, so it sets an atomic flag the
// event loop reads.
func (m *Model) watchPRFeedback() {
	if m.work == nil || m.work.OnPRRefresh == nil || m.cfg.Work.PRFeedback != nil {
		return
	}
	next := m.work.OnPRRefresh
	acted := new(atomic.Bool)
	m.prFeedbackActed = acted
	m.work.OnPRRefresh = func(prs map[string]forge.PR) {
		next(prs)
		if prFeedbackActs(prs) {
			acted.Store(true)
		}
	}
}

// notePRFeedback raises the PR feedback notice once a refresh has carried
// some. There is no Settings row for it, so it names the config line.
func (m *Model) notePRFeedback() {
	if m.prFeedbackActed == nil || !m.prFeedbackActed.Load() {
		return
	}
	m.noteDefault(noticePRFeedback, false,
		"Reviews and merge conflicts on a session's PR are passed back to that session · pr_feedback = false under [work] in config.toml stops it")
}

// noteAutoAgent raises the automatic agent choice notice the first time the
// board picks a new session's CLI for an operator who never set
// new_session_agent. The launch's own line, when it left one, says why that
// CLI and where it started, so the hint is added to it rather than
// replacing it.
func (m *Model) noteAutoAgent(name string) {
	text := fmt.Sprintf("The board picked %s for this session", name)
	if m.errBar.worked() && m.errBar.text != "" {
		text = m.errBar.text
	}
	m.noteDefault(noticeAgentAuto, m.settingSet(newSessionAgentSetting),
		text+" · "+m.settingsKey()+" → new session agent lets you pick each time")
}

// noteAutoLanding raises the automatic agent notice once a launch the board
// chose a CLI for has landed and focused its session.
func (m *Model) noteAutoLanding(run instantSpawnRun) {
	if run.gen == 0 || run.gen != m.autoNoticeGen {
		return
	}
	m.autoNoticeGen = 0
	m.noteAutoAgent(run.toolName)
}

// noteReadyAgent raises the ready agent notice once the warmer, which runs
// beside the model, has left one waiting for an operator who never set
// ready_agent in Settings or config.toml. The record file is the only sign
// of it here, and is read only while the notice is due.
func (m *Model) noteReadyAgent() {
	set := m.settingSet(store.ReadyAgentSetting) || m.cfg.ReadyAgent.Enabled != nil
	if m.hooks == nil || !m.noticeDue(noticeReadyAgent, set) {
		return
	}
	for _, kind := range []string{readyagent.ToolClaude, readyagent.ToolCodex} {
		if _, ok := readyagent.Peek(m.hooks.ConfigDir(), kind); ok {
			m.showNotice(noticeReadyAgent, fmt.Sprintf(
				"One Claude Code and one Codex agent are kept started while memory is spare, so New Session opens at once; each holds about 300 MB · %s → Experimental features → Ready agent turns it off",
				m.settingsKey()))
			return
		}
	}
}
