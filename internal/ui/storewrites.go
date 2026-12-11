package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/store"
)

// loopWriteWait is how long the event loop waits for a store write it
// queued. A write lands in microseconds when the store's connection is free,
// so within the wait the caller gets its error back and every read after it
// sees it, as if it had written directly. When the connection is busy, with
// a poll pass or with a write waiting out another process's lock for up to
// busy_timeout, the loop stops waiting here instead of freezing the board,
// and the write lands behind the work ahead of it.
var loopWriteWait = 20 * time.Millisecond

// writeWait is loopWriteWait unless a test set storeWriteWait on this model.
func (m *Model) writeWait() time.Duration {
	if m.storeWriteWait != 0 {
		return m.storeWriteWait
	}
	return loopWriteWait
}

// queueSetting hands SetSetting to the store's ordered write queue
// (store.QueueSetting) in place of running it on the event loop. It returns
// the write's error when the write lands within writeWait. A write that takes
// longer is still queued, in order after every write before it, and if it
// then fails its error reaches the error bar through watchWriteFailures.
// Until it lands the store answers Setting for key with value, so the
// preference reads back at once.
func (m *Model) queueSetting(key, value string) error {
	_, err := m.store.QueueSetting(m.writeWait(), key, value)
	return err
}

// queueWrite is queueSetting for any other store write. write runs on the
// queue's goroutine, handed the store it was queued on, so it must not read
// the model: the caller copies what it needs into locals first. Unlike a
// queued setting, a pending row write is not visible to reads until it lands;
// the poll pass flushes the queue before it lists, so the rows it delivers
// include it.
func (m *Model) queueWrite(write func(*store.Store) error) error {
	st := m.store
	_, err := st.Queue(m.writeWait(), func() error { return write(st) })
	return err
}

// deferStoreWrite queues write without waiting for it at all. It is for an
// acknowledgement or a preference the model has already applied: the frame is
// painted from the model, and the store only has to catch up, in order with
// the loop's other writes. A failure reaches the error bar through
// watchWriteFailures; the returned command reports only a store that has
// already closed.
func (m *Model) deferStoreWrite(write func(*store.Store) error) tea.Cmd {
	st := m.store
	if st == nil {
		return nil
	}
	_, err := st.Queue(0, func() error { return write(st) })
	return reportStoreError(err)
}

// deferSetting is deferStoreWrite for a setting, which Setting then answers
// at once.
func (m *Model) deferSetting(key, value string) tea.Cmd {
	if m.store == nil {
		return nil
	}
	_, err := m.store.QueueSetting(0, key, value)
	return reportStoreError(err)
}

func reportStoreError(err error) tea.Cmd {
	if err == nil {
		return nil
	}
	return func() tea.Msg { return errMsg{err} }
}

// writeFailedMsg carries the error of a queued write that failed after the
// loop stopped waiting for it.
type writeFailedMsg struct{ err error }

// watchWriteFailures waits for the next late write failure. Init starts it
// and each failure it delivers starts it again; it ends when the store
// closes.
func (m *Model) watchWriteFailures() tea.Cmd {
	if m.store == nil {
		return nil
	}
	failures := m.store.WriteFailures()
	return func() tea.Msg {
		err, open := <-failures
		if !open {
			return nil
		}
		return writeFailedMsg{err}
	}
}
