package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The Pi gate proposals trial (config [pi_gate_proposals], package
// piproposals): the calls Pi's gate blocked, and the fixes a model proposed
// for a call shape it kept blocking. Rows are written only while the trial is
// on. Neither table references sessions(id): a pattern spans sessions, and
// outlives the ones it was seen in.
var piGateTables = []string{
	`CREATE TABLE IF NOT EXISTS pi_gate_blocks (
		id       INTEGER PRIMARY KEY AUTOINCREMENT,
		at       INTEGER NOT NULL,
		session  TEXT NOT NULL DEFAULT '',
		shape    TEXT NOT NULL,
		tool     TEXT NOT NULL,
		input    TEXT NOT NULL DEFAULT '{}',
		cwd      TEXT NOT NULL DEFAULT '',
		decision TEXT NOT NULL,
		layer    TEXT NOT NULL DEFAULT '',
		reason   TEXT NOT NULL DEFAULT '',
		p_deny   REAL
	)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_blocks_shape ON pi_gate_blocks (shape, at)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_blocks_at ON pi_gate_blocks (at)`,
	`CREATE TABLE IF NOT EXISTS pi_gate_proposals (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		at            INTEGER NOT NULL,
		shape         TEXT NOT NULL,
		blocks        INTEGER NOT NULL DEFAULT 0,
		kind          TEXT NOT NULL,
		rules         TEXT NOT NULL DEFAULT '[]',
		danger        TEXT NOT NULL DEFAULT '',
		hint          TEXT NOT NULL DEFAULT '',
		reason        TEXT NOT NULL DEFAULT '',
		check_note    TEXT NOT NULL DEFAULT '',
		status        TEXT NOT NULL,
		decided_at    INTEGER NOT NULL DEFAULT 0,
		model         TEXT NOT NULL DEFAULT '',
		input_tokens  INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		cost_usd      REAL NOT NULL DEFAULT 0,
		cost_source   TEXT NOT NULL DEFAULT '',
		duration_ms   INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_proposals_shape ON pi_gate_proposals (shape)`,
	`CREATE INDEX IF NOT EXISTS pi_gate_proposals_at ON pi_gate_proposals (at)`,
}

// PiGateBlockRetention is how long a block is kept: longer than any window
// a pattern is counted over.
const PiGateBlockRetention = 30 * 24 * time.Hour

// PiGateBlock is one call Pi's gate denied or asked about.
type PiGateBlock struct {
	ID      int64
	At      time.Time
	Session string
	// Shape is the call's normalized shape (pigate.Shape), what a pattern
	// is counted by.
	Shape string
	Tool  string
	// Input is the call's tool input as JSON.
	Input string
	Cwd   string
	// Decision is "deny" or "ask"; Layer names what decided it (the danger
	// list, the classifier or a production change), and Reason is the gate's
	// own words.
	Decision, Layer, Reason string
	// PDeny is the classifier's P(deny), nil when no classifier answered.
	PDeny *float64
}

// Statuses a proposal moves through. A proposal the gate's own check
// refused is PiProposalRefused and can only be rejected.
const (
	PiProposalWaiting  = "waiting"
	PiProposalRefused  = "refused"
	PiProposalApproved = "approved"
	PiProposalRejected = "rejected"
	PiProposalFailed   = "failed"
)

// PiGateProposal is one model call about one shape, and what came of it.
type PiGateProposal struct {
	ID     int64
	At     time.Time
	Shape  string
	Blocks int
	// Kind is the fix proposed (piproposals' kinds), or "" for a call that
	// failed. Rules, Danger and Hint are its parts; Reason is the model's
	// why, and CheckNote what the gate's own check found.
	Kind      string
	Rules     []string
	Danger    string
	Hint      string
	Reason    string
	CheckNote string
	Status    string
	DecidedAt time.Time
	// The call's model, tokens and cost. CostSource says where the cost came
	// from: the provider's own figure, or list prices for the tokens.
	Model                     string
	InputTokens, OutputTokens int64
	CostUSD                   float64
	CostSource                string
	Duration                  time.Duration
}

// RecordPiGateBlock stores b and drops blocks past PiGateBlockRetention.
func (s *Store) RecordPiGateBlock(b PiGateBlock) error {
	if b.At.IsZero() {
		b.At = time.Now()
	}
	if b.Input == "" {
		b.Input = "{}"
	}
	var pDeny any
	if b.PDeny != nil {
		pDeny = *b.PDeny
	}
	if _, err := s.db.Exec(`INSERT INTO pi_gate_blocks (at, session, shape, tool, input, cwd, decision, layer, reason, p_deny)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, b.At.Unix(), b.Session, b.Shape, b.Tool, b.Input, b.Cwd, b.Decision, b.Layer, b.Reason, pDeny); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM pi_gate_blocks WHERE at < ?`, b.At.Add(-PiGateBlockRetention).Unix())
	return err
}

// PiGateBlocks is how many blocks of shape there were since since, and the
// latest limit of them, newest first.
func (s *Store) PiGateBlocks(shape string, since time.Time, limit int) ([]PiGateBlock, int, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pi_gate_blocks WHERE shape = ? AND at >= ?`, shape, since.Unix()).Scan(&count); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT id, at, session, shape, tool, input, cwd, decision, layer, reason, p_deny
FROM pi_gate_blocks WHERE shape = ? AND at >= ? ORDER BY at DESC, id DESC LIMIT ?`, shape, since.Unix(), limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []PiGateBlock
	for rows.Next() {
		var b PiGateBlock
		var at int64
		var pDeny sql.NullFloat64
		if err := rows.Scan(&b.ID, &at, &b.Session, &b.Shape, &b.Tool, &b.Input, &b.Cwd, &b.Decision, &b.Layer, &b.Reason, &pDeny); err != nil {
			return nil, 0, err
		}
		b.At = time.Unix(at, 0)
		if pDeny.Valid {
			v := pDeny.Float64
			b.PDeny = &v
		}
		out = append(out, b)
	}
	return out, count, rows.Err()
}

// PiGateShapeProposed reports whether shape already has a proposal that
// did not fail: one model call per shape, whatever the user made of it.
func (s *Store) PiGateShapeProposed(shape string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM pi_gate_proposals WHERE shape = ? AND status != ?`, shape, PiProposalFailed).Scan(&n)
	return n > 0, err
}

// PiGateProposalCalls is how many model calls were made since since, failed
// ones included, and what they cost.
func (s *Store) PiGateProposalCalls(since time.Time) (int, float64, error) {
	var n int
	var usd float64
	err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(cost_usd), 0) FROM pi_gate_proposals WHERE at >= ?`, since.Unix()).Scan(&n, &usd)
	return n, usd, err
}

