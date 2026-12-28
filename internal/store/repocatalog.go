package store

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// The repository catalog is what the signed-in GitHub account can see, kept so a short name a
// session writes ("widgets#12") can be resolved without a GitHub request per name. Terminal text
// is anyone's to write, so nothing it contains may drive API traffic beyond the bounded refresh
// below.
//
// The rule behind every choice here is that a missing link costs the reader a search, while a
// wrong one looks right and may precede a merge approval. So the catalog only ever says "this
// short name means one owner" from a complete listing, and everything else it learns can only add
// owners to a name, never take one away:
//
//   - A listing is written in one transaction, after every page of it succeeded. A complete one
//     marks what it saw confirmed; a partial one (an error, a withheld organisation, a spent
//     budget) adds what it saw unconfirmed. A short name is known only when one of its
//     repositories is confirmed, so a partial listing can make a known name ambiguous but never
//     make an unknown one unique.
//   - Nothing is deleted. A repository that drops out of a listing stays as evidence that its
//     name has more than one owner.
//   - Repositories are keyed by GitHub's ID, and every owner and name an ID was seen under stays a
//     candidate for that name, so a rename or a transfer leaves the old name where it was.
//   - Everything is keyed by host and viewer, so an account switch reads another catalog.
//
// Refresh is one full listing a day per machine, claimed with a lease (several board processes
// share this database, and a crashed one must not hold it), brought forward at most once an hour
// by a short name nobody knows, and never by a name a listing failed to find within the day.

// CatalogRepo is one repository a listing returned.
type CatalogRepo struct {
	ID                      int64
	Owner, Name             string
	Fork                    bool
	ParentOwner, ParentName string
	Archived                bool
}

// CatalogListing is one finished listing, for FinishCatalogRefresh.
type CatalogListing struct {
	Repos []CatalogRepo
	// Complete says every page succeeded with no error and nothing was withheld.
	Complete bool
}

// CatalogState is a viewer's refresh row.
type CatalogState struct {
	CompleteAt, ListedAt, NextAt, EarlyAt time.Time
	LeaseHolder                           string
	LeaseUntil                            time.Time
	// Generation moves on every write that changes what Known returns.
	Generation int64
}

// Refresh timing. The day is the daily listing; the hour is the most often a short name nobody
// knows can bring it forward; a name a listing could not find stays missed for MissedFor.
const (
	CatalogInterval   = 24 * time.Hour
	CatalogEarlyEvery = time.Hour
	CatalogMissedFor  = 24 * time.Hour
	// catalogWantedCap bounds the names waiting for a listing, so a pane full of junk cannot
	// grow the table without limit.
	catalogWantedCap = 200
)

// ErrNoRepoCatalog is a catalog write on a database that has yet to apply its migration.
var ErrNoRepoCatalog = errors.New("this database cannot store the repository catalog until the board migrates it")

// ErrCatalogLeaseLost is a finished listing whose lease another process has since taken: that
// process writes its own, and this one's result is dropped.
var ErrCatalogLeaseLost = errors.New("another process holds the repository catalog lease")

