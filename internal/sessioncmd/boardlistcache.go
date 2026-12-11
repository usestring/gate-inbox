package sessioncmd

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Extensions list the whole board from their pass callbacks, several of
// them in one pass and one of them several times. Between those listings
// the store memo already makes the row scan cheap, but every listing
// still paid for the rest of runtime.list: the delegation overlay's
// inbox query, the hibernated set, the reach walk, the grants query and
// the building of every row. boardListCache shares one built listing
// across the repeats instead.
//
// An entry is served only while everything the listing was built from
// still stands: the store counters (read before the build, never after,
// so a commit landing during it misses the tag and is caught next time),
// the tmux pane generation, a pane listing still fresh by boardScan's
// own rule, and the shell tools and socket the build read the config
// through. The built-at bound keeps a shared listing inside the same
// second of pane staleness a fresh listing already tolerates from the
// kept pane scan. Serving one is still a listing — BoardList's span and
// the caller's count are taken before the cache is asked — only cheaper.
//
// Callers get a copy they may mutate, as from a build: the slice and
// each row's Permissions. The cache keeps at most maxSharedBoardLists
// entries, one per distinct filter; clearing them all when full costs a
// rebuild, never a wrong answer.

const maxSharedBoardLists = 16

type boardListCache struct {
	mu      sync.Mutex
	entries map[boardListKey]*sharedBoardList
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
	signature            string
	changes, dataVersion int64
	scanGen              uint64
	builtAt              time.Time
	list                 SessionList
}

// boardListBuild is one BoardList call's claim on the cache: what a
// shared listing must still match, tagged before the build it may keep.
type boardListBuild struct {
	key         boardListKey
	signature   string
	changes     int64
	dataVersion int64
	scanGen     uint64
	builtAt     time.Time
	cacheable   bool
}

// boardListBegin is the cache check at the top of BoardList: the shared
// listing for opts, copied, when one still stands; otherwise the build
// tag to keep this call's result under.
func (s *Sessions) boardListBegin(r *runtime, opts ListOptions) (boardListBuild, SessionList, bool) {
	build := boardListBuild{
		key:       boardListKeyOf(opts),
		signature: shellSignature(r.cfg),
		scanGen:   tmux.PaneGeneration(),
		builtAt:   time.Now(),
	}
	changes, version, err := r.store.Generation()
	if err != nil {
		return build, SessionList{}, false
	}
	build.changes, build.dataVersion, build.cacheable = changes, version, true
	s.boardListCache.mu.Lock()
	entry := s.boardListCache.entries[build.key]
	s.boardListCache.mu.Unlock()
	if entry == nil || entry.signature != build.signature ||
		entry.changes != changes || entry.dataVersion != version ||
		entry.scanGen != build.scanGen || time.Since(entry.builtAt) >= boardScanAge {
		return build, SessionList{}, false
	}
	if _, fresh := s.boardScan.fresh(r.cfg.TmuxSocket, time.Now()); !fresh {
		return build, SessionList{}, false
	}
	return build, cloneSessionList(entry.list), true
}

// finish keeps a built listing for the repeats behind it and hands the
// caller its own copy, or hands back the build itself when no generation
// could be read to tag it with.
func (b boardListBuild) finish(s *Sessions, built SessionList) SessionList {
	if !b.cacheable {
		return built
	}
	entry := &sharedBoardList{
		signature: b.signature, changes: b.changes, dataVersion: b.dataVersion,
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

// shellSignature is the part of the config a listing reads: which tools
// are shells (they filter terminals and hold no parent) and the tmux
// socket its pane scan answers for.
func shellSignature(cfg config.Config) string {
	shells := make([]string, 0, len(cfg.Tools))
	for name, tool := range cfg.Tools {
		if tool.Shell {
			shells = append(shells, name)
		}
	}
	slices.Sort(shells)
	return cfg.TmuxSocket + "\x00" + strings.Join(shells, "\x00")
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