// AddPiGateProposal stores p and returns its id.
func (s *Store) AddPiGateProposal(p PiGateProposal) (int64, error) {
	if p.At.IsZero() {
		p.At = time.Now()
	}
	if p.Rules == nil {
		p.Rules = []string{}
	}
	rules, err := json.Marshal(p.Rules)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO pi_gate_proposals (at, shape, blocks, kind, rules, danger, hint, reason, check_note, status,
model, input_tokens, output_tokens, cost_usd, cost_source, duration_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.At.Unix(), p.Shape, p.Blocks, p.Kind, string(rules), p.Danger, p.Hint, p.Reason, p.CheckNote, p.Status,
		p.Model, p.InputTokens, p.OutputTokens, p.CostUSD, p.CostSource, p.Duration.Milliseconds())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// PiGateProposals lists the proposals in any of statuses (all of them
// with none), newest first.
func (s *Store) PiGateProposals(statuses ...string) ([]PiGateProposal, error) {
	query := `SELECT id, at, shape, blocks, kind, rules, danger, hint, reason, check_note, status, decided_at,
model, input_tokens, output_tokens, cost_usd, cost_source, duration_ms FROM pi_gate_proposals`
	args := make([]any, 0, len(statuses))
	if len(statuses) > 0 {
		query += ` WHERE status IN (?` + strings.Repeat(", ?", len(statuses)-1) + `)`
		for _, status := range statuses {
			args = append(args, status)
		}
	}
	rows, err := s.db.Query(query+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PiGateProposal
	for rows.Next() {
		var p PiGateProposal
		var at, decided, ms int64
		var rules string
		if err := rows.Scan(&p.ID, &at, &p.Shape, &p.Blocks, &p.Kind, &rules, &p.Danger, &p.Hint, &p.Reason, &p.CheckNote,
			&p.Status, &decided, &p.Model, &p.InputTokens, &p.OutputTokens, &p.CostUSD, &p.CostSource, &ms); err != nil {
			return nil, err
		}
		p.At = time.Unix(at, 0)
		if decided != 0 {
			p.DecidedAt = time.Unix(decided, 0)
		}
		p.Duration = time.Duration(ms) * time.Millisecond
		if err := json.Unmarshal([]byte(rules), &p.Rules); err != nil {
			return nil, fmt.Errorf("pi gate proposal %d: rules: %w", p.ID, err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ErrPiProposalNotOpen is a decision on a proposal that is not waiting for
// one, or an approval of one the gate's check refused.
var ErrPiProposalNotOpen = errors.New("that proposal is not waiting for a decision")

// DecidePiGateProposal approves or rejects proposal id. Only a waiting
// proposal can be approved; a refused one can only be rejected.
func (s *Store) DecidePiGateProposal(id int64, approve bool, at time.Time) error {
	status, from := PiProposalRejected, []any{PiProposalWaiting, PiProposalRefused}
	if approve {
		status, from = PiProposalApproved, []any{PiProposalWaiting}
	}
	res, err := s.db.Exec(`UPDATE pi_gate_proposals SET status = ?, decided_at = ? WHERE id = ? AND status IN (?`+
		strings.Repeat(", ?", len(from)-1)+`)`, append([]any{status, at.Unix(), id}, from...)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrPiProposalNotOpen
	}
	return nil
}

// RefusePiGateProposal marks waiting proposal id refused, with why: the
// gate's check, run again when the user approved it, no longer passed it.
func (s *Store) RefusePiGateProposal(id int64, note string) error {
	res, err := s.db.Exec(`UPDATE pi_gate_proposals SET status = ?, check_note = ? WHERE id = ? AND status = ?`,
		PiProposalRefused, note, id, PiProposalWaiting)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrPiProposalNotOpen
	}
	return nil
}
