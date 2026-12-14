package store

import (
	"context"
	"database/sql"
)

// QueryContext re-prepares its statement on every call, and on the perf
// gate's board modernc's prepare was 11% of all sampled CPU (0.17 s of
// 1.52 s) — the poll pass, the extensions' listings and the tools all
// repreparing the same static SQL thousands of times a minute. The
// store caches one *sql.Stmt per (pool, exact query text) instead:
// prepared once per handle, executed anywhere. A statement is the
// pool's, not a connection's — database/sql checks out a connection per
// execution — so the read pool and the writer need separate caches,
// keyed by the *sql.DB they were prepared on.
//
// Dynamic SQL (an IN list sized by its arguments) keys by its text like
// everything else; the bound keeps the odd texts from growing the cache
// without limit. Past the bound a text simply runs unprepared, as it
// did before the cache — evicting would close statements another
// goroutine may be about to execute, and the graceful fallback makes
// eviction unnecessary: the bound is sized above every static text in
// the store (440 distinct literals today, templates resolved to a
// handful more), so what falls back unprepared is only a dynamic text
// beyond the bound, never a hot static one that arrived late.
//
// Schema changes do not strand a cached statement: modernc reprepares
// on SQLITE_SCHEMA (see TestCachedStmtSurvivesAlter), and a statement
// whose text no longer prepares fails then exactly as a fresh prepare
// would. Statements are closed with the store (Close). Inside a
// transaction the cached statement is bound with tx.Stmt by beginTx,
// which prepares before Begin: preparing on the writer pool from
// inside a transaction would wait on a connection for the pool's one
// connection the transaction already holds.

const maxCachedStmtsPerPool = 1024

// prepared is the cached statement for query on db, preparing it on
// first use. The prepare runs outside the lock: it may wait for a pool
// connection, and holding the lock across that wait would stall every
// other cache user behind it. A nil statement with no error means the
// pool's cache is full: the caller runs the query uncached, as before
// the cache existed. The hot texts claim their slots from a handle's
// first passes, long before the odd dynamic texts arrive.
func (s *Store) prepared(db *sql.DB, query string) (*sql.Stmt, error) {
	s.stmtMu.Lock()
	if s.stmts == nil {
		s.stmts = make(map[*sql.DB]map[string]*sql.Stmt)
	}
	if byQuery := s.stmts[db]; byQuery != nil {
		if stmt := byQuery[query]; stmt != nil {
			s.stmtMu.Unlock()
			return stmt, nil
		}
		if len(byQuery) >= maxCachedStmtsPerPool {
			s.stmtMu.Unlock()
			return nil, nil
		}
	}
	s.stmtMu.Unlock()

	stmt, err := db.PrepareContext(context.Background(), query)
	if err != nil {
		return nil, err
	}

	s.stmtMu.Lock()
	defer s.stmtMu.Unlock()
	byQuery := s.stmts[db]
	if byQuery == nil {
		byQuery = make(map[string]*sql.Stmt)
		s.stmts[db] = byQuery
	}
	if existing := byQuery[query]; existing != nil {
		stmt.Close()
		return existing, nil
	}
	if len(byQuery) >= maxCachedStmtsPerPool {
		stmt.Close()
		return nil, nil
	}
	byQuery[query] = stmt
	return stmt, nil
}

// beginTx begins a transaction on the writer and binds a cached
// statement for each query to it, prepared before Begin for the reason
// the file comment gives. The bound statements are closed with the
// transaction; do not close them.
func (s *Store) beginTx(queries ...string) (*sql.Tx, []*sql.Stmt, error) {
	prepared := make([]*sql.Stmt, len(queries))
	for i, query := range queries {
		stmt, err := s.prepared(s.db, query)
		if err != nil {
			return nil, nil, err
		}
		prepared[i] = stmt
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	stmts := make([]*sql.Stmt, len(queries))
	for i, stmt := range prepared {
		if stmt == nil { // cache full: prepare in the transaction, as before.
			txStmt, err := tx.PrepareContext(context.Background(), queries[i])
			if err != nil {
				tx.Rollback()
				return nil, nil, err
			}
			stmts[i] = txStmt
			continue
		}
		stmts[i] = tx.StmtContext(context.Background(), stmt)
	}
	return tx, stmts, nil
}

// query, queryRow and exec are s.db's and s.read()'s Query, QueryRow
// and Exec through the cache. A prepare failure falls back to the
// direct call, so the error a caller sees is the one it would have seen
// uncached.
func (s *Store) query(db *sql.DB, query string, args ...any) (*sql.Rows, error) {
	stmt, err := s.prepared(db, query)
	if err != nil || stmt == nil {
		return db.QueryContext(context.Background(), query, args...)
	}
	return stmt.QueryContext(context.Background(), args...)
}

func (s *Store) queryRow(db *sql.DB, query string, args ...any) *sql.Row {
	stmt, err := s.prepared(db, query)
	if err != nil || stmt == nil {
		return db.QueryRowContext(context.Background(), query, args...)
	}
	return stmt.QueryRowContext(context.Background(), args...)
}

func (s *Store) exec(db *sql.DB, query string, args ...any) (sql.Result, error) {
	stmt, err := s.prepared(db, query)
	if err != nil || stmt == nil {
		return db.ExecContext(context.Background(), query, args...)
	}
	return stmt.ExecContext(context.Background(), args...)
}

func (s *Store) closeStmts() {
	s.stmtMu.Lock()
	cached := s.stmts
	s.stmts = nil
	s.stmtMu.Unlock()
	for _, byQuery := range cached {
		for _, stmt := range byQuery {
			stmt.Close()
		}
	}
}
