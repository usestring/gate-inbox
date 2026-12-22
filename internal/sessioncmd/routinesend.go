package sessioncmd

import (
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// RoutineFamilySend checks whether a model's ordinary message already falls
// under its parent-child delegation. The permission hook reads the parent's
// ownership from the board's rows, never from a message or the model's claim.
func (s *Sessions) RoutineFamilySend(callerID, thread, targetID, message, subject string) bool {
	if _, _, err := checkMessage(message, subject, maxMessageBytes); err != nil {
		return false
	}
	r, err := s.open()
	if err != nil {
		return false
	}
	defer r.store.Close()
	caller, err := r.agent(callerID)
	if err != nil || caller.Tool != "codex" || caller.Archived || caller.ReplacedBy != "" || caller.Status == status.Dead ||
		(caller.AgentSessionID != "" && caller.AgentSessionID != thread) ||
		sessionhooks.Role(caller.Role).RelayToParent {
		return false
	}
	target, err := r.addressee(sender{callerID: caller.ID}, targetID, false)
	if err != nil || target.Archived || target.Status == status.Dead {
		return false
	}
	return store.TrackerOf(target) == caller.ID || store.TrackerOf(caller) == target.ID
}
