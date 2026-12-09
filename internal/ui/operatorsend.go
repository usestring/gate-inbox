package ui

import (
	"errors"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// A send the operator keys -- a snippet, a jev command, a rename request, the
// line that starts an install -- used to run inside Update. SendText pastes,
// waits for the pane to draw the paste and only then presses Enter: 20-250ms
// on an agent pane, and the whole of the second's cap on a pane that draws
// neither the text nor a collapsed-paste label. The board took no keys and
// drew nothing for all of it. The wait itself has to stay (see
// pasteHoldingSubmit), so the send leaves the event loop instead.
//
// The key does on the loop only what reads or writes the model: the
// refusals, the dialog check, and arming the landing, whose offsets must
// predate the paste. The paste, the wait and the Enter go on the session's
// send line and run on a command goroutine. What follows a send -- the
// pane-input note, clearing the ack, the landing's looks, the line on the
// error bar -- runs back on the loop when its operatorSentMsg arrives.
//
// The line keeps one session's sends in the order their keys were pressed.
// The runtime starts each command on a goroutine of its own, in no promised
// order, so two commands that each sent for themselves would race for the
// driver's pane claim and could land the second key's sentence first.
// Instead each key queues its job here, on the loop, and whichever command
// for that session runs first sends every queued job in turn; the others
// wait for their own to finish. Sessions do not wait on each other.
//
// A job runs once. It is taken off the queue under the lock before it runs
// and nothing puts it back: a failed send is reported, never retried, so a
// paste that reached the pane cannot go in twice.
//
// Operator keystrokes typed into a focused pane do not queue here, and so can
// still reach a pane between a queued paste and its Enter -- the race the
// tmux driver already describes for the poller's sends. A snippet that only
// types its text runs on the loop when the line is idle, so the keys the
// operator types to finish it arrive after it.

// sendTextTo and paneAlive are the driver calls the line makes, as seams a
// test swaps for a pane that takes its time.
var (
	sendTextTo = func(driver *tmux.Driver, id, text string) error { return driver.SendText(id, text) }
	paneAlive  = func(driver *tmux.Driver, id string) bool { return driver.Exists(id) }
)

// errPaneGone is a send that found its pane gone when its turn came. Asking is
// a tmux fork, so it is asked on the line rather than in the key.
var errPaneGone = errors.New("the session's pane is gone")

// sendLine holds the operator's sends that have not finished yet, by session.
type sendLine struct {
	mu      sync.Mutex
	queued  map[string][]*lineJob
	pumping map[string]bool
	open    map[*lineJob]bool
}

type lineJob struct {
	send func() error
	done chan struct{}
	err  error
}

func newSendLine() *sendLine {
	return &sendLine{queued: map[string][]*lineJob{}, pumping: map[string]bool{}, open: map[*lineJob]bool{}}
}

// add queues send behind every job already queued for sessID. It is called
// on the event loop, which is what fixes the order.
func (l *sendLine) add(sessID string, send func() error) *lineJob {
	job := &lineJob{send: send, done: make(chan struct{})}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.queued[sessID] = append(l.queued[sessID], job)
	l.open[job] = true
	return job
}

// await runs sessID's queue unless another goroutine already is, then waits
// for job, which may have been run by either.
func (l *sendLine) await(sessID string, job *lineJob) error {
	l.pump(sessID)
	<-job.done
	return job.err
}

// pump sends sessID's queued jobs one at a time, oldest first, until none is
// left. A second pump for the same session returns at once: the first takes
// whatever is queued while it runs.
func (l *sendLine) pump(sessID string) {
	l.mu.Lock()
	if l.pumping[sessID] {
		l.mu.Unlock()
		return
	}
	l.pumping[sessID] = true
	for len(l.queued[sessID]) > 0 {
		job := l.queued[sessID][0]
		l.queued[sessID] = l.queued[sessID][1:]
		l.mu.Unlock()
		job.err = job.send()
		l.mu.Lock()
		delete(l.open, job)
		close(job.done)
	}
	delete(l.queued, sessID)
	delete(l.pumping, sessID)
	l.mu.Unlock()
}

// busy reports whether sessID has a send queued or going out.
func (l *sendLine) busy(sessID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pumping[sessID] || len(l.queued[sessID]) > 0
}

// finish sends whatever is still queued and waits up to within for every
// open job, reporting how many were still out when it stopped waiting. The
// board calls it once the program has quit: a queued job whose command the
// runtime never started is sent here instead, still once, since it leaves
// the queue as it runs whoever runs it.
func (l *sendLine) finish(within time.Duration) int {
	l.mu.Lock()
	var idle []string
	for id := range l.queued {
		if !l.pumping[id] {
			idle = append(idle, id)
		}
	}
	jobs := make([]*lineJob, 0, len(l.open))
	for job := range l.open {
		jobs = append(jobs, job)
	}
	l.mu.Unlock()
	for _, id := range idle {
		go l.pump(id)
	}
	deadline := time.After(within)
	for i, job := range jobs {
		select {
		case <-job.done:
		case <-deadline:
			return countOpen(jobs[i:])
		}
	}
	return 0
}

func countOpen(jobs []*lineJob) int {
	n := 0
	for _, job := range jobs {
		select {
		case <-job.done:
		default:
			n++
		}
	}
	return n
}

// operatorSentMsg carries a send's outcome back to the loop, where settle
// does what follows it.
type operatorSentMsg struct {
	err    error
	settle func(*Model, error) tea.Cmd
}

// queueSend puts send on sessID's line and returns the command that runs it.
// settle runs on the event loop with the send's error once it has finished;
// send runs off it, so it must not touch the model.
func (m *Model) queueSend(sessID string, send func() error, settle func(*Model, error) tea.Cmd) tea.Cmd {
	if m.sends == nil {
		m.sends = newSendLine()
	}
	line := m.sends
	job := line.add(sessID, send)
	return func() tea.Msg {
		return operatorSentMsg{err: line.await(sessID, job), settle: settle}
	}
}

// sendQueued reports whether sessID has an operator send still to finish.
func (m *Model) sendQueued(sessID string) bool {
	return m.sends != nil && m.sends.busy(sessID)
}

// FinishSends gives the operator's sends still out when the program quits
// up to within to reach their panes. A key pressed before quit is a send the
// operator saw acknowledged, so it goes out rather than dying with the
// process. One that does not finish in time is cut off where it stands: a
// paste not yet in the pane is lost, and one in the pane without its Enter
// waits in the composer. Neither is sent again.
func (m *Model) FinishSends(within time.Duration) {
	if m.sends == nil {
		return
	}
	started := time.Now()
	left := m.sends.finish(within)
	if left > 0 {
		logging.Warn("operator sends cut off at exit", "count", left, "waited", within.String())
		return
	}
	if took := time.Since(started); took > time.Millisecond {
		logging.Info("operator sends finished at exit", "took", took.Round(time.Millisecond).String())
	}
}

// sendName is the name an outcome reports a send under: the session's name
// now, since it may have been renamed since the key, and its name at the key
// when the row is gone.
func (m *Model) sendName(sess store.Session) string {
	if now, ok := m.sessionByID(sess.ID); ok {
		return m.displayName(now)
	}
	return m.displayName(sess)
}