// hasRepoCatalog reports whether the database has the catalog tables. A process held behind its
// build's migrations opens without them (see migrationRunsWithout); short names then resolve
// from the checkout alone, as before the catalog existed.
func (s *Store) hasRepoCatalog() bool {
	if s.repoCatalog.Load() {
		return true
	}
	var n int
	if s.read().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN
		('repo_catalog', 'repo_catalog_names', 'repo_catalog_refresh', 'repo_catalog_wanted')`).Scan(&n) != nil || n != 4 {
		return false
	}
	s.repoCatalog.Store(true)
	return true
}

func catalogKey(host, viewer string) (string, string) {
	return strings.ToLower(strings.TrimSpace(host)), strings.ToLower(strings.TrimSpace(viewer))
}

// CatalogState reads a viewer's refresh row; the zero state when there is none.
func (s *Store) CatalogState(host, viewer string) (CatalogState, error) {
	if !s.hasRepoCatalog() {
		return CatalogState{}, nil
	}
	host, viewer = catalogKey(host, viewer)
	var state CatalogState
	var complete, listed, next, early, until int64
	err := s.queryRow(s.read(), `SELECT complete_at, listed_at, next_at, early_at, lease_holder, lease_until, generation
		FROM repo_catalog_refresh WHERE host = ? AND viewer = ?`, host, viewer).
		Scan(&complete, &listed, &next, &early, &state.LeaseHolder, &until, &state.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogState{}, nil
	}
	if err != nil {
		return CatalogState{}, err
	}
	state.CompleteAt, state.ListedAt, state.NextAt = decodeTime(complete), decodeTime(listed), decodeTime(next)
	state.EarlyAt, state.LeaseUntil = decodeTime(early), decodeTime(until)
	return state, nil
}

// ClaimCatalogRefresh takes the lease to list a viewer's repositories when a listing is due and
// nobody holds an unexpired lease. One statement under the write lock, so of two processes asking
// at once exactly one is told yes. The lease runs for lease; a holder that crashes stops holding
// it when it runs out.
func (s *Store) ClaimCatalogRefresh(host, viewer, holder string, now time.Time, lease time.Duration) (bool, error) {
	if !s.hasRepoCatalog() {
		return false, nil
	}
	host, viewer = catalogKey(host, viewer)
	if viewer == "" || holder == "" {
		return false, nil
	}
	at := encodeTime(now)
	result, err := s.exec(s.db, `INSERT INTO repo_catalog_refresh (host, viewer, lease_holder, lease_until)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (host, viewer) DO UPDATE SET lease_holder = excluded.lease_holder, lease_until = excluded.lease_until
		WHERE repo_catalog_refresh.next_at <= ? AND repo_catalog_refresh.lease_until <= ?`,
		host, viewer, holder, encodeTime(now.Add(lease)), at, at)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// ReleaseCatalogRefresh gives the lease back after a listing that produced nothing to write,
// keeping the last snapshot as it was. next is when the next listing may start: a quota's reset,
// or a backoff.
func (s *Store) ReleaseCatalogRefresh(host, viewer, holder string, next time.Time) error {
	if !s.hasRepoCatalog() {
		return nil
	}
	host, viewer = catalogKey(host, viewer)
	_, err := s.exec(s.db, `UPDATE repo_catalog_refresh SET lease_holder = '', lease_until = 0, next_at = ?
		WHERE host = ? AND viewer = ? AND lease_holder = ?`, encodeTime(next), host, viewer, holder)
	return err
}

// FinishCatalogRefresh writes a listing and gives the lease back, in one transaction. It writes
// nothing when holder no longer holds the lease (ErrCatalogLeaseLost). next is when the next
// listing may start.
//
// Every repository listed is upserted by ID with the owner and name it now has, and that owner
// and name join its names. A complete listing marks what it saw confirmed and records when it
// finished; a partial one leaves confirmation as it was. Short names waiting on a listing are
// settled: found ones are dropped, the rest are missed from now.
func (s *Store) FinishCatalogRefresh(host, viewer, holder string, listing CatalogListing, now, next time.Time) error {
	if !s.hasRepoCatalog() {
		return ErrNoRepoCatalog
	}
	host, viewer = catalogKey(host, viewer)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var current string
	err = tx.QueryRow(`SELECT lease_holder FROM repo_catalog_refresh WHERE host = ? AND viewer = ?`, host, viewer).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current != holder) {
		return ErrCatalogLeaseLost
	}
	if err != nil {
		return err
	}

	confirmed := 0
	if listing.Complete {
		confirmed = 1
	}
	at := encodeTime(now)
	upsertRepo, err := tx.Prepare(`INSERT INTO repo_catalog
		(host, viewer, repo_id, owner, name, fork, parent_owner, parent_name, archived, confirmed, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (host, viewer, repo_id) DO UPDATE SET owner = excluded.owner, name = excluded.name,
			fork = excluded.fork, parent_owner = excluded.parent_owner, parent_name = excluded.parent_name,
			archived = excluded.archived, confirmed = max(repo_catalog.confirmed, excluded.confirmed),
			last_seen = excluded.last_seen`)
	if err != nil {
		return err
	}
	defer upsertRepo.Close()
	upsertName, err := tx.Prepare(`INSERT INTO repo_catalog_names (host, viewer, repo_id, owner, name, confirmed, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (host, viewer, repo_id, owner, name) DO UPDATE SET
			confirmed = max(repo_catalog_names.confirmed, excluded.confirmed), last_seen = excluded.last_seen`)
	if err != nil {
		return err
	}
	defer upsertName.Close()

	found := map[string]bool{}
	for _, repo := range listing.Repos {
		if repo.ID == 0 || repo.Owner == "" || repo.Name == "" {
			continue
		}
		if _, err := upsertRepo.Exec(host, viewer, repo.ID, repo.Owner, repo.Name, boolInt(repo.Fork),
			repo.ParentOwner, repo.ParentName, boolInt(repo.Archived), confirmed, at); err != nil {
			return err
		}
		if _, err := upsertName.Exec(host, viewer, repo.ID, repo.Owner, repo.Name, confirmed, at); err != nil {
			return err
		}
		found[strings.ToLower(repo.Name)] = true
		if repo.ParentName != "" {
			found[strings.ToLower(repo.ParentName)] = true
		}
	}

	if err := settleWanted(tx, host, viewer, found, at); err != nil {
		return err
	}

	completeAt := "complete_at"
	if listing.Complete {
		completeAt = "?"
	}
	args := []any{encodeTime(next), at}
	if listing.Complete {
		args = append(args, at)
	}
	args = append(args, host, viewer)
	if _, err := tx.Exec(`UPDATE repo_catalog_refresh SET lease_holder = '', lease_until = 0, next_at = ?,
		listed_at = ?, complete_at = `+completeAt+`, generation = generation + 1
		WHERE host = ? AND viewer = ?`, args...); err != nil {
		return err
	}
	return tx.Commit()
}

// settleWanted settles the names waiting on a listing against what it found.
func settleWanted(tx *sql.Tx, host, viewer string, found map[string]bool, at int64) error {
	rows, err := tx.Query(`SELECT name FROM repo_catalog_wanted WHERE host = ? AND viewer = ? AND missed_at = 0`, host, viewer)
	if err != nil {
		return err
	}
	var hit, missed []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		if found[strings.ToLower(name)] {
			hit = append(hit, name)
		} else {
			missed = append(missed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range hit {
		if _, err := tx.Exec(`DELETE FROM repo_catalog_wanted WHERE host = ? AND viewer = ? AND name = ?`, host, viewer, name); err != nil {
			return err
		}
	}
	for _, name := range missed {
		if _, err := tx.Exec(`UPDATE repo_catalog_wanted SET missed_at = ? WHERE host = ? AND viewer = ? AND name = ?`, at, host, viewer, name); err != nil {
			return err
		}
	}
	return nil
}

// RequestCatalogNames records short names the catalog did not hold and may bring the next listing
// forward to look for them. It reports whether it did.
//
// It brings the listing forward only when no early listing started within CatalogEarlyEvery and
// at least one name is not missed: a listing looked for it within CatalogMissedFor and did not
// find it. However much junk a pane holds, that is one listing an hour at most, and one a day for
// any one name.
func (s *Store) RequestCatalogNames(host, viewer string, names []string, now time.Time) (bool, error) {
	if !s.hasRepoCatalog() || len(names) == 0 {
		return false, nil
	}
	host, viewer = catalogKey(host, viewer)
	if viewer == "" {
		return false, nil
	}
	// No more names than could ever wait, so one call's work under the write lock is bounded too.
	names = names[:min(len(names), catalogWantedCap)]
	at := encodeTime(now)
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM repo_catalog_wanted WHERE host = ? AND viewer = ? AND missed_at != 0 AND missed_at <= ?`,
		host, viewer, encodeTime(now.Add(-CatalogMissedFor))); err != nil {
		return false, err
	}
	var waiting int
	if err := tx.QueryRow(`SELECT count(*) FROM repo_catalog_wanted WHERE host = ? AND viewer = ?`, host, viewer).Scan(&waiting); err != nil {
		return false, err
	}

	eligible := false
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		var missed int64
		err := tx.QueryRow(`SELECT missed_at FROM repo_catalog_wanted WHERE host = ? AND viewer = ? AND name = ?`,
			host, viewer, name).Scan(&missed)
		switch {
		case err == nil && missed != 0:
			continue // looked for within the day and not found
		case err == nil:
			eligible = true // already waiting on a listing
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return false, err
		}
		if waiting >= catalogWantedCap {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO repo_catalog_wanted (host, viewer, name, asked_at) VALUES (?, ?, ?, ?)`,
			host, viewer, name, at); err != nil {
			return false, err
		}
		waiting++
		eligible = true
	}
	if !eligible {
		return false, tx.Commit()
	}
	// The first listing a viewer has is due from the start, so a missing row brings nothing
	// forward; ClaimCatalogRefresh makes it.
	result, err := tx.Exec(`UPDATE repo_catalog_refresh SET next_at = ?, early_at = ?
		WHERE host = ? AND viewer = ? AND next_at > ? AND early_at <= ?`,
		at, at, host, viewer, at, encodeTime(now.Add(-CatalogEarlyEvery)))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, tx.Commit()
}

// KnownRepos is the catalog as worklink.Context.Known takes it: each lowercased short name mapped
// to every "owner/name" the catalog holds for it, sorted, a fork's parent included. It is nil
// until a complete listing backs it, and a name appears only when a complete listing confirmed
// one of its repositories.
func (s *Store) KnownRepos(host, viewer string) (map[string][]string, error) {
	if !s.hasRepoCatalog() {
		return nil, nil
	}
	state, err := s.CatalogState(host, viewer)
	if err != nil || state.CompleteAt.IsZero() {
		return nil, err
	}
	host, viewer = catalogKey(host, viewer)

	candidates := map[string]map[string]bool{}
	confirmed := map[string]bool{}
	add := func(short, full string, sure bool) {
		short = strings.ToLower(short)
		if candidates[short] == nil {
			candidates[short] = map[string]bool{}
		}
		candidates[short][full] = true
		confirmed[short] = confirmed[short] || sure
	}

	rows, err := s.query(s.read(), `SELECT owner, name, confirmed FROM repo_catalog_names WHERE host = ? AND viewer = ?`, host, viewer)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var owner, name string
		var sure bool
		if err := rows.Scan(&owner, &name, &sure); err != nil {
			rows.Close()
			return nil, err
		}
		add(name, owner+"/"+name, sure)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A fork's parent is a candidate for the fork's own name, with the fork's confirmation, and
	// for the parent's name once something confirmed already holds it: an unconfirmed name only
	// ever gains owners, never a unique one.
	type parent struct{ forkName, owner, name string }
	var parents []parent
	rows, err = s.query(s.read(), `SELECT name, parent_owner, parent_name, confirmed FROM repo_catalog
		WHERE host = ? AND viewer = ? AND fork = 1 AND parent_owner != '' AND parent_name != ''`, host, viewer)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p parent
		var sure bool
		if err := rows.Scan(&p.forkName, &p.owner, &p.name, &sure); err != nil {
			rows.Close()
			return nil, err
		}
		add(p.forkName, p.owner+"/"+p.name, sure)
		parents = append(parents, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, p := range parents {
		add(p.name, p.owner+"/"+p.name, false)
	}

	known := map[string][]string{}
	for short, fulls := range candidates {
		if !confirmed[short] {
			continue
		}
		list := make([]string, 0, len(fulls))
		for full := range fulls {
			list = append(list, full)
		}
		known[short] = dedupeFold(list)
	}
	return known, nil
}

// dedupeFold sorts names and drops ones equal but for case, which GitHub treats as the same
// repository.
func dedupeFold(names []string) []string {
	slices.SortFunc(names, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return slices.CompactFunc(names, strings.EqualFold)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
