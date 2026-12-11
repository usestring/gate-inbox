package store

import (
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
)

// writeFailureBacklog is how many late write failures WriteFailures holds
// for a reader that has not taken them yet. Past it a failure is logged and
// dropped: the error bar shows one message at a time anyway.
const writeFailureBacklog = 32

// errStoreClosed answers a write queued after Close.
var errStoreClosed = errors.New("store is closed")

// writeQueue runs the writes a store's caller hands it, one at a time and
// in the order they were queued, on a goroutine of its own.
//
// It exists for the board's event loop. A write on the store's one
// connection waits for whatever that connection is doing, up to
// busy_timeout when another process holds the write lock, and an event loop
// that waits freezes the board with it. Queued, the write waits there and
// the loop goes on.
type writeQueue struct {
	mu sync.Mutex
	// pending are the writes queued and not yet started, oldest first.
	pending []*queuedWrite
	// running is whether a goroutine is draining pending. One starts when a
	// write finds none and ends when pending is empty, so an idle store holds
	// no goroutine.
	running bool
	// current is the write running, nil between writes.
	current *queuedWrite
	// stalled is set when a caller stopped waiting for its write and cleared
	// when the queue empties. While it is set no caller waits: the writes
	// ahead of theirs are stuck, and waiting behind them would add one
	// caller's wait per write to a loop that is already late.
	stalled bool
	// settings are setting values queued and not yet written, by key, so
	// Setting reads what the caller last set rather than what the file
	// still holds.
	settings map[string]*queuedWrite
	closed   bool

	failuresOnce sync.Once
	failures     chan error
}

type queuedWrite struct {
	write func() error
	// setting and value are set for a write QueueSetting made.
	setting, value string
	// landed is closed when write has returned.
	landed chan struct{}
	// The fields below belong to writeQueue.mu.
	err       error
	finished  bool
	abandoned bool
}

func (q *writeQueue) failureChannel() chan error {
	q.failuresOnce.Do(func() { q.failures = make(chan error, writeFailureBacklog) })
	return q.failures
}

// Queue hands write to the store's write queue and waits up to wait for it
// to land. Writes run one at a time, in the order they were queued, each on
// the store's one connection as the write would on its own.
//
// landed reports whether write returned within wait, and err is its error
// if it did. A write still running when wait runs out lands later, and if
// it fails its error goes to WriteFailures rather than to anyone's return.
// Once a caller has stopped waiting, later calls return at once until the
// queue is empty, since the writes ahead of theirs are stuck. A wait of zero
// returns at once without counting as a caller that stopped waiting, so the
// callers after it still wait.
//
// A write that returns within wait is visible to every read that follows.
// One that does not is visible to Setting (through QueueSetting) and to
// anything that calls FlushWrites first; other reads see it once it lands.
//
// write must not call Queue, QueueSetting or FlushWrites: it runs on the
// queue it would wait for.
func (s *Store) Queue(wait time.Duration, write func() error) (landed bool, err error) {
	return s.addWrite(wait, &queuedWrite{write: write})
}

// QueueSetting is Queue for SetSetting(key, value). Until the write lands,
// Setting on this store answers value for key, so a caller that sets a
// preference and reads it back sees what it set.
func (s *Store) QueueSetting(wait time.Duration, key, value string) (landed bool, err error) {
	return s.addWrite(wait, &queuedWrite{
		write:   func() error { return s.SetSetting(key, value) },
		setting: key,
		value:   value,
	})
}

// FlushWrites waits until every write queued before the call has landed. A
// read that must see a queued write, other than Setting after QueueSetting,
// calls it first. It waits for whatever holds the store's connection, so the
// event loop must not call it.
func (s *Store) FlushWrites() {
	q := &s.writes
	q.mu.Lock()
	if !q.running {
		q.mu.Unlock()
		return
	}
	last := q.pendingTail()
	q.mu.Unlock()
	<-last.landed
}

// WriteFailures delivers the error of each queued write that failed after
// its caller stopped waiting for it. Close closes it.
func (s *Store) WriteFailures() <-chan error {
	return s.writes.failureChannel()
}

// pendingSetting is the value queued for key and not yet written.
func (q *writeQueue) pendingSetting(key string) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if w, ok := q.settings[key]; ok {
		return w.value, true
	}
	return "", false
}

func (s *Store) addWrite(wait time.Duration, w *queuedWrite) (bool, error) {
	q := &s.writes
	w.landed = make(chan struct{})
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return true, errStoreClosed
	}
	q.pending = append(q.pending, w)
	if w.setting != "" {
		if q.settings == nil {
			q.settings = map[string]*queuedWrite{}
		}
		q.settings[w.setting] = w
	}
	if !q.running {
		q.running = true
		go s.drainWrites()
	}
	stalled := q.stalled
	q.mu.Unlock()

	if !stalled && wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-w.landed:
		case <-timer.C:
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if w.finished {
		return true, w.err
	}
	w.abandoned = true
	if wait > 0 {
		q.stalled = true
	}
	return false, nil
}

// pendingTail is the last write queued, the one FlushWrites waits for. The
// caller holds mu and has seen running set, so there is one.
func (q *writeQueue) pendingTail() *queuedWrite {
	if n := len(q.pending); n > 0 {
		return q.pending[n-1]
	}
	return q.current
}

// drainWrites runs queued writes until none are left.
func (s *Store) drainWrites() {
	q := &s.writes
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running, q.stalled, q.current = false, false, nil
			q.mu.Unlock()
			return
		}
		w := q.pending[0]
		q.pending[0] = nil
		q.pending = q.pending[1:]
		q.current = w
		q.mu.Unlock()

		err := runWrite(w.write)

		q.mu.Lock()
		w.err, w.finished = err, true
		if q.settings[w.setting] == w {
			delete(q.settings, w.setting)
		}
		if w.abandoned && err != nil {
			q.reportFailure(err)
		}
		close(w.landed)
		q.mu.Unlock()
	}
}

// runWrite runs one write, turning a panic into its error: on the queue's
// goroutine a panic would end the process without the terminal restore an
// event loop's panic gets.
func runWrite(write func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("a queued store write panicked", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = fmt.Errorf("saving to the store failed: %v", r)
		}
	}()
	return write()
}

// reportFailure hands err to WriteFailures. The caller holds mu, which is
// what keeps the send from racing Close's close of the channel.
func (q *writeQueue) reportFailure(err error) {
	if !q.closed {
		select {
		case q.failureChannel() <- err:
			return
		default:
		}
	}
	logging.Warn("a queued store write failed with no one left to tell", logging.Err(err))
}

// close stops the queue taking writes and closes WriteFailures. Writes
// already queued still run; Close flushes them first.
func (q *writeQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	close(q.failureChannel())
}
