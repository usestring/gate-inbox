package ui

import (
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// One question, one row.
//
// A parent that relays its child's dialog puts the same question to the
// operator with its own question tool, then keys their answer into the child
// with answer_session and relay: true. Until it does, both panes show the
// question. parentOwns gave the child's row back to the operator whenever the
// parent was itself waiting on a person, and always for a question headed
// Approval, so the operator met the question twice, a few seconds apart, and
// answering one left the other standing.
//
// The pass now matches the two: a waiting child whose live parent holds a
// pending question carrying every question the child's dialog asks, word for
// word, is held by that parent. Triage shows the parent's row, and its answer
// settles the child when the parent relays it. The hold reaches no further
// than that:
//
//   - A permission prompt, or any dialog with no AskUserQuestion behind it,
//     is never held: answer_session has no keys for it, so it stays on the
//     child's row for the operator.
//   - A dead, archived or unscanned parent holds nothing, so its child's
//     question comes straight back.
//   - Once the parent's copy is answered, the hold lasts heldRelayGrace for
//     the relay to land. A child still waiting after that, or waiting on a
//     later question, is the operator's again.

// heldRelayGrace is how long a child stays folded after its parent's copy of
// its question was last seen pending: long enough for the parent to call
// answer_session once its own dialog closes, short enough that a parent that
// never relays does not bury the child.
const heldRelayGrace = 90 * time.Second

// heldChildAsks maps each waiting child to the spawner whose own pending
// question carries the child's, read off both sessions' pending
// AskUserQuestion calls. It reads asks only for a child and parent that are
// both waiting this pass, which is rare.
func (p *poller) heldChildAsks(sessions []store.Session, passStatus map[string]string) map[string]string {
	byID := make(map[string]store.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	held := map[string]string{}
	for _, child := range sessions {
		spawner := store.TrackerOf(child)
		if spawner == "" || passStatus[child.ID] != status.Waiting {
			continue
		}
		parent, ok := byID[spawner]
		if !ok || passStatus[spawner] != status.Waiting {
			continue
		}
		if relaysQuestions(p.pendingQuestions(parent), p.pendingQuestions(child)) {
			held[child.ID] = spawner
		}
	}
	return held
}

func (p *poller) pendingQuestions(sess store.Session) []convo.AskQuestion {
	target := childAskTarget(sess)
	target.PendingAskFile = p.pendingAskFile(sess)
	return asks.PendingQuestions(target)
}

// relaysQuestions reports whether the parent's pending questions carry every
// question the child is asking, compared with runs of whitespace collapsed:
// a relay copies the text word for word, and a pane or transcript may wrap
// it differently.
func relaysQuestions(parent, child []convo.AskQuestion) bool {
	if len(parent) == 0 || len(child) == 0 {
		return false
	}
	asked := make(map[string]bool, len(parent))
	for _, q := range parent {
		asked[questionKey(q)] = true
	}
	for _, q := range child {
		key := questionKey(q)
		if key == "" || !asked[key] {
			return false
		}
	}
	return true
}

func questionKey(q convo.AskQuestion) string {
	return strings.Join(strings.Fields(q.Question), " ")
}

// noteHeldAsks records a pass's holds. A hold no longer seen is kept for
// heldRelayGrace so the relay has time to land; see parentHolds.
func (m *Model) noteHeldAsks(held map[string]string, now time.Time) {
	if m.heldAsks == nil {
		m.heldAsks = map[string]string{}
	}
	if m.heldSeen == nil {
		m.heldSeen = map[string]time.Time{}
	}
	for child, parent := range held {
		m.heldAsks[child] = parent
		m.heldSeen[child] = now
	}
	for child, seen := range m.heldSeen {
		if _, live := held[child]; !live && now.Sub(seen) > heldRelayGrace {
			delete(m.heldSeen, child)
			delete(m.heldAsks, child)
		}
	}
}

// parentHolds reports whether child's question is one its live parent has
// put to the operator word for word, which makes the parent's row the one
// the operator answers. See the notes at the top of this file.
func (m *Model) parentHolds(child store.Session, now time.Time) bool {
	if child.Status != status.Waiting {
		return false
	}
	spawner := store.TrackerOf(child)
	if spawner == "" || m.heldAsks[child.ID] != spawner {
		return false
	}
	seen := m.heldSeen[child.ID]
	if now.Sub(seen) > heldRelayGrace {
		return false
	}
	// A child that stopped again after the hold was last seen is asking
	// something the parent has not put to anybody.
	if child.LastStatusAt.After(seen) {
		return false
	}
	if m.extAttention[child.ID].NeedsPerson {
		return false
	}
	parent, ok := m.sessionByID(spawner)
	if !ok || parent.Archived || parent.Status == status.Dead {
		return false
	}
	return m.scanSawLive(parent, now)
}
