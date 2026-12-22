// Package presence records when the operator was at the machine and when
// each dialog was up, looked at and answered, so the time an agent waits on a
// gate can be counted in minutes someone could have answered it. Wall-clock
// wait counts nights, meetings and lunch as the operator's delay.
//
// It records timestamps only. Board input arrives here as the fact that a key
// or click happened; what was typed never reaches this package, and the
// machine-wide signal is the system's idle time, not its input.
package presence

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	// sampleEvery is how often the machine's idle time is read and the open
	// stretch saved.
	sampleEvery = 30 * time.Second
	// awayAfter is how long without input closes a stretch: long enough to
	// read a dialog without touching anything, short of a coffee break.
	awayAfter = 3 * time.Minute
	// queueSize bounds the dialog events waiting for the writer. A writer
	// stuck on a busy database drops events rather than hold up the poll
	// loop that hands them over.
	queueSize = 256
)

// Writer is the store's slice the recorder writes through.
type Writer interface {
	SavePresence(started, ended time.Time, source string) error
	DialogUp(id string, at time.Time) error
	DialogViewed(id string, at time.Time) error
	DialogCleared(id string, at time.Time) error
	OpenDialogs() (map[string]bool, error)
}

type eventKind int

const (
	dialogUp eventKind = iota
	dialogViewed
	dialogCleared
	// dialogPass squares the open dialogs with a poll pass's sessions, for
	// status writes no transition announced (see Pass).
	dialogPass
)

type event struct {
	kind eventKind
	id   string
	at   time.Time
	// waiting is a dialogPass's sessions reading waiting, first whether it
	// is the board's first pass, and viewing the session shown when it was
	// queued, so a look after the pass is written by its own view event.
	waiting map[string]bool
	first   bool
	viewing string
}

// Recorder is a board observer that writes presence and dialog views. Its
// observer methods only queue work: the poll loop and the update loop call
// them and must not wait on the database.
type Recorder struct {
	w         Writer
	idle      func() (time.Duration, bool)
	now       func() time.Time
	every     time.Duration
	events    chan event
	lastTouch atomic.Int64
	// viewing is the session the operator's board shows right now, "" for
	// none, so a dialog that comes up on the pane they are looking at counts
	// as seen from the start.
	viewing atomic.Pointer[string]
	// selected is the session the list's preview was last reported showing,
	// which the list's view events leave out, and inList and visible where the
	// last view event put the operator. Only View and Previewing touch them,
	// on the board's update loop.
	selected        string
	inList, visible bool
	// passed is set once the first poll pass has been handed over.
	passed atomic.Bool
	// unsaved is each session's dialog writes that failed, in order, so a
	// write the database refused is retried rather than lost. Only run's
	// goroutine touches it.
	unsaved map[string][]event
	// heldStretches is closed stretches whose last save failed, kept for the
	// next sample to retry. Only run's goroutine touches it.
	heldStretches []stretch
	stop          chan struct{}
	done          chan struct{}
	once          sync.Once
}

// Start begins recording to w until Stop.
func Start(w Writer) *Recorder {
	r := newRecorder(w, machineIdle, time.Now, sampleEvery)
	go r.run()
	return r
}

