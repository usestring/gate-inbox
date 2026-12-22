package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/store"
)

// childBackgroundWork says why a finished child must not be ended yet: the
// background tasks its transcript has not heard end, and whether a shell its
// agent started is still running under the pane. Ending the agent ends both,
// and the work and the report it was waiting on with them -- how a child
// with two judge runs going was archived on 2026-10-02, ten minutes after
// its spawner read a finish that was only the turn's.
//
// A session-only timer the child armed counts too, named "timer <id>": it
// lives in the agent's process, so ending the child cancels it, and with it a
// check the child or its spawner was relying on to run later (a child holding
// a one-shot check was archived on 2026-12-14 before it fired).
//
// It is the sweep's own check, asked again just before it ends anything,
// whatever the row's status says: a status read off the pane can be wrong
// for as long as the pane is drawn in a way the rules do not expect.
func childBackgroundWork(tracker *agentsession.Background, sess store.Session, panePID func(string) (int, error), procs agentsession.Procs) (pending []string, shells int) {
	pending = claudeBackgroundPending(tracker, sess)
	for _, id := range claudeArmedTimers(tracker, sess, time.Now()) {
		pending = append(pending, "timer "+id)
	}
	pid, err := panePID(sess.ID)
	if err != nil || pid <= 0 {
		return pending, 0
	}
	return pending, agentsession.ClaudeShellsUnder(pid, procs)
}

// terminalBusy counts the processes directly under a terminal's shell. At its
// prompt the shell has none; a command in the foreground, a shell function
// calling out (a fan-out's countdown sleep) or a background job has one or
// more. Retiring the terminal ends all of them -- how a fan-out script was
// killed mid-countdown on 2026-11-22, ten minutes after its spawner was
// archived.
func terminalBusy(id string, panePID func(string) (int, error), procs agentsession.Procs) int {
	pid, err := panePID(id)
	if err != nil || pid <= 0 {
		return 0
	}
	return agentsession.ChildrenOf(pid, procs)
}

// rowByID is the row for id among rows the sweep copied off the loop.
func rowByID(rows []store.Session, id string) (store.Session, bool) {
	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}
	return store.Session{}, false
}
