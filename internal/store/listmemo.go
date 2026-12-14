package store

import (
	"context"
	"slices"
)

// A board extension lists the whole board several times in one pass — the
// perf gate's passlister does it six times — and this handle's other reads
// in between write nothing. Every one of those listings paid for the same
// 200-row scan. listMemo keeps the last result per includeArchived and
// answers from it while the database has not moved, which two counters
// read off one connection report (see Generation): data_version, moved by
// every other connection's commits, and total_changes(), moved by that
// connection's own writes. Between them they cover both shapes of handle: separated
// reads validate on a read-only connection whose total_changes never
// moves, so data_version is the signal and the writer's commits move it;
// an unseparated handle validates on its writer's one connection, whose
// own commits move total_changes instead. The entry is tagged with the
// counters read before its query ran, never after: a commit that lands
// during the query is then missed by the tag and caught by the next
// validation, where tagging after would have served rows missing it as
// current.
//
// Callers get a copy they may mutate — the slice, and the two lists a row
// carries, PendingInputs and MigrationOpening. The copy costs a row copy
// (~600 bytes) against the scan it replaces.

// memoListWithoutInputs is ListSessionsWithoutInputs behind the memo, and
// memoListFull is ListSessions behind the same one: the poller reads the
// full list at the top of a pass and again mid-pass (its inbox context),
// and between passes for its views, so a generation that has not moved
// since the last read answers those too. The memoised value is the rows
// exactly as scanned — no config interpretation rides along, which the
// callers apply per pass on the copies they are handed — so the counter
// pair alone is the whole validation, and exact: a hit serves rows no
// commit has touched since they were scanned, a miss rescans. A store
// with no file to share (an in-memory database) keeps no memo, as
// SeparateReads keeps no pool: a second connection could not see the same
// database to validate against.
func (s *Store) memoListWithoutInputs(includeArchived bool) ([]Session, error) {
	return s.memoList(includeArchived, false)
}

func (s *Store) memoListFull(includeArchived bool) ([]Session, error) {
	return s.memoList(includeArchived, true)
}

func (s *Store) memoList(includeArchived, full bool) ([]Session, error) {
	columns := sessionRowColumnsWithoutInputs
	slotIndex := boolIndex(includeArchived)
	if full {
		columns = sessionRowColumns
		slotIndex += 2
	}
	if !onDisk(s.path) {
		return s.listSessions(columns, includeArchived)
	}
	s.listMemoMu.Lock()
	defer s.listMemoMu.Unlock()
	var entry listMemoEntry
	changes, version, err := s.Generation()
	if err != nil {
		return s.listSessions(columns, includeArchived)
	}
	entry.changes, entry.dataVersion = changes, version
	slot := &s.listMemo[slotIndex]
	if kept := *slot; kept != nil && kept.changes == entry.changes && kept.dataVersion == entry.dataVersion {
		return cloneListedSessions(kept.rows), nil
	}
	rows, err := s.listSessions(columns, includeArchived)
	if err != nil {
		return nil, err
	}
	entry.rows = rows
	*slot = &entry
	return cloneListedSessions(rows), nil
}

// Generation is the counter pair the listing memo validates on:
// total_changes() on the read connection, and data_version. A caller
// tagging work with the pair must read it before the work, never after,
// for the reason memoListWithoutInputs gives. An error means no
// generation could be read and no validation is possible.
//
// Both counters belong to the connection they are read on, so every read
// of them is on the same one: the store's one connection, or once
// SeparateReads has opened a pool, the connection it holds for this.
func (s *Store) Generation() (changes, dataVersion int64, err error) {
	if gen := s.readGen.Load(); gen != nil {
		s.genMu.Lock()
		defer s.genMu.Unlock()
		err = gen.QueryRowContext(context.Background(), generationQuery).Scan(&changes, &dataVersion)
		return changes, dataVersion, err
	}
	err = s.queryRow(s.db, generationQuery).Scan(&changes, &dataVersion)
	return changes, dataVersion, err
}

const generationQuery = `SELECT total_changes(), data_version FROM pragma_data_version()`

type listMemoEntry struct {
	changes     int64
	dataVersion int64
	rows        []Session
}

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// cloneListedSessions is a listing's rows with each row's two lists copied
// too, so a caller appending to or editing what it was handed cannot reach
// the memo's rows. An empty list stays empty and non-nil, as a scan
// leaves it.
func cloneListedSessions(rows []Session) []Session {
	out := slices.Clone(rows)
	for i := range out {
		out[i].PendingInputs = cloneStringList(out[i].PendingInputs)
		out[i].MigrationOpening = cloneStringList(out[i].MigrationOpening)
	}
	return out
}

func cloneStringList(list []string) []string {
	if list == nil {
		return nil
	}
	if cloned := slices.Clone(list); cloned != nil {
		return cloned
	}
	return []string{}
}
