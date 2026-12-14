package app

import (
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/singleton"
)

// endWatch names what ended the board for its shutdown line. Bubble Tea turns
// SIGTERM into the same QuitMsg the quit key sends, so without it a board
// killed from outside logs the exit of one the operator quit. It only
// listens: Bubble Tea still acts on every signal, and still drops the ones
// that arrive while a session or editor holds the terminal.
type endWatch struct {
	dir     string
	logDir  string
	sigs    chan os.Signal
	done    chan struct{}
	exited  chan struct{}
	pending atomic.Pointer[signalled]
}

// signalled is a signal the board received and no key has followed.
type signalled struct {
	name      string
	successor int // pid of the start superseding this board; 0 for any other sender
}

func newEndWatch(dir, logDir string) *endWatch {
	return &endWatch{
		dir:    dir,
		logDir: logDir,
		sigs:   make(chan os.Signal, 1),
		done:   make(chan struct{}),
		exited: make(chan struct{}),
	}
}

// start is called just before the program runs: until Bubble Tea has its own
// handler up, a SIGTERM caught here is one nothing acts on.
func (w *endWatch) start() {
	signal.Notify(w.sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		defer close(w.exited)
		for {
			select {
			case <-w.done:
				return
			case sig := <-w.sigs:
				w.note(sig)
			}
		}
	}()
}

// note logs a signal as it lands, so a board a takeover has to SIGKILL still
// leaves a line naming who wanted it gone. Any sender but a takeover, which
// names itself, gets a process table taken: see takeSnapshot.
func (w *endWatch) note(sig os.Signal) {
	got := &signalled{name: "SIGINT"}
	if sig == syscall.SIGTERM {
		got = &signalled{name: "SIGTERM", successor: singleton.Successor(w.dir)}
	}
	snapshot := ""
	if got.successor == 0 {
		snapshot = takeSnapshot(w.logDir, got.name)
	}
	logging.Info("signalled", "signal", got.name, "successor", got.successor, "snapshot", snapshot)
	w.pending.Store(got)
}

// endedBy names a cause the board found itself, rather than a signal, for the
// shutdown line.
func (w *endWatch) endedBy(cause string) {
	w.pending.Store(&signalled{name: cause})
}

// filter forgets a signal once a key arrives. Every quit the board offers is
// a key, so a key after a signal means the signal was one Bubble Tea dropped
// and the operator ended the board. It stops listening at the quit, when
// Bubble Tea's handler comes down too: a board stuck tearing down must still
// die of a SIGTERM rather than have this listener hold it off.
func (w *endWatch) filter(_ tea.Model, msg tea.Msg) tea.Msg {
	switch msg.(type) {
	case tea.KeyMsg:
		w.pending.Store(nil)
	case tea.QuitMsg, tea.InterruptMsg:
		signal.Stop(w.sigs)
	}
	return msg
}

// stop takes the listener down and names what ended the run: a takeover, a
// signal, an error, or the quit key.
func (w *endWatch) stop(runErr error) (cause string, successor int) {
	signal.Stop(w.sigs)
	close(w.done)
	<-w.exited
	// Bubble Tea can quit on a signal before this listener picks it up.
	select {
	case sig := <-w.sigs:
		w.note(sig)
	default:
	}
	switch got := w.pending.Load(); {
	case got != nil && got.successor != 0:
		return "superseded", got.successor
	case got != nil:
		return got.name, 0
	case runErr != nil:
		return "error", 0
	default:
		return "quit key", 0
	}
}
