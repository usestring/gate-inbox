package store

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
)

// readConns is how many read-only connections SeparateReads keeps. A read
// holds one only for its own statement, so a few let the event loop, a poll
// pass and an extension read at once without one queueing on another.
const readConns = 4

// SeparateReads gives this store's reads connections of their own.
//
// A store writes on one connection (SetMaxOpenConns(1), see connect), and
// without this call every read queues on that connection too. WAL lets a
// reader through while another connection writes, but a read queued on the
// writer's own connection waits for whatever that connection is doing: a poll
// pass's statements, an extension's, or a write waiting out another process's
// write lock for up to busy_timeout. A board whose event loop reads a setting
// behind that freezes for as long as it lasts.
//
// After this call every read goes to a pool of read-only connections to the
// same file, and only writes and transactions use the one connection. A read
// still sees every write this store has committed: each read here is a
// transaction of its own, started after the write's call returned. It cannot
// see inside a transaction that is still open, which it never could: the one
// connection belonged to that transaction until it ended.
//
// It is for a long-lived store, such as the board's. The pool costs a
// connection, which a store opened for one request would pay for nothing. A
// store SQLite keeps in memory has no file for a second connection to share,
// so it keeps reading on its one connection. A second call does nothing.
func (s *Store) SeparateReads() error {
	if s.reads.Load() != nil || !onDisk(s.path) {
		return nil
	}
	abs, err := filepath.Abs(s.path)
	if err != nil {
		return err
	}
	dsn := (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	// One more than readConns: Generation holds one for good.
	db.SetMaxOpenConns(readConns + 1)
	db.SetMaxIdleConns(readConns + 1)
	if err := db.Ping(); err != nil {
		db.Close()
		return err
	}
	// The counters Generation reads belong to the connection they are read
	// on, so they are read on one connection held for the store's life, not
	// on whichever pooled one is free. SQLite only promises data_version
	// differs between two reads on the same connection when another has
	// committed in between; two pooled connections can report the same
	// value across a commit. The listing memo, tagged on one and validated
	// on another, then served rows from before the commit as current, and
	// a poll pass re-derived a status move it had already stored and
	// reported it again.
	gen, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return err
	}
	if !s.reads.CompareAndSwap(nil, db) {
		gen.Close()
		db.Close()
		return nil
	}
	s.readGen.Store(gen)
	// Whatever was memoised before this was tagged on the writer's
	// connection, whose counters say nothing about gen's.
	s.listMemoMu.Lock()
	s.listMemo = [4]*listMemoEntry{}
	s.listMemoMu.Unlock()
	return nil
}

// read is the handle a read-only statement runs on: the read pool once
// SeparateReads has opened one, the store's one connection otherwise.
//
// Only a statement that writes nothing may use it. The pool is opened
// read-only, so a write sent here fails rather than landing out of order
// with the store's other writes. A statement that must see this
// connection's own state, such as PRAGMA schema_version straight after a
// migration on it, stays on db as well.
func (s *Store) read() *sql.DB {
	if reads := s.reads.Load(); reads != nil {
		return reads
	}
	return s.db
}

// onDisk reports whether path names a file a second connection can open,
// rather than a database SQLite keeps in memory for one connection alone.
func onDisk(path string) bool {
	return path != "" && path != ":memory:" && !strings.HasPrefix(path, "file::memory:") && !strings.Contains(path, "mode=memory")
}
