package store

import (
	"fmt"
	"testing"
)

// A cached statement keeps working after another connection alters its
// table: modernc reprepares on the schema change rather than failing
// the execution. Without this a long-lived handle's cache would strand
// on the first migration another process lands.
func TestCachedStmtSurvivesAlter(t *testing.T) {
	st, path := openSharedStore(t)
	if _, err := st.exec(st.db, `CREATE TABLE stmtprobe (id TEXT PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.exec(st.db, `INSERT INTO stmtprobe VALUES ('one', 'x')`); err != nil {
		t.Fatal(err)
	}
	var v string
	read := func() {
		t.Helper()
		if err := st.queryRow(st.db, `SELECT v FROM stmtprobe WHERE id = ?`, "one").Scan(&v); err != nil {
			t.Fatalf("cached read: %v", err)
		}
	}
	read()
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.exec(other.db, `ALTER TABLE stmtprobe ADD COLUMN w TEXT DEFAULT ''`); err != nil {
		t.Fatal(err)
	}
	read()
	if _, err := st.exec(st.db, `INSERT INTO stmtprobe (id, v) VALUES (?, ?)`, "two", "y"); err != nil {
		t.Fatalf("cached insert after alter: %v", err)
	}
}

// The cache is per pool: a statement prepared on the writer works, and
// reads on separated connections prepare their own and work too.
func TestCachedStmtPerPool(t *testing.T) {
	st := newTestStore(t) // SeparateReads already called by the helper.
	if err := st.CreateSession(sample("s01", "g")); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Get("s01"); err != nil || got.ID != "s01" {
		t.Fatalf("Get on separated reads = %v, %v", got.ID, err)
	}
	if _, err := st.exec(st.db, `UPDATE sessions SET acked = 1 WHERE id = ?`, "s01"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Get("s01"); err != nil || got.ID != "s01" {
		t.Fatalf("Get after writer exec = %v, %v", got.ID, err)
	}
	st.stmtMu.Lock()
	pools := len(st.stmts)
	st.stmtMu.Unlock()
	if pools < 2 {
		t.Fatalf("cached pools = %d, want writer and read pool separate", pools)
	}
}

// Distinct texts past the bound stop being cached rather than growing
// the cache without limit, and queries keep working uncached.
func TestStmtCacheBounded(t *testing.T) {
	st := newTestStore(t)
	for i := range maxCachedStmtsPerPool + 5 {
		var one int
		text := fmt.Sprintf(`SELECT 1 /* %d */`, i)
		if err := st.queryRow(st.db, text).Scan(&one); err != nil {
			t.Fatal(err)
		}
	}
	st.stmtMu.Lock()
	cached := len(st.stmts[st.db])
	st.stmtMu.Unlock()
	if cached > maxCachedStmtsPerPool {
		t.Fatalf("cached statements = %d, want at most %d", cached, maxCachedStmtsPerPool)
	}
	if err := st.CreateSession(sample("s01", "g")); err != nil {
		t.Fatalf("query past the bound: %v", err)
	}
}

// A query that does not prepare gets the direct call's error, as it
// would have uncached.
func TestCachedQueryBadSQL(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.query(st.db, `SELECT FROM nowhere`); err == nil {
		t.Fatal("bad query returned no error")
	}
}
