package ui

import (
	"sync"

	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
)

// The board's relaunches share one queue with every other relaunch on the
// machine (see launchpace). A launch the operator asked for on one row goes
// at once and is entered in the queue after it (relaunchSession). A launch
// the board starts on its own takes its turn first, off the event loop, and
// goes only once the queue admits it.

// relaunchPacer is the shared relaunch queue as the board sees it, or nil
// when there is no config directory to keep it in. It is built on the event
// loop and asked off it: its settled check reads the store and captures
// panes, and the queue's lock can be held a moment by another process.
func (m *Model) relaunchPacer() *launchpace.Pacer {
	if m.newPacer != nil {
		return m.newPacer()
	}
	dir := m.configDir()
	if dir == "" || m.store == nil {
		return nil
	}
	guard, err := m.store.Setting(store.MemoryGuardSetting)
	return launchpace.FromConfig(dir, m.cfg.Relaunch, sessioncmd.RelaunchRested(m.store, m.tmux, m.cfg), err == nil && guard == "on")
}

// launchInSlot runs launch for the session id with its turn in the queue
// already taken, so relaunchSession does not enter it a second time. A
// launch that left no pane gives its turn back, so the next is not held for
// one that never started.
func (m *Model) launchInSlot(slot launchpace.Slot, id string, launch func() error) error {
	m.slotHeld = id
	err := launch()
	m.slotHeld = ""
	if err != nil && !m.tmux.Exists(id) {
		m.writePaceOffLoop(slot.Cancel)
	}
	return err
}

// writePaceOffLoop runs a write to the queue file off the event loop.
// Whatever removes the config directory waits on paceRecords first.
func (m *Model) writePaceOffLoop(write func()) {
	if m.paceRecords == nil {
		m.paceRecords = new(sync.WaitGroup)
	}
	m.paceRecords.Go(write)
}
