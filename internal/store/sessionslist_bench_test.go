package store

import (
	"bufio"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The board the list benchmark reads: about the size the live one measured,
// 1050 rows of which 450 are live, each with a 10KB launch prompt.
const (
	listBenchRows   = 1050
	listBenchPrompt = 10 << 10
)

// procCounter reads one counter from a /proc/self file, such as syscr from
// io (read syscalls, which is every page SQLite preads) or VmRSS from status.
func procCounter(b *testing.B, file, name string) int64 {
	b.Helper()
	f, err := os.Open(filepath.Join("/proc/self", file))
	if err != nil {
		b.Skipf("no /proc: %v", err)
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		key, value, ok := strings.Cut(lines.Text(), ":")
		if !ok || key != name {
			continue
		}
		n, err := strconv.ParseInt(strings.Fields(value)[0], 10, 64)
		if err != nil {
			b.Fatal(err)
		}
		return n
	}
	b.Fatalf("no %s in /proc/self/%s", name, file)
	return 0
}

// seedListBench writes the benchmark board: listBenchRows rows over nine
// groups, four in seven of them filed away.
func seedListBench(b *testing.B) (*Store, string) {
	b.Helper()
	seed, path := openSharedStore(b)
	prompt := strings.Repeat("p", listBenchPrompt)
	for i := 0; i < listBenchRows; i++ {
		sess := sample(fmt.Sprintf("s%04d", i), fmt.Sprintf("g%d", i%9))
		sess.LaunchPrompt = prompt
		sess.PendingInputs = []string{"go on"}
		if err := seed.CreateSession(sess); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := seed.db.Exec(`UPDATE sessions SET archived = 1 WHERE rowid % 7 < 4`); err != nil {
		b.Fatal(err)
	}
	return seed, path
}

// BenchmarkListSessions is the session list's database read on a board the
// size of the live one, as main read it and with each change on top:
//
//   - main: no index and every column, so every row is read and sorted;
//   - index: sessions_list, so only live rows are read, already in order;
//   - lean: the list without inputs, which runtime.list now reads;
//   - cache: a 32MB page cache in place of the 2MB default;
//   - mmap: the database file mapped rather than read.
//
// Each runs on a connection that lists over and over, as a kept board handle
// does, either with nothing written in between ("idle") or with another
// connection committing one status change before every list ("written"),
// which is the poll pass and the mcp helpers on the live board. A commit by
// another connection empties this connection's page cache. preads/op is read
// syscalls per list.
//
// Neither pragma is set on the store. Measured one variant per process
// (2026-12-07), written: index+lean 8.9ms at 29MB VmRSS; the cache 12.6ms at
// 40MB, slower because every commit elsewhere throws the larger cache away;
// mmap 9.1ms at 42MB, every page any query touches mapped into every process
// that opens the store.
//
// CI never runs benchmarks, so this guards nothing there: it only reproduces
// the numbers above. Delete it if keeping it up costs more than they are worth.
func BenchmarkListSessions(b *testing.B) {
	seed, path := seedListBench(b)
	if _, err := seed.db.Exec(`DROP INDEX sessions_list`); err != nil {
		b.Fatal(err)
	}
	writer, err := connect(path)
	if err != nil {
		b.Fatal(err)
	}
	defer writer.Close()

	variants := []struct {
		name   string
		index  bool
		pragma string
		list   func(*Store) ([]Session, error)
	}{
		{"main", false, "", func(st *Store) ([]Session, error) { return st.ListSessions(false) }},
		{"index", true, "", func(st *Store) ([]Session, error) { return st.ListSessions(false) }},
		{"index+lean", true, "", func(st *Store) ([]Session, error) { return st.ListSessionsWithoutInputs(false) }},
		{"index+lean+cache", true, "&_pragma=cache_size(-32768)", func(st *Store) ([]Session, error) { return st.ListSessionsWithoutInputs(false) }},
		{"index+lean+mmap", true, "&_pragma=mmap_size(268435456)", func(st *Store) ([]Session, error) { return st.ListSessionsWithoutInputs(false) }},
	}
	for _, v := range variants {
		if v.index {
			if _, err := seed.db.Exec(`CREATE INDEX IF NOT EXISTS sessions_list ON sessions (archived, group_name, sort_order, created_at)`); err != nil {
				b.Fatal(err)
			}
		}
		for _, written := range []bool{false, true} {
			name := v.name + "/idle"
			if written {
				name = v.name + "/written"
			}
			b.Run(name, func(b *testing.B) {
				db, err := sql.Open("sqlite", path+busyTimeout+v.pragma)
				if err != nil {
					b.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				reader := &Store{db: db, path: path}
				defer reader.Close()
				if rows, err := v.list(reader); err != nil || len(rows) != 450 {
					b.Fatalf("listed %d live rows, want 450: %v", len(rows), err)
				}
				var reads int64
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if written {
						b.StopTimer()
						if _, err := writer.db.Exec(`UPDATE sessions SET last_status_at = ? WHERE id = 's0006'`, i); err != nil {
							b.Fatal(err)
						}
						b.StartTimer()
					}
					before := procCounter(b, "io", "syscr")
					if _, err := v.list(reader); err != nil {
						b.Fatal(err)
					}
					reads += procCounter(b, "io", "syscr") - before
				}
				b.StopTimer()
				b.ReportMetric(float64(reads)/float64(b.N), "preads/op")
				// Process-wide, so compare variants run one per process. A mapped
				// page counts toward VmRSS once touched, whether the file sits
				// on disk (RssFile) or in /dev/shm (RssShmem).
				b.ReportMetric(float64(procCounter(b, "status", "VmRSS")), "rssKB")
				b.ReportMetric(float64(procCounter(b, "status", "RssAnon")), "anonKB")
			})
		}
	}
}
