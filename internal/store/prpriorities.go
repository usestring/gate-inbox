package store

import (
	"errors"

	"github.com/usestring/gate-inbox/internal/priority"
)

// A pull request in the review queue can carry a tier of its own, set from the
// Reviews list. It is the operator's statement about the pull request rather
// than about any session, so it lives on the pull request: a review with no
// session behind it, which once could not be tiered at all, takes one like any
// other. Once set it is the review's tier outright, lower or higher than the
// one the review inherits from the session that opened it or its review chat;
// only an unset tier inherits.

// ErrNoPRPriorities is a tier set on a database that has yet to apply the
// migration that stores them.
var ErrNoPRPriorities = errors.New("this database cannot store a pull request's tier until the board migrates it")

// hasPRPriorities reports whether the database has the pr_priorities table.
// A process held behind its build's migrations opens without it (see
// migrationRunsWithout): reviews then queue at their inherited tier alone.
func (s *Store) hasPRPriorities() bool {
	if s.prPriorities.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'pr_priorities'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.prPriorities.Store(true)
	return true
}

// SetPullRequestPriority stores one pull request's own tier. Unset clears it.
func (s *Store) SetPullRequestPriority(repo string, number int, tier priority.Tier) error {
	if !s.hasPRPriorities() {
		return ErrNoPRPriorities
	}
	if tier == priority.Unset {
		_, err := s.exec(s.db, `DELETE FROM pr_priorities WHERE repo = ? AND number = ?`, repo, number)
		return err
	}
	_, err := s.exec(s.db, `INSERT INTO pr_priorities (repo, number, tier) VALUES (?, ?, ?)
		ON CONFLICT (repo, number) DO UPDATE SET tier = excluded.tier`,
		repo, number, string(tier))
	return err
}

// openPRPriorities is the own tier of every pull request with an open ask.
func (s *Store) openPRPriorities() (map[prKey]priority.Tier, error) {
	if !s.hasPRPriorities() {
		return nil, nil
	}
	rows, err := s.query(s.read(), `SELECT repo, number, tier FROM pr_priorities p
		WHERE EXISTS (SELECT 1 FROM review_requests r
			WHERE r.repo = p.repo AND r.number = p.number AND r.state IN (?, ?))`,
		ReviewPending, ReviewStarted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[prKey]priority.Tier{}
	for rows.Next() {
		var key prKey
		var tier string
		if err := rows.Scan(&key.repo, &key.number, &tier); err != nil {
			return nil, err
		}
		if t, ok := priority.Parse(tier); ok {
			out[key] = t
		}
	}
	return out, rows.Err()
}
