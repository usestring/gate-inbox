package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A Claude turn its hooks say has stopped, on a pane that does not say so.
//
// settleBackground needs the "1 shell still running" tail to be the last
// thing drawn. Live 2026-12-27, one row read working for twelve minutes after
// its turn ended, until opening the session redrew it, and another for twelve
// hours because Claude had compacted the idle conversation and listed files
// under the tail. The Stop hook and the transcript had it right both times.

// stoppedScreenGrace is how long a screen that reads working must stand
// still under a stopped turn before it is taken for a leftover. A running
// spinner counts seconds, so it never stands this long.
var stoppedScreenGrace = 10 * time.Second

// settleStoppedTurn weighs derived, the pane's reading, against a hook that
// says the turn is over: background while only shells, monitors or MCP calls
// are left, working while an agent runs, and otherwise at rest. drawn is the
// activity region's fingerprint, and ok whether this pass could take one.
func (p *poller) settleStoppedTurn(sess store.Session, pane, hookStatus, derived string, drawn uint64, ok bool, now time.Time) string {
	if p.statusSources[sess.Tool] != hooks.StatusSourceClaude ||
		derived != status.Working || hookStatus != status.Finished && hookStatus != status.Idle {
		delete(p.quietSince, sess.ID)
		if hookStatus != status.Finished || derived != status.Finished && derived != status.Idle {
			return derived
		}
		return p.stoppedTurnRest(sess, derived, false, now)
	}
	if _, settles := p.engine.BackgroundRest(sess.Tool, pane); settles {
		delete(p.quietSince, sess.ID)
		return derived
	}
	tail, busy := p.engine.BusyTail(sess.Tool, pane)
	if busy && !tail || !ok || !p.screenStood(sess.ID, drawn, now) {
		return derived
	}
	rest := hookStatus
	if rest == status.Finished && sess.Acked {
		rest = status.Idle
	}
	return p.stoppedTurnRest(sess, rest, tail, now)
}

// stoppedTurnRest is what a stopped turn reads as: rest, unless the
// transcript or the pane's tail names work still running behind it.
func (p *poller) stoppedTurnRest(sess store.Session, rest string, tail bool, now time.Time) string {
	pending := claudeBackgroundPending(p.background, sess)
	if claudeAgentsPending(p.background, sess) {
		return status.Working
	}
	if len(pending) == 0 && !tail {
		return rest
	}
	age, known := agentsession.ClaudeTranscriptAge(sess.Cwd, sess.AgentSessionID, now)
	if known && age >= status.BackgroundTailTrust {
		return rest
	}
	return status.Background
}

// screenStood reports whether the session's activity region has stayed as it
// is for stoppedScreenGrace.
func (p *poller) screenStood(id string, drawn uint64, now time.Time) bool {
	if previous, seen := p.paneHashes[id]; !seen || previous != drawn {
		delete(p.quietSince, id)
		return false
	}
	since, ok := p.quietSince[id]
	if !ok {
		p.quietSince[id] = now
		since = now
	}
	return now.Sub(since) >= stoppedScreenGrace
}