func newRecorder(w Writer, idle func() (time.Duration, bool), now func() time.Time, every time.Duration) *Recorder {
	r := &Recorder{
		w:       w,
		idle:    idle,
		now:     now,
		every:   every,
		events:  make(chan event, queueSize),
		unsaved: map[string][]event{},
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	empty := ""
	r.viewing.Store(&empty)
	return r
}

// Stop saves the open stretch and what is queued, then returns.
func (r *Recorder) Stop() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

func (r *Recorder) touch(at time.Time) {
	if at.IsZero() {
		at = r.now()
	}
	for {
		old := r.lastTouch.Load()
		if at.UnixNano() <= old || r.lastTouch.CompareAndSwap(old, at.UnixNano()) {
			return
		}
	}
}

func (r *Recorder) queue(e event) {
	select {
	case r.events <- e:
	default:
		logging.Warn("presence: dropped a dialog event; the writer is behind", "session", e.id)
	}
}

// Transition is a stored status change: into waiting opens a dialog, out of
// it closes one.
func (r *Recorder) Transition(id, from, to string, at time.Time) {
	switch {
	case to == status.Waiting && from != status.Waiting:
		r.queue(event{kind: dialogUp, id: id, at: at})
		if *r.viewing.Load() == id {
			r.queue(event{kind: dialogViewed, id: id, at: at})
		}
	case from == status.Waiting && to != status.Waiting:
		r.queue(event{kind: dialogCleared, id: id, at: at})
	}
}

// Pass is a finished poll pass. Transitions cover only the moves the poller
// derives itself; a status written elsewhere (a pinned status, a kill) makes
// none, so each pass's sessions are the record of which dialogs are up. The
// first pass carries those already up when the board started: they are
// restored as open and unseen, with nothing written, since when they came up
// is not known.
func (r *Recorder) Pass(at time.Time, sessions []store.Session, _ map[string]priority.Tier, _ map[string]store.Sizing, _ func(string) (extension.SessionUsage, bool)) {
	waiting := map[string]bool{}
	for _, s := range sessions {
		if s.Status == status.Waiting && !s.Archived {
			waiting[s.ID] = true
		}
	}
	r.queue(event{kind: dialogPass, at: at, waiting: waiting, first: !r.passed.Swap(true), viewing: *r.viewing.Load()})
}

// Operator is the operator handing a session something from the board.
func (r *Recorder) Operator(extension.OperatorInput) { r.touch(time.Time{}) }

// PaneInput is a key or paste reaching a session's pane. Only that it
// happened is kept.
func (r *Recorder) PaneInput(extension.PaneInput) { r.touch(time.Time{}) }

// BoardInput is a key, paste, click or wheel scroll the board took,
// including one typed into a search or a field, which no view event reports.
func (r *Recorder) BoardInput(at time.Time) { r.touch(at) }

// Previewing is the session whose pane the list shows, whatever put it there:
// a key, a filter or rebuild that moved the selection by itself, or the
// preview coming back into view. It is "" while no pane is drawn beside the
// list, as in a one-panel layout or a full-screen view.
func (r *Recorder) Previewing(id string, at time.Time) {
	r.selected = id
	if r.inList {
		r.show(id, r.visible, at)
	}
}

// View is the operator moving about the board. A session focused, attached
// or under the cursor while the board is on screen counts as looked at.
func (r *Recorder) View(ev extension.ViewEvent) {
	r.touch(ev.At)
	r.inList, r.visible = ev.Place == extension.ViewList, ev.Visible
	shown := ev.SessionID
	if r.inList {
		// A list event names the session under the cursor, which is not
		// on screen when the list has no preview beside it; Previewing
		// says which pane, if any, is.
		shown = r.selected
	}
	r.show(shown, ev.Visible, ev.At)
}

// show is the board showing session id, or nothing when it is off screen.
func (r *Recorder) show(id string, visible bool, at time.Time) {
	if !visible {
		id = ""
	}
	// Only a move onto another session can be a first look; holding still
	// on one queues nothing, so the queue keeps room for transitions.
	if prev := r.viewing.Swap(&id); id != "" && *prev != id {
		if at.IsZero() {
			at = r.now()
		}
		r.queue(event{kind: dialogViewed, id: id, at: at})
	}
}

// stretch is the stretch of activity being recorded. dirty is set while its
// latest extent is unsaved.
type stretch struct {
	start, end time.Time
	source     string
	dirty      bool
}

func (r *Recorder) run() {
	defer close(r.done)
	ticker := time.NewTicker(r.every)
	defer ticker.Stop()
	// open is each session with a dialog up, and whether it has been seen,
	// so a cursor sweeping the list writes only first looks. It starts from
	// the dialogs an earlier board left unanswered, so the first pass closes
	// those whose session moved on while no board was running.
	open, err := r.w.OpenDialogs()
	if err != nil {
		logging.Warn("presence: open dialogs not loaded", logging.Err(err))
		open = map[string]bool{}
	}
	var cur *stretch
	for {
		select {
		case e := <-r.events:
			r.apply(e, open)
		case <-ticker.C:
			cur = r.sample(cur)
		case <-r.stop:
			for {
				select {
				case e := <-r.events:
					r.apply(e, open)
				default:
					for id := range r.unsaved {
						if !r.retry(id, open) {
							logging.Warn("presence: dialog view not saved before exit", "session", id)
						}
					}
					if cur := r.sample(cur); (cur != nil && cur.dirty) || len(r.heldStretches) > 0 {
						logging.Warn("presence: stretch not saved before exit")
					}
					return
				}
			}
		}
	}
}

// maxUnsaved bounds the writes held for one session while the database
// refuses them.
const maxUnsaved = 16

// apply writes e once the session's earlier failed writes are saved, keeping
// the order they happened in; one that cannot be written yet is held for the
// next pass to retry.
func (r *Recorder) apply(e event, open map[string]bool) {
	if e.kind == dialogPass {
		r.reconcile(e, open)
		return
	}
	if r.retry(e.id, open) && r.write(e, open) {
		return
	}
	if len(r.unsaved[e.id]) >= maxUnsaved {
		logging.Warn("presence: dropped a dialog event; the database keeps refusing it", "session", e.id)
		return
	}
	r.unsaved[e.id] = append(r.unsaved[e.id], e)
}

// retry writes the session's held events in order, stopping at the first
// that still fails, and reports whether none are left.
func (r *Recorder) retry(id string, open map[string]bool) bool {
	for len(r.unsaved[id]) > 0 {
		if !r.write(r.unsaved[id][0], open) {
			return false
		}
		r.unsaved[id] = r.unsaved[id][1:]
	}
	delete(r.unsaved, id)
	return true
}

// write saves one dialog event and only then updates open, so a dialog the
// database never recorded is not tracked as up, seen or gone.
func (r *Recorder) write(e event, open map[string]bool) bool {
	var err error
	switch e.kind {
	case dialogUp:
		if err = r.w.DialogUp(e.id, e.at); err == nil {
			open[e.id] = false
		}
	case dialogViewed:
		if seen, ok := open[e.id]; !ok || seen {
			return true
		}
		if err = r.w.DialogViewed(e.id, e.at); err == nil {
			open[e.id] = true
		}
	case dialogCleared:
		if err = r.w.DialogCleared(e.id, e.at); err == nil {
			delete(open, e.id)
		}
	}
	if err != nil {
		logging.Warn("presence: dialog view not saved", "session", e.id, logging.Err(err))
		return false
	}
	return true
}

// reconcile retries held writes, then opens a dialog for each session the
// pass found waiting that has none, and closes each open one the pass did not
// find waiting. A session with writes still held is left to them.
func (r *Recorder) reconcile(e event, open map[string]bool) {
	for id := range r.unsaved {
		r.retry(id, open)
	}
	for id := range e.waiting {
		if _, ok := open[id]; ok || len(r.unsaved[id]) > 0 {
			continue
		}
		if e.first {
			open[id] = false
			continue
		}
		r.apply(event{kind: dialogUp, id: id, at: e.at}, open)
		if e.viewing == id {
			r.apply(event{kind: dialogViewed, id: id, at: e.at}, open)
		}
	}
	for id := range open {
		if !e.waiting[id] && len(r.unsaved[id]) == 0 {
			r.apply(event{kind: dialogCleared, id: id, at: e.at}, open)
		}
	}
}

// sample reads when the operator last did anything and extends, opens or
// closes the stretch it belongs to, saving it while open. A save that fails
// is retried on later samples, whether or not new input arrives.
func (r *Recorder) sample(cur *stretch) *stretch {
	for len(r.heldStretches) > 0 && r.save(r.heldStretches[0]) {
		r.heldStretches = r.heldStretches[1:]
	}
	now := r.now()
	last := time.Unix(0, r.lastTouch.Load())
	source := "board"
	if idle, ok := r.idle(); ok {
		source = "machine"
		if t := now.Add(-idle); t.After(last) {
			last = t
		}
	}
	if (r.lastTouch.Load() == 0 && source == "board") || now.Sub(last) > awayAfter {
		r.hold(cur)
		return nil
	}
	if cur == nil || last.Sub(cur.end) > awayAfter {
		r.hold(cur)
		cur = &stretch{start: last, end: last, source: source}
	} else if last.After(cur.end) {
		cur.end = last
	} else if !cur.dirty {
		return cur
	}
	cur.source = source
	cur.dirty = !r.save(*cur)
	return cur
}

// hold keeps a stretch being closed for retry when its last save failed.
func (r *Recorder) hold(cur *stretch) {
	if cur == nil || !cur.dirty {
		return
	}
	if len(r.heldStretches) >= maxUnsaved {
		logging.Warn("presence: dropped a stretch; the database keeps refusing it")
		return
	}
	r.heldStretches = append(r.heldStretches, *cur)
}

func (r *Recorder) save(s stretch) bool {
	if err := r.w.SavePresence(s.start, s.end, s.source); err != nil {
		logging.Warn("presence: stretch not saved", logging.Err(err))
		return false
	}
	return true
}
