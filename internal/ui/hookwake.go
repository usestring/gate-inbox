package ui

import (
	"os"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// A session's hooks say the moment its turn ends or it stops on a dialog, by
// appending a line to its log, but only a pass reads the log, so the board
// heard at the next tick. Everything that follows a rest waited on that tick:
// the row and its alert, a spawner's wait_for_session, a message held while
// the agent was busy.
//
// The watch stats each log the pass reads a few times a second and asks for
// a pass when one has grown by a line that is not working (hooks.Rested). A
// working line, nearly every line a session writes, is left to the tick, and
// so is one the board wrote itself. Each line asks once, so a session at rest
// costs one pass, never a pass per look (#520).

// hookWakeEvery paces the look. A var so a test can shorten it.
var hookWakeEvery = 150 * time.Millisecond

// hookLog is one session's hook log, as the pass hands it to the watch.
type hookLog struct{ id, path string }

// startHookWake starts the watch. A board with no hook manager has no logs.
func (p *poller) startHookWake() {
	if p.hooks == nil {
		return
	}
	go p.watchHooks(hookWakeEvery, nil)
}

// publishHookLogs hands the watch the logs the pass read, when they are not
// the ones it was last handed. It runs under runMu, as hookCursor's writers
// do.
func (p *poller) publishHookLogs() {
	if p.hooks == nil {
		return
	}
	if old := p.hookLogs.Load(); old != nil && len(*old) == len(p.hookCursor) {
		same := true
		for _, log := range *old {
			if _, ok := p.hookCursor[log.id]; !ok {
				same = false
				break
			}
		}
		if same {
			return
		}
	}
	logs := make([]hookLog, 0, len(p.hookCursor))
	for id := range p.hookCursor {
		logs = append(logs, hookLog{id: id, path: p.hooks.StatusFile(id)})
	}
	p.hookLogs.Store(&logs)
}

// watchHooks asks for a pass each time a look finds a log grown by a rest
// since the last look. It returns when stop closes.
func (p *poller) watchHooks(every time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var w hookWatch
	defer w.close()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		if p.lookHooks(&w) {
			p.requestRefresh(causeHook)
		}
	}
}

// hookWatch is the logs the watch holds open. A look at a held log is an
// fstat, a fraction of the cost of a stat by path and with nothing to
// allocate, and it runs for every log several times a second.
type hookWatch struct {
	watched *[]hookLog
	held    map[string]*heldLog
}

// heldLog is one open log and where the watch last found it ending.
type heldLog struct {
	file *os.File
	fd   int
	end  int64
}

// lookHooks reports whether a log has grown by a rest since the last look. A
// log's first look only records where it ends: what came before is the
// pass's to read.
func (p *poller) lookHooks(w *hookWatch) bool {
	logs := p.hookLogs.Load()
	if logs == nil {
		return false
	}
	if logs != w.watched {
		w.keepOnly(*logs)
		w.watched = logs
	}
	rested := false
	for _, log := range *logs {
		held := w.held[log.id]
		if held == nil {
			w.open(log)
			continue
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(held.fd, &st); err != nil || st.Nlink == 0 {
			// The log was removed. A look after it is written again opens
			// the new one.
			w.drop(log.id)
			continue
		}
		if st.Size <= held.end {
			held.end = st.Size
			continue
		}
		events, next, ok := p.hooks.Events(log.id, held.end)
		if !ok {
			w.drop(log.id)
			continue
		}
		held.end = next
		if hooks.Rested(events) {
			rested = true
		}
	}
	return rested
}

// open holds log and records where it ends. A log that is not there yet is
// tried again on the next look.
func (w *hookWatch) open(log hookLog) {
	file, err := os.Open(log.path)
	if err != nil {
		return
	}
	held := &heldLog{file: file, fd: int(file.Fd())}
	var st syscall.Stat_t
	if err := syscall.Fstat(held.fd, &st); err != nil {
		file.Close()
		return
	}
	held.end = st.Size
	if w.held == nil {
		w.held = map[string]*heldLog{}
	}
	w.held[log.id] = held
}

// keepOnly closes every held log that is not in logs.
func (w *hookWatch) keepOnly(logs []hookLog) {
	live := make(map[string]bool, len(logs))
	for _, log := range logs {
		live[log.id] = true
	}
	for id := range w.held {
		if !live[id] {
			w.drop(id)
		}
	}
}

func (w *hookWatch) drop(id string) {
	if held := w.held[id]; held != nil {
		held.file.Close()
		delete(w.held, id)
	}
}

func (w *hookWatch) close() {
	for id := range w.held {
		w.drop(id)
	}
}
