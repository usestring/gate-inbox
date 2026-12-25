package store

import (
	"fmt"
	"time"
)

// Relevance is a brief's verdict on whether a pull request is still worth merging.
const (
	RelevanceLive       = "live"       // still wanted as it stands
	RelevanceSuperseded = "superseded" // another change already does this
	RelevanceStale      = "stale"      // still wanted, but has fallen far behind its base
	RelevanceObsolete   = "obsolete"   // no longer wanted
)

// Relevances is every relevance a brief may carry, in the order a prompt lists them.
var Relevances = []string{RelevanceLive, RelevanceSuperseded, RelevanceStale, RelevanceObsolete}

// PRBrief is the structured brief a review session recorded on a pull request.
type PRBrief struct {
	Repo      string
	Number    int
	HeadSHA   string // the commit the brief read
	SessionID string // the session that wrote it
	// Intent is why the change exists, as the session read it; "" on a brief
	// from before the field, or on a database still waiting on 00012.
	Intent    string
	Summary   string
	Relevance string // one of Relevances
	Evidence  string // why the relevance holds
	Risks     string
	Conflicts string
	Split     string // whether and how to split the pull request
	Status    string // review and checks as the brief found them
	NextStep  string
	WrittenAt time.Time
}

// OutdatedFor reports whether the brief read an older commit than head, the pull request's
// current head. A brief or head that is not known is taken as current.
func (b PRBrief) OutdatedFor(head string) bool {
	return b.HeadSHA != "" && head != "" && b.HeadSHA != head
}

// SetPRBrief records b as its pull request's brief, replacing any earlier one.
func (s *Store) SetPRBrief(b PRBrief, now time.Time) error {
	if b.Repo == "" || b.Number <= 0 {
		return fmt.Errorf("a brief needs its pull request's repo and number")
	}
	_, err := s.exec(s.db, `INSERT INTO pr_briefs (repo, number, head_sha, session_id, summary,
		relevance, evidence, risks, conflicts, split, status, next_step, written_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo, number) DO UPDATE SET head_sha = excluded.head_sha,
			session_id = excluded.session_id, summary = excluded.summary,
			relevance = excluded.relevance, evidence = excluded.evidence, risks = excluded.risks,
			conflicts = excluded.conflicts, split = excluded.split, status = excluded.status,
			next_step = excluded.next_step, written_at = excluded.written_at`,
		b.Repo, b.Number, b.HeadSHA, b.SessionID, b.Summary, b.Relevance, b.Evidence, b.Risks,
		b.Conflicts, b.Split, b.Status, b.NextStep, now.UnixMilli())
	if err == nil && s.hasBriefIntent() {
		_, err = s.exec(s.db, `UPDATE pr_briefs SET intent = ? WHERE repo = ? AND number = ?`,
			b.Intent, b.Repo, b.Number)
	}
	if err != nil {
		return err
	}
	// The session's first brief ends its prep timing; a rewrite later in the chat is not prep.
	_, err = s.exec(s.db, `UPDATE pr_timings SET ended_at = ?
		WHERE repo = ? AND number = ? AND session_id = ? AND kind = ? AND ended_at = 0`,
		now.UnixMilli(), b.Repo, b.Number, b.SessionID, TimingPrep)
	return err
}

// openPRBriefs is the brief of every pull request with an open ask, by pull request.
func (s *Store) openPRBriefs() (map[prKey]PRBrief, error) {
	intent := "''"
	if s.hasBriefIntent() {
		intent = "intent"
	}
	rows, err := s.query(s.read(), `SELECT repo, number, head_sha, session_id, summary, relevance,
		evidence, risks, conflicts, split, status, next_step, written_at, `+intent+`
		FROM pr_briefs b WHERE EXISTS (SELECT 1 FROM review_requests r
			WHERE r.repo = b.repo AND r.number = b.number AND r.state IN (?, ?))`,
		ReviewPending, ReviewStarted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[prKey]PRBrief{}
	for rows.Next() {
		var b PRBrief
		var written int64
		if err := rows.Scan(&b.Repo, &b.Number, &b.HeadSHA, &b.SessionID, &b.Summary, &b.Relevance,
			&b.Evidence, &b.Risks, &b.Conflicts, &b.Split, &b.Status, &b.NextStep, &written, &b.Intent); err != nil {
			return nil, err
		}
		b.WrittenAt = time.UnixMilli(written)
		out[prKey{b.Repo, b.Number}] = b
	}
	return out, rows.Err()
}

// hasBriefIntent is whether migration 00012 has given pr_briefs its intent
// column. A board held by live older builds runs without it until they exit.
func (s *Store) hasBriefIntent() bool {
	if s.briefIntent.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM pragma_table_info('pr_briefs') WHERE name = 'intent'`).Scan(&n) != nil || n == 0 {
		return false
	}
	s.briefIntent.Store(true)
	return true
}

type prKey struct {
	repo   string
	number int
}
