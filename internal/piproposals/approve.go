package piproposals

import (
	"errors"
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/store"
)

// ErrNoLongerSafe is an approval the gate's check refused when it ran again;
// the proposal is marked refused, with why.
var ErrNoLongerSafe = errors.New("the gate's check no longer passes this proposal")

// Approve approves waiting proposal id for the user. A fix is checked again
// first, together with every fix approved since it was made, since two fixes
// that were each narrow when proposed could open a call together; one the
// check now refuses is marked refused instead, and ErrNoLongerSafe returned.
// Only the user approves: nothing in the gate or the trial calls this.
func (e *Engine) Approve(st *store.Store, id int64, at time.Time) error {
	waiting, err := st.PiGateProposals(store.PiProposalWaiting)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(waiting, func(p store.PiGateProposal) bool { return p.ID == id })
	if i < 0 {
		return store.ErrPiProposalNotOpen
	}
	p := waiting[i]
	if p.Kind != pigate.FixKeepBlocking {
		approved, err := st.PiGateProposals(store.PiProposalApproved)
		if err != nil {
			return err
		}
		blocks, _, err := st.PiGateBlocks(p.Shape, time.Time{}, maxSamples)
		if err != nil {
			return err
		}
		prop := Proposal{Kind: p.Kind, Rules: p.Rules, Danger: p.Danger, Hint: p.Hint, Reason: p.Reason}
		if status, note := e.check(prop, blocks, approved); status != store.PiProposalWaiting {
			if err := st.RefusePiGateProposal(id, "checked again on approval: "+note); err != nil {
				return err
			}
			return ErrNoLongerSafe
		}
	}
	return st.DecidePiGateProposal(id, true, at)
}
