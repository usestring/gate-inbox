package store

import (
	"fmt"
	"time"
)

// Timing kinds. Prep is how long a briefing session took to write its first brief; operator is
// how long the operator spent on the pull request.
const (
	TimingPrep     = "prep"
	TimingOperator = "operator"
)

// PRTiming is one finished measurement, with the pull request's features as they were when it
// was taken. Operator time is summed over every visit to the pull request.
type PRTiming struct {
	Kind        string
	Repo        string
	Number      int
	Lines       int // additions plus deletions
	Files       int
	Draft       bool
	Conflicting bool
	Seconds     float64
}

// StartPRPrep marks the start of a briefing session on r's pull request. SetPRBrief ends it.
func (s *Store) StartPRPrep(r ReviewRequest, sessionID string, now time.Time) error {
	if r.Repo == "" || r.Number <= 0 || sessionID == "" {
		return fmt.Errorf("a prep timing needs its pull request and session")
	}
	_, err := s.exec(s.db, `INSERT INTO pr_timings (repo, number, kind, session_id, started_at,
		lines, files, draft, conflicting) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Repo, r.Number, TimingPrep, sessionID, now.UnixMilli(), r.Additions+r.Deletions,
		r.ChangedFiles, r.Draft, r.Conflicting)
	return err
}

// RecordPROperatorTime stores one visit to r's pull request that counted active seconds.
func (s *Store) RecordPROperatorTime(r ReviewRequest, started time.Time, active time.Duration, now time.Time) error {
	if r.Repo == "" || r.Number <= 0 {
		return fmt.Errorf("an operator timing needs its pull request")
	}
	_, err := s.exec(s.db, `INSERT INTO pr_timings (repo, number, kind, started_at, ended_at, seconds,
		lines, files, draft, conflicting) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Repo, r.Number, TimingOperator, started.UnixMilli(), now.UnixMilli(), active.Seconds(),
		r.Additions+r.Deletions, r.ChangedFiles, r.Draft, r.Conflicting)
	return err
}

// PRTimings is every finished measurement: one per briefing that wrote a brief, and one per
// pull request the operator visited, its visits summed and its latest features kept.
func (s *Store) PRTimings() ([]PRTiming, error) {
	rows, err := s.query(s.read(), `
		SELECT kind, repo, number, lines, files, draft, conflicting,
			(ended_at - started_at) / 1000.0
		FROM pr_timings WHERE kind = ? AND ended_at > 0
		UNION ALL
		SELECT t.kind, t.repo, t.number, t.lines, t.files, t.draft, t.conflicting, v.seconds
		FROM (SELECT repo, number, MAX(id) AS latest, SUM(seconds) AS seconds
			FROM pr_timings WHERE kind = ? GROUP BY repo, number) v
		JOIN pr_timings t ON t.id = v.latest`, TimingPrep, TimingOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PRTiming
	for rows.Next() {
		var t PRTiming
		if err := rows.Scan(&t.Kind, &t.Repo, &t.Number, &t.Lines, &t.Files, &t.Draft,
			&t.Conflicting, &t.Seconds); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
