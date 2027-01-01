package ui

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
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
// text on the status bar.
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
	return m.queueSetting(defaultNoticesSeenSetting, strings.Join(keys, ","))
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

// classifierHeld reports whether a send to the classifier that setting would
// make must wait. A switch the operator turned on sends at once. One that is
// on only because it ships on holds its first send and raises the notice
// instead, so no session text leaves before the operator has read where it
// goes; background is for the finish check, which also waits out the notice
// so the operator has time to turn it off before it asks about anything.
// The copy key sends on the next press: the operator asked for that one.
func (m *Model) classifierHeld(setting string, background bool) bool {
	if m.store == nil {
		return false
	}
	value, err := m.store.Setting(setting)
	if err != nil {
		return true
	}
	if value != "" {
		return false
	}
	if !m.noticeSeen(noticeClassifier) {
		m.showNotice(noticeClassifier, m.classifierNoticeText())
		m.classifierNoticeUntil = m.now().Add(adoptOfferFor)
		return true
	}
	return background && m.now().Before(m.classifierNoticeUntil)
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
	return fmt.Sprintf("%s sends session text to %s · %s → Experimental features turns %s off",
		upperFirst(subject), m.classifierProvider().Name(), m.settingsKey(), plural(len(features), "it", "them"))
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
// new_session_agent.
func (m *Model) noteAutoAgent(name string) {
	m.noteDefault(noticeAgentAuto, m.settingSet(newSessionAgentSetting),
		fmt.Sprintf("The board picked %s for this session · %s → new session agent lets you pick each time", name, m.settingsKey()))
}
