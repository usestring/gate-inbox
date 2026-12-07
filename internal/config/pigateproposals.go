package config

import (
	"strings"
	"time"
)

// PiGateProposals is a trial ([pi_gate_proposals]): when Pi's gate blocks
// calls of one shape again and again, it asks a model once what to change
// and shows the answer on the board for the user to approve or reject. It
// is off unless enabled, records nothing while off, and never applies a
// proposal by itself.
type PiGateProposals struct {
	Enabled bool `toml:"enabled"`
	// Threshold blocks of one call shape within Window start one proposal.
	Threshold int      `toml:"threshold"`
	Window    Duration `toml:"window"`
	// DailyCap bounds the model calls made in one local day, failed ones
	// included. Unset is the default; a negative cap records blocks and
	// makes no calls.
	DailyCap int `toml:"daily_cap"`
	// Model is the OpenRouter model asked, with the board's OpenRouter key.
	Model string `toml:"model"`
}

const (
	DefaultPiGateProposalThreshold = 3
	DefaultPiGateProposalWindow    = 7 * 24 * time.Hour
	DefaultPiGateProposalDailyCap  = 5
	maxPiGateProposalDailyCap      = 100
	// DefaultPiGateProposalModel is the model the board already asks through
	// OpenRouter for pi's auto mode, so the trial needs no new key.
	DefaultPiGateProposalModel = "openai/gpt-6-luna"
)

// applyDefaults fills what is unset and clamps what is out of range rather
// than refusing it, so a slip in a trial's section never stops the board
// from reading its config.
func (p *PiGateProposals) applyDefaults() {
	switch {
	case p.Threshold <= 0:
		p.Threshold = DefaultPiGateProposalThreshold
	case p.Threshold < 2:
		p.Threshold = 2 // one block is not a pattern
	}
	if p.Window.Duration <= 0 {
		p.Window.Duration = DefaultPiGateProposalWindow
	}
	switch {
	case p.DailyCap == 0:
		p.DailyCap = DefaultPiGateProposalDailyCap
	case p.DailyCap > maxPiGateProposalDailyCap:
		p.DailyCap = maxPiGateProposalDailyCap
	}
	p.Model = strings.TrimSpace(p.Model)
	if p.Model == "" {
		p.Model = DefaultPiGateProposalModel
	}
}
