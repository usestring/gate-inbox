package store

import (
	"database/sql"
	"strconv"
	"time"

	"github.com/usestring/gate-inbox/internal/priority"
)

// The review queue: one row per ask for the operator's review, keyed by the ask itself -- the
// pull request, which trigger, and the id of the request, labelling or comment that asked.
//
// Keying on the ask rather than the pull request is what makes ingest idempotent without making it
// forgetful. The same ask found again updates its row in place and never brings back one the
// operator dismissed or submitted; a new ask on the same pull request is a new key and queues again.

// Review states.
const (
	ReviewPending   = "pending"
	ReviewStarted   = "started"
	ReviewDismissed = "dismissed"
	ReviewSubmitted = "submitted"
)

// TriggerMine is forge.TriggerMine: the operator's own open pull request. It is listed only when
// no other open ask stands for the same pull request, so one pull request is one row.
const TriggerMine = "mine"

// RetireMineReviews dismisses every open TriggerMine ask whose pull request is not in open, the
// complete list of the operator's open pull requests a fetch just read: merged and closed ones
// leave the queue. A partial list must not be passed, or live pull requests would be dropped.
func (s *Store) RetireMineReviews(open []ReviewRequest, now time.Time) error {
	keep := make(map[string]bool, len(open))
	for _, r := range open {
		keep[r.Repo+"#"+strconv.Itoa(r.Number)] = true
	}
	rows, err := s.query(s.db, `SELECT repo, number FROM review_requests
		WHERE trigger = 'mine' AND state IN (?, ?)`, ReviewPending, ReviewStarted)
	if err != nil {
		return err
	}
	var gone [][2]any
	for rows.Next() {
		var repo string
		var number int
		if err := rows.Scan(&repo, &number); err != nil {
			rows.Close()
			return err
		}
		if !keep[repo+"#"+strconv.Itoa(number)] {
			gone = append(gone, [2]any{repo, number})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, pr := range gone {
		if _, err := s.exec(s.db, `UPDATE review_requests SET state = ?, updated_at = ?
			WHERE repo = ? AND number = ? AND trigger = 'mine' AND state IN (?, ?)`,
			ReviewDismissed, now.UnixMilli(), pr[0], pr[1], ReviewPending, ReviewStarted); err != nil {
			return err
		}
	}
	return nil
}

// ReviewRequest is one stored ask. It mirrors forge.ReviewRequest for the same reason StoredPR
// mirrors forge.PR: store cannot import forge.
type ReviewRequest struct {
	Repo         string
	Number       int
	Trigger      string
	TriggerID    string
	Title        string
	Author       string
	URL          string
	HeadSHA      string
	Draft        bool
	Additions    int
	Deletions    int
	ChangedFiles int
	Checks       string
	BaseRef      string
	Conflicting  bool // GitHub's explicit CONFLICTING, as of the last fetch
	TriggeredAt  time.Time
	State        string
	SessionID    string
	SessionHead  string
	Difficulty   string // the tier set by hand, empty when the guess stands; see difficulty.go
	// Priority is the pull request's own tier, set from the Reviews list; see prpriorities.go.
	Priority        priority.Tier
	OriginSessionID string
	OriginSession   *Session
	// OriginHints are ids the pull request's body names for the session that opened it: a board
	// session id or an agent's own session id. An ingest resolves them to OriginSessionID once.
	OriginHints []string
	// Brief is the pull request's recorded brief, nil until a review session writes one.
	Brief     *PRBrief
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Open reports whether the ask is still the operator's to act on.
func (r ReviewRequest) Open() bool { return r.State == ReviewPending || r.State == ReviewStarted }

// UpsertReviewRequests records what an ingest found and returns the asks it had not seen before.
//
// An ask already stored keeps its state: the pull request's details are refreshed, but a dismissed
// or submitted ask stays that way however often the search finds it again.
func (s *Store) UpsertReviewRequests(found []ReviewRequest, now time.Time) ([]ReviewRequest, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var added []ReviewRequest
	at := now.UnixMilli()
	for _, r := range found {
		var state string
		err := tx.QueryRow(`SELECT state FROM review_requests
			WHERE repo = ? AND number = ? AND trigger = ? AND trigger_id = ?`,
			r.Repo, r.Number, r.Trigger, r.TriggerID).Scan(&state)
		switch {
		case err == sql.ErrNoRows:
			// A new ask on a pull request already tiered by hand keeps that tier.
			err := tx.QueryRow(`SELECT difficulty FROM review_requests
				WHERE repo = ? AND number = ? AND difficulty <> '' LIMIT 1`,
				r.Repo, r.Number).Scan(&r.Difficulty)
			if err != nil && err != sql.ErrNoRows {
				return nil, err
			}
			state := ReviewPending
			if r.Trigger == TriggerMine {
				// The operator's own pull request they already dismissed from the queue, when
				// a session opened it, stays dismissed now it is found by authorship.
				var dismissed int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM review_requests
					WHERE repo = ? AND number = ? AND trigger = 'session' AND state = ?`,
					r.Repo, r.Number, ReviewDismissed).Scan(&dismissed); err != nil {
					return nil, err
				}
				if dismissed > 0 {
					state = ReviewDismissed
				}
			}
			if _, err := tx.Exec(`INSERT INTO review_requests
				(repo, number, trigger, trigger_id, title, author, url, head_sha, draft, additions,
				 deletions, changed, checks, triggered_at, state, created_at, updated_at, difficulty,
				 base_ref, conflicting)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				r.Repo, r.Number, r.Trigger, r.TriggerID, r.Title, r.Author, r.URL, r.HeadSHA,
				r.Draft, r.Additions, r.Deletions, r.ChangedFiles, r.Checks,
				encodeTime(r.TriggeredAt), state, at, at, r.Difficulty,
				r.BaseRef, r.Conflicting); err != nil {
				return nil, err
			}
			if state != ReviewPending {
				continue
			}
			r.State, r.CreatedAt, r.UpdatedAt = ReviewPending, now, now
			added = append(added, r)
		case err != nil:
			return nil, err
		default:
			if _, err := tx.Exec(`UPDATE review_requests SET title = ?, author = ?, url = ?,
				head_sha = COALESCE(NULLIF(?, ''), head_sha), draft = ?, additions = ?, deletions = ?, changed = ?, checks = ?,
				base_ref = ?, conflicting = ?, updated_at = ?
				WHERE repo = ? AND number = ? AND trigger = ? AND trigger_id = ?`,
				r.Title, r.Author, r.URL, r.HeadSHA, r.Draft, r.Additions, r.Deletions,
				r.ChangedFiles, r.Checks, r.BaseRef, r.Conflicting, at, r.Repo, r.Number, r.Trigger, r.TriggerID); err != nil {
				return nil, err
			}
		}
		if err := resolveReviewOrigin(tx, r); err != nil {
			return nil, err
		}
		if r.HeadSHA != "" {
			// The head belongs to the PR, even when this fetch only found one of its asks.
			if _, err := tx.Exec(`UPDATE review_requests SET head_sha = ?
				WHERE repo = ? AND number = ? AND state IN (?, ?) AND head_sha <> ?`,
				r.HeadSHA, r.Repo, r.Number, ReviewPending, ReviewStarted, r.HeadSHA); err != nil {
				return nil, err
			}
		}
	}
	return added, tx.Commit()
}

// resolveReviewOrigin records the session that opened r's pull request on every ask on it that
// has none yet: the session the board saw paste its link, else one its body names. A session can
// paste the link of a pull request it only reviewed, but the board's own sighting is the one the
// read-time join has always trusted, so it keeps priority. OpenReviewRequests still follows a live
// sighting to the active conversation first; the recorded origin answers once no sighting is left.
func resolveReviewOrigin(tx *sql.Tx, r ReviewRequest) error {
	var unresolved int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM review_requests
		WHERE repo = ? AND number = ? AND origin_session_id = ''`, r.Repo, r.Number).Scan(&unresolved); err != nil || unresolved == 0 {
		return err
	}
	hints := []any{}
	for _, hint := range r.OriginHints {
		if hint != "" {
			hints = append(hints, hint)
		}
	}
	byHint := "NULL"
	if len(hints) > 0 {
		in := placeholders(len(hints))
		byHint = `(SELECT id FROM sessions WHERE id IN (` + in + `) OR agent_session_id IN (` + in + `)
			OR retired_agent_session_id IN (` + in + `) ORDER BY archived, created_at DESC, id LIMIT 1)`
	}
	args := []any{r.URL}
	for range 3 {
		args = append(args, hints...)
	}
	var origin string
	if err := tx.QueryRow(`SELECT COALESCE(
			(SELECT p.session_id FROM session_prs p JOIN sessions s ON s.id = p.session_id
				WHERE p.url = ? ORDER BY s.archived, s.created_at DESC, s.id LIMIT 1),
			`+byHint+`, '')`, args...).Scan(&origin); err != nil || origin == "" {
		return err
	}
	_, err := tx.Exec(`UPDATE review_requests SET origin_session_id = ?
		WHERE repo = ? AND number = ? AND origin_session_id = ''`, origin, r.Repo, r.Number)
	return err
}

// UpdateReviewHead records the head fetched by the PR page. If an ingest
// already moved the queue to another head during the fetch, leave it alone.
func (s *Store) UpdateReviewHead(repo string, number int, previous, head string) error {
	if head == "" || head == previous {
		return nil
	}
	_, err := s.exec(s.db, `UPDATE review_requests SET head_sha = ?
		WHERE repo = ? AND number = ? AND state IN (?, ?) AND head_sha = ?`,
		head, repo, number, ReviewPending, ReviewStarted, previous)
	return err
}

// OpenReviewRequests is every ask still pending or started, oldest ask first.
func (s *Store) OpenReviewRequests() ([]ReviewRequest, error) {
	rows, err := s.query(s.read(), `SELECT repo, number, trigger, trigger_id, title, author, url,
		head_sha, draft, additions, deletions, changed, checks, triggered_at, state, session_id,
		session_head, created_at, updated_at, difficulty, base_ref, conflicting,
		COALESCE((SELECT p.session_id FROM session_prs p JOIN sessions s ON s.id = p.session_id
			WHERE p.url = review_requests.url
			ORDER BY s.archived, s.created_at DESC, s.id LIMIT 1),
			(SELECT id FROM sessions WHERE id = review_requests.origin_session_id), '')
		FROM review_requests WHERE state IN (?, ?) AND NOT (trigger = 'session' AND draft)
			AND NOT (trigger = 'mine' AND EXISTS (SELECT 1 FROM review_requests o
				WHERE o.repo = review_requests.repo AND o.number = review_requests.number
				AND o.trigger <> 'mine' AND o.state IN (?, ?) AND NOT (o.trigger = 'session' AND o.draft)))
		ORDER BY triggered_at, repo, number`, ReviewPending, ReviewStarted, ReviewPending, ReviewStarted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewRequest
	for rows.Next() {
		var r ReviewRequest
		var triggered, created, updated int64
		if err := rows.Scan(&r.Repo, &r.Number, &r.Trigger, &r.TriggerID, &r.Title, &r.Author,
			&r.URL, &r.HeadSHA, &r.Draft, &r.Additions, &r.Deletions, &r.ChangedFiles, &r.Checks,
			&triggered, &r.State, &r.SessionID, &r.SessionHead, &created, &updated, &r.Difficulty,
			&r.BaseRef, &r.Conflicting, &r.OriginSessionID); err != nil {
			return nil, err
		}
		r.TriggeredAt = decodeTime(triggered)
		r.CreatedAt, r.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	briefs, err := s.openPRBriefs()
	if err != nil {
		return nil, err
	}
	tiers, err := s.openPRPriorities()
	if err != nil {
		return nil, err
	}
	for i := range out {
		if b, ok := briefs[prKey{out[i].Repo, out[i].Number}]; ok {
			out[i].Brief = &b
		}
		out[i].Priority = tiers[prKey{out[i].Repo, out[i].Number}]
	}
	// The origin sessions come in one query: looked up one at a time they
	// were a query per pull request an agent opened, 84 on a large board.
	seen := map[string]bool{}
	var ids []any
	for _, r := range out {
		if id := r.OriginSessionID; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	sessions, err := s.querySessions(`SELECT `+sessionRowColumns+` FROM sessions WHERE id IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return nil, err
	}
	origins := make(map[string]*Session, len(sessions))
	for i := range sessions {
		origins[sessions[i].ID] = &sessions[i]
	}
	for i := range out {
		out[i].OriginSession = origins[out[i].OriginSessionID]
	}
	return out, nil
}

// SetPullRequestReviewState moves every open ask on one pull request to state, recording the
// review session and the head it was started on when one is given. Closed asks are left alone,
// so this never reopens one.
func (s *Store) SetPullRequestReviewState(repo string, number int, state, sessionID, head string, now time.Time) error {
	_, err := s.exec(s.db, `UPDATE review_requests
		SET state = ?, `+sessionColumns+`, updated_at = ?
		WHERE repo = ? AND number = ? AND state IN (?, ?)`,
		state, sessionID, head, sessionID, sessionID, now.UnixMilli(), repo, number, ReviewPending,
		ReviewStarted)
	return err
}

// SetPullRequestDraft records what GitHub says about the pull request's draft
// state, for every open ask on it. A draft is still the operator's to act on:
// the queue shows the mark and the merge key refuses until it is ready.
func (s *Store) SetPullRequestDraft(repo string, number int, draft bool, now time.Time) error {
	_, err := s.exec(s.db, `UPDATE review_requests SET draft = ?, updated_at = ?
		WHERE repo = ? AND number = ? AND state IN (?, ?)`,
		draft, now.UnixMilli(), repo, number, ReviewPending, ReviewStarted)
	return err
}

// sessionColumns records a review session and the head it was started on, taking sessionID, head,
// sessionID and sessionID. HeadSHA follows the pull request each time an ingest finds it again,
// while session_head stays on the commit the session was asked to review: an empty session changes
// neither, and the session already recorded keeps its head.
const sessionColumns = `session_head = CASE WHEN ? IN ('', session_id) THEN session_head ELSE ? END,
		session_id = CASE WHEN ? = '' THEN session_id ELSE ? END`

// Draft states. A draft starts proposed when an agent writes it and kept when the operator does;
// only kept drafts go out with the review.
const (
	DraftProposed = "proposed"
	DraftKept     = "kept"
	DraftDropped  = "dropped"
)

// Who wrote a draft.
const (
	DraftByAgent    = "agent"
	DraftByOperator = "operator"
)

// ReviewDraft is one inline comment waiting on the operator's review of a pull request. Line and
// Side are GitHub's: the new file's line on RIGHT, the old file's on LEFT.
type ReviewDraft struct {
	ID        int64
	Repo      string
	Number    int
	HeadSHA   string
	Path      string
	Line      int
	Side      string
	Body      string
	Kind      string
	Context   string
	Author    string
	SessionID string
	State     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AddReviewDraft stores a new draft and returns it with its id.
func (s *Store) AddReviewDraft(d ReviewDraft, now time.Time) (ReviewDraft, error) {
	if d.Side == "" {
		d.Side = "RIGHT"
	}
	if d.State == "" {
		d.State = DraftProposed
	}
	res, err := s.exec(s.db, `INSERT INTO review_drafts
		(repo, number, head_sha, path, line, side, body, kind, context, author, session_id, state,
		 created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.Repo, d.Number, d.HeadSHA, d.Path, d.Line, d.Side, d.Body, d.Kind, d.Context, d.Author,
		d.SessionID, d.State, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return ReviewDraft{}, err
	}
	d.ID, err = res.LastInsertId()
	d.CreatedAt, d.UpdatedAt = time.UnixMilli(now.UnixMilli()), time.UnixMilli(now.UnixMilli())
	return d, err
}

// ReviewDrafts is every draft on a pull request that no review has submitted yet, dropped ones
// included, in the order they were written.
func (s *Store) ReviewDrafts(repo string, number int) ([]ReviewDraft, error) {
	rows, err := s.query(s.read(), `SELECT id, repo, number, head_sha, path, line, side, body, kind,
		context, author, session_id, state, created_at, updated_at
		FROM review_drafts WHERE repo = ? AND number = ? AND submitted_at = 0
		ORDER BY id`, repo, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewDraft
	for rows.Next() {
		var d ReviewDraft
		var created, updated int64
		if err := rows.Scan(&d.ID, &d.Repo, &d.Number, &d.HeadSHA, &d.Path, &d.Line, &d.Side,
			&d.Body, &d.Kind, &d.Context, &d.Author, &d.SessionID, &d.State, &created, &updated); err != nil {
			return nil, err
		}
		d.CreatedAt, d.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, d)
	}
	return out, rows.Err()
}

// SetReviewDraft moves a draft to state, and replaces its body unless body is empty.
func (s *Store) SetReviewDraft(id int64, state, body string, now time.Time) error {
	res, err := s.exec(s.db, `UPDATE review_drafts
		SET state = ?, body = CASE WHEN ? = '' THEN body ELSE ? END, updated_at = ?
		WHERE id = ? AND submitted_at = 0`, state, body, body, now.UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// FinishReviewDrafts closes the drafts a submitted review was written from, so a later ask on the
// same pull request starts without them. A draft added or changed while the review was on its way
// stays open, since what reached GitHub is not what it now says.
func (s *Store) FinishReviewDrafts(drafts []ReviewDraft, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range drafts {
		if _, err := tx.Exec(`UPDATE review_drafts SET submitted_at = ?, updated_at = ?
			WHERE id = ? AND updated_at = ? AND submitted_at = 0`,
			now.UnixMilli(), now.UnixMilli(), d.ID, d.UpdatedAt.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AttachReviewSession records a session prepared for one pull request's open asks, and the head
// it was started on, without moving their state, so a prepared ask still counts as waiting until
// the operator opens it.
func (s *Store) AttachReviewSession(repo string, number int, sessionID, head string, now time.Time) error {
	_, err := s.exec(s.db, `UPDATE review_requests SET `+sessionColumns+`, updated_at = ?
		WHERE repo = ? AND number = ? AND state IN (?, ?)`,
		sessionID, head, sessionID, sessionID, now.UnixMilli(), repo, number, ReviewPending, ReviewStarted)
	return err
}

// ClosedReviewSessions is every unarchived session prepared for a review whose asks are all
// closed: it briefed a pull request the operator has since decided, removed or seen merge.
func (s *Store) ClosedReviewSessions() ([]string, error) {
	rows, err := s.query(s.read(), `SELECT DISTINCT r.session_id FROM review_requests r
		JOIN sessions s ON s.id = r.session_id
		WHERE s.archived = 0 AND r.state NOT IN (?, ?)
			AND NOT EXISTS (SELECT 1 FROM review_requests o
				WHERE o.session_id = r.session_id AND o.state IN (?, ?))
		ORDER BY r.session_id`, ReviewPending, ReviewStarted, ReviewPending, ReviewStarted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) CloseSessionReview(repo string, number int, now time.Time) error {
	_, err := s.exec(s.db, `UPDATE review_requests SET state = ?, updated_at = ?
		WHERE repo = ? AND number = ? AND trigger = 'session' AND state IN (?, ?)`,
		ReviewDismissed, now.UnixMilli(), repo, number, ReviewPending, ReviewStarted)
	return err
}

func (s *Store) SetSessionReviewDraft(repo string, number int, now time.Time) error {
	_, err := s.exec(s.db, `UPDATE review_requests SET draft = 1, updated_at = ?
		WHERE repo = ? AND number = ? AND trigger = 'session' AND state IN (?, ?)`,
		now.UnixMilli(), repo, number, ReviewPending, ReviewStarted)
	return err
}
