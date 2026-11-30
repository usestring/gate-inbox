package sessioncmd

import (
	"errors"
	"fmt"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// BoardRelaunch restarts an agent session at rest on the conversation it
// holds, for a board extension: the same relaunch a revive does, so it
// comes back on what the config says now (a session its provider no longer
// keeps moves off it), taking its turn in the relaunch queue. A dead
// session is revived.
//
// It never ends a session that is working: one not idle or finished, one
// a person is typing at or has a draft in, one on a dialog or scrolled into
// its history is refused with extension.ErrNotAtRest, and the status is
// read again after the queue turn is taken, right before the pane is ended.
// It does not wait for the queue: while another session is relaunching it
// is refused with launchpace.ErrBusy, and the extension asks again later.
// A pane the board did not start is refused, since ending it ends a
// process the board cannot bring back as it was.
func (s *Sessions) BoardRelaunch(targetID string) (info Session, err error) {
	defer start("sessioncmd.board.relaunch", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	target, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if err := runtime.boardRelaunchRefusal(target); err != nil {
		return Session{}, err
	}
	if !runtime.driver.Exists(target.ID) {
		return s.boardRevive(runtime, target)
	}
	if err := runtime.restHold(target); err != nil {
		return Session{}, err
	}
	if err := relaunchable(target); err != nil {
		return Session{}, err
	}
	slot, err := s.pace(runtime, target.ID, false)
	if err != nil {
		return Session{}, err
	}
	// The queue turn may have come after the session took a new turn, or
	// after it was archived or moved into a pane of its own.
	if target, err = runtime.store.Get(target.ID); err != nil {
		slot.Cancel()
		return Session{}, err
	}
	if err := runtime.boardRelaunchRefusal(target); err != nil {
		slot.Cancel()
		return Session{}, err
	}
	if err := runtime.restHold(target); err != nil {
		slot.Cancel()
		return Session{}, err
	}
	tool, err := s.restart(runtime, target, slot)
	if err != nil {
		return Session{}, err
	}
	return s.relaunched(runtime, target, tool), nil
}

// boardRelaunchRefusal is why BoardRelaunch never relaunches target
// whatever its status: it is archived, or it runs in a pane the board did
// not start, which ending would lose for good. Nil otherwise.
func (r *runtime) boardRelaunchRefusal(target store.Session) error {
	if target.Archived {
		return fmt.Errorf("session %s is archived; restore it with %s first", target.ID, r.words.Restore)
	}
	if target.TmuxPaneID != "" {
		return fmt.Errorf("session %s runs in a pane the board did not start; it is not relaunched for an extension", target.ID)
	}
	return nil
}

// boardRevive is BoardRelaunch for a dead session: Revive, without waiting
// for the relaunch queue.
func (s *Sessions) boardRevive(runtime *runtime, target store.Session) (Session, error) {
	if err := relaunchable(target); err != nil {
		return Session{}, err
	}
	slot, err := s.pace(runtime, target.ID, false)
	if err != nil {
		return Session{}, err
	}
	tool, err := s.relaunch(runtime, target, "", slot)
	if err != nil {
		return Session{}, err
	}
	return s.relaunched(runtime, target, tool), nil
}

// relaunched is target as its relaunch left it, read back from the row,
// which the relaunch may have moved off a provider or an account.
func (s *Sessions) relaunched(runtime *runtime, target store.Session, tool config.Tool) Session {
	if row, err := runtime.store.Get(target.ID); err == nil {
		target = row
	}
	target.Status = tool.DefaultStatus
	return runtime.sessionInfo(target, true, false)
}

// restHold is why a running session is not at rest for a relaunch, wrapping
// extension.ErrNotAtRest, or nil. Its status must be idle or finished, and
// its pane must hold no draft, typing, dialog or scrolled view; a tool whose
// input line the board cannot find is judged by its status alone.
func (r *runtime) restHold(target store.Session) error {
	if !atRest(target.Status) {
		return fmt.Errorf("session %s is %s: %w", target.ID, target.Status, extension.ErrNotAtRest)
	}
	engine, err := status.NewEngine(r.cfg)
	if err != nil {
		return err
	}
	pane, err := r.driver.CapturePane(target.ID)
	if err != nil {
		return err
	}
	err = r.promptHold(engine, target, ansi.Strip(pane))
	switch {
	case err == nil, errors.Is(err, extension.ErrNoCommandLine):
		return nil
	case errors.Is(err, extension.ErrNotAtPrompt):
		return fmt.Errorf("%w (%w)", extension.ErrNotAtRest, err)
	}
	return err
}
