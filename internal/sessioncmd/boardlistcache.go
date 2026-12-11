package sessioncmd

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Extensions list the whole board from their pass callbacks, several of
// them in one pass and one of them several times. Between those listings
// the store memo already makes the row scan cheap, but every listing
// still paid for opening the board (the config load and its clone) and
// for the rest of runtime.list: the delegation overlay's inbox query,
// the hibernated set, the reach walk, the grants query and the building
// of every row. boardListCache shares one built listing across the
// repeats instead, and a shared listing does not even open the board.
//
// An entry is served only while everything the listing was built from
// still stands: the store counters (read before the build, never after,
// so a commit landing during it misses the tag and is caught next
// time), the config stamp LoadDir would hand out now, the tmux pane
// generation, and a pane listing still fresh by boardScan's own
// one-second rule. The built-at bound keeps a shared listing inside the
// same second of pane staleness a fresh listing already tolerates from
// the kept pane scan. Serving one is still a listing — BoardList's span
// and the caller's count are taken before the cache is asked — only
// cheaper.
//
// The counters are read on a read-only store of the cache's own, lazily
// opened: its total_changes never moves and data_version moves on
// every other connection's commits, which is every writer there is, so
// the pair is the same signal the store memo validates on without
// opening the board to ask. Callers get a copy they may mutate, as from
// a build: the slice and each row's Permissions. The cache keeps at
// most maxSharedBoardLists entries, one per distinct filter; clearing
// them all when full costs a rebuild, never a wrong answer.

const maxSharedBoardLists = 16

type boardListCache struct {
	mu         sync.Mutex
	entries    map[boardListKey]*sharedBoardList
	validation *store.Store
}

type boardListKey struct {
	id, name, directory, parent, after string
	status                             string
	includeArchived, includeTerminals  bool
	limit                              int
}

// boardListKeyOf is opts as a cache key, from the caller's spelling: two
// spellings that normalize to the same list (a padded status, limit 0
// and the default) simply miss. Extension is left out — only the span
// reads it, and the rows are the same whoever asked.
func boardListKeyOf(opts ListOptions) boardListKey {
	return boardListKey{
		id: opts.ID, name: opts.Name, directory: opts.Directory, parent: opts.Parent,
		after: opts.After, status: strings.Join(opts.Status, "\x00"),
		includeArchived: opts.IncludeArchived, includeTerminals: opts.IncludeTerminals,
		limit: opts.Limit,
	}
}

type sharedBoardList struct {
	stamp       string
	socket      string
	changes     int64
	dataVersion int64
	scanGen     uint64
	builtAt     time.Time
	list        SessionList
}

// boardListBuild is one BoardList call's claim on the cache: what a
// shared listing must still match, tagged before the build it may keep.
type boardListBuild struct {
	key         boardListKey
	stamp       string
	changes     int64
	dataVersion int64
	scanGen     uint64
	builtAt     time.Time
	cacheable   bool
}

// boardListBegin is the cache check at the top of BoardList: the shared
// listing for opts, copied, when one still stands; otherwise the build
// tag to keep this call's result under. It opens no board — the config
// stamp and the validation store's counters are the whole check.
func (s *Sessions) boardListBegin(opts ListOptions) (boardListBuild, SessionList, bool) {
	build := boardListBuild{
		key:     boardListKeyOf(opts),
		stamp:   config.Stamp(s.configDir),
		scanGen: tmux.PaneGeneration(),
		builtAt: time.Now(),
	}
	validation := s.boardListValidationStore()
	if validation == nil || build.stamp == "" {
		return build, SessionList{}, false
	}
	changes, version, err := validation.Generation()
	if err != nil {
		return build, SessionList{}, false
	}
	build.changes, build.dataVersion, build.cacheable = changes, version, true
	s.boardListCache.mu.Lock()
	entry := s.boardListCache.entries[build.key]
	s.boardListCache.mu.Unlock()
	if entry == nil || entry.stamp != build.stamp ||
		entry.changes != changes || entry.dataVersion != version ||
		entry.scanGen != build.scanGen || time.Since(entry.builtAt) >= boardScanAge {
		return build, SessionList{}, false
	}
	if _, fresh := s.boardScan.fresh(entry.socket, time.Now()); !fresh {
		return build, SessionList{}, false
	}
	return build, cloneSessionList(entry.list), true
}

// boardListValidationStore is the read-only handle the cache validates
// its generations on, opened on first use and kept for the Sessions'
// life. Nil when the board's database cannot be opened read-only yet —
// then nothing is shared and every listing builds as it did before.
func (s *Sessions) boardListValidationStore() *store.Store {
	s.boardListCache.mu.Lock()
	if s.boardListCache.validation != nil {
		validation := s.boardListCache.validation
		s.boardListCache.mu.Unlock()
		return validation
	}
	s.boardListCache.mu.Unlock()
	validation, err := store.OpenReadOnly(s.statePath())
	if err != nil {
		return nil
	}
	s.boardListCache.mu.Lock()
	defer s.boardListCache.mu.Unlock()
	if s.boardListCache.validation == nil {
		s.boardListCache.validation = validation
	} else {
		validation.Close()
		validation = s.boardListCache.validation
	}
	return validation
}

// finish keeps a built listing for the repeats behind it and hands the
// caller its own copy, or hands back the build itself when it could not
// be tagged. socket is the tmux socket the build's pane scan answered
// for, from the config it opened under.
func (b boardListBuild) finish(s *Sessions, socket string, built SessionList) SessionList {
	if !b.cacheable {
		return built
	}
	entry := &sharedBoardList{
		stamp: b.stamp, socket: socket, changes: b.changes, dataVersion: b.dataVersion,
		scanGen: b.scanGen, builtAt: b.builtAt, list: built,
	}
	s.boardListCache.mu.Lock()
	if s.boardListCache.entries == nil {
		s.boardListCache.entries = make(map[boardListKey]*sharedBoardList)
	}
	if _, kept := s.boardListCache.entries[b.key]; !kept && len(s.boardListCache.entries) >= maxSharedBoardLists {
		clear(s.boardListCache.entries)
	}
	s.boardListCache.entries[b.key] = entry
	s.boardListCache.mu.Unlock()
	return cloneSessionList(built)
}

func cloneSessionList(list SessionList) SessionList {
	out := list
	out.Sessions = slices.Clone(list.Sessions)
	for i := range out.Sessions {
		if permissions := list.Sessions[i].Permissions; permissions != nil {
			out.Sessions[i].Permissions = slices.Clone(permissions)
		}
	}
	return out
}
