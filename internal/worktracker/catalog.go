package worktracker

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// CatalogStore keeps the repository catalog: what the signed-in GitHub account can see, so a
// short name a session writes can be told from one that means two repositories without a GitHub
// request per name. *store.Store implements it; internal/store/repocatalog.go says how it is
// trusted.
type CatalogStore interface {
	CatalogState(host, viewer string) (store.CatalogState, error)
	ClaimCatalogRefresh(host, viewer, holder string, now time.Time, lease time.Duration) (bool, error)
	ReleaseCatalogRefresh(host, viewer, holder string, next time.Time) error
	FinishCatalogRefresh(host, viewer, holder string, listing store.CatalogListing, now, next time.Time) error
	RequestCatalogNames(host, viewer string, names []string, now time.Time) (bool, error)
	KnownRepos(host, viewer string) (map[string][]string, error)
}

// Catalog timing on the tracker's side. The store decides when a listing is due; these decide
// how long one may run before another process may take over, how often the tracker re-checks
// which account gh is signed in as, and how long it waits after a listing that wrote nothing or
// only part.
const (
	catalogLease         = 10 * time.Minute
	catalogViewerEvery   = time.Hour
	catalogFailedBackoff = time.Hour
	catalogPartialAfter  = 6 * time.Hour
	// catalogAskEvery is how often one process passes the same unknown name to the store. The
	// store bounds what a name can do; this only keeps the writes down.
	catalogAskEvery = time.Hour
)

// catalog is the tracker's side of the repository catalog. Everything here runs on the refresh
// goroutine or the listing goroutine it starts; the render path reads only the snapshot the
// tracker publishes.
type catalog struct {
	store  CatalogStore
	lister forge.RepoLister
	host   string
	holder string

	mu          sync.Mutex
	viewer      string
	viewerAt    time.Time
	viewerQuiet time.Time
	generation  int64
	loaded      bool
	// wanted is unknown names waiting to go to the store; asked is when each last went.
	wanted map[string]bool
	asked  map[string]time.Time

	listing atomic.Bool
	// health is what LinkStats reports of the catalog, replaced whole so a reader takes no lock.
	health atomic.Pointer[CatalogHealth]
	// done is closed when the listing goroutine finishes, for tests; nil when none ran.
	done chan struct{}
}

func newCatalog(st CatalogStore, lister forge.RepoLister) *catalog {
	return &catalog{
		store: st, lister: lister, host: forge.CatalogHost(), holder: leaseHolder(),
		wanted: map[string]bool{}, asked: map[string]time.Time{},
	}
}

// leaseHolder names this process in the lease: host, pid and a random suffix, so two processes
// never share a name even across a pid reused after a crash.
func leaseHolder() string {
	host, _ := os.Hostname()
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	return fmt.Sprintf("%s:%d:%s", host, os.Getpid(), hex.EncodeToString(suffix[:]))
}

// attachCatalog gives the tracker a catalog when its store keeps one and GitHub is on and can
// list. GitHub switched off means no catalog at all: nothing is listed and nothing is drawn
// from an old snapshot.
func (t *Tracker) attachCatalog(st any) {
	cs, ok := st.(CatalogStore)
	if !ok || t.GitHub == nil {
		return
	}
	lister, ok := t.GitHub.(forge.RepoLister)
	if !ok {
		return
	}
	t.mu.Lock()
	t.catalog = newCatalog(cs, lister)
	t.mu.Unlock()
}

// wantRepoNames queues short names the catalog did not hold, for the store's early-refresh rule.
func (t *Tracker) wantRepoNames(names []string) {
	t.mu.RLock()
	c := t.catalog
	t.mu.RUnlock()
	if c == nil || len(names) == 0 {
		return
	}
	c.mu.Lock()
	for _, name := range names {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			c.wanted[name] = true
		}
	}
	c.mu.Unlock()
}

// syncCatalog brings the tracker's snapshot of the catalog up to date and starts a listing when
// one is due and this process wins the lease. It runs on the refresh goroutine: every network
// call it makes is either the hourly login check or the listing, which runs on its own goroutine
// so a slow GitHub does not hold up the pass.
func (t *Tracker) syncCatalog(askGitHub bool) {
	t.mu.RLock()
	c := t.catalog
	t.mu.RUnlock()
	if c == nil {
		return
	}
	now := t.now()

	c.mu.Lock()
	defer c.mu.Unlock()
	if askGitHub && !now.Before(c.viewerQuiet) && (c.viewer == "" || now.Sub(c.viewerAt) >= catalogViewerEvery) {
		login, health := c.lister.Viewer()
		if health.OK {
			c.setViewerLocked(t, strings.ToLower(login), now)
		} else {
			c.viewerQuiet = health.RetryAfter
			if c.viewerQuiet.IsZero() {
				c.viewerQuiet = now.Add(catalogFailedBackoff)
			}
		}
	}
	if c.viewer == "" {
		return
	}

	if names := c.dueNamesLocked(now); len(names) > 0 {
		if _, err := c.store.RequestCatalogNames(c.host, c.viewer, names, now); err != nil {
			logging.Warn("could not record unknown repository names", logging.Err(err))
		}
	}

	state, err := c.store.CatalogState(c.host, c.viewer)
	if err != nil {
		logging.Warn("could not read the repository catalog", logging.Err(err))
		return
	}
	if !c.loaded || state.Generation != c.generation {
		known, err := c.store.KnownRepos(c.host, c.viewer)
		if err != nil {
			logging.Warn("could not read the repository catalog", logging.Err(err))
			return
		}
		c.loaded, c.generation = true, state.Generation
		t.publishKnown(known)
		c.updateHealth(func(h *CatalogHealth) { h.Repos = countRepos(known) })
	}
	c.updateHealth(func(h *CatalogHealth) {
		h.CompleteAt, h.ListedAt, h.NextAt = state.CompleteAt, state.ListedAt, state.NextAt
		h.Partial = state.ListedAt.After(state.CompleteAt)
	})

	if !askGitHub || now.Before(state.NextAt) || now.Before(state.LeaseUntil) || c.listing.Load() {
		return
	}
	claimed, err := c.store.ClaimCatalogRefresh(c.host, c.viewer, c.holder, now, catalogLease)
	if err != nil {
		logging.Warn("could not claim the repository listing", logging.Err(err))
		return
	}
	if !claimed {
		return
	}
	c.listing.Store(true)
	c.done = make(chan struct{})
	go t.runListing(c, c.viewer, c.done)
}

// setViewerLocked records which login gh is signed in as. A different one from before is an
// account switch: the snapshot is dropped at once rather than drawn for the wrong account, and
// the new account's catalog is read on this pass.
func (c *catalog) setViewerLocked(t *Tracker, login string, now time.Time) {
	c.viewerAt = now
	if login == c.viewer {
		return
	}
	c.viewer, c.loaded, c.generation = login, false, 0
	clear(c.asked)
	t.publishKnown(nil)
	c.health.Store(&CatalogHealth{SignedIn: login != ""})
}

// updateHealth replaces the health LinkStats reads with a changed copy. Called with c.mu held,
// so two changes never race to replace it.
func (c *catalog) updateHealth(change func(*CatalogHealth)) {
	var h CatalogHealth
	if prior := c.health.Load(); prior != nil {
		h = *prior
	}
	change(&h)
	c.health.Store(&h)
}

// countRepos is how many repositories a Known snapshot places.
func countRepos(known map[string][]string) int {
	repos := map[string]bool{}
	for _, owners := range known {
		for _, full := range owners {
			repos[strings.ToLower(full)] = true
		}
	}
	return len(repos)
}

// dueNamesLocked is the wanted names not passed to the store within the last catalogAskEvery.
func (c *catalog) dueNamesLocked(now time.Time) []string {
	var names []string
	for name := range c.wanted {
		if at, ok := c.asked[name]; ok && now.Sub(at) < catalogAskEvery {
			continue
		}
		c.asked[name] = now
		names = append(names, name)
	}
	clear(c.wanted)
	for name, at := range c.asked {
		if now.Sub(at) >= catalogAskEvery {
			delete(c.asked, name)
		}
	}
	slices.Sort(names)
	return names
}

// runListing lists the viewer's repositories and writes what it found, or gives the lease back
// when there is nothing to write. A listing that ran as another account than the one it was
// claimed for writes nothing: the next pass sees the switch.
func (t *Tracker) runListing(c *catalog, viewer string, done chan struct{}) {
	defer close(done)
	defer c.listing.Store(false)
	listing, health := c.lister.ListRepos()
	now := t.now()

	if listing.Viewer != "" && !strings.EqualFold(listing.Viewer, viewer) {
		c.mu.Lock()
		c.viewerAt = time.Time{} // re-ask on the next pass
		c.mu.Unlock()
		if err := c.store.ReleaseCatalogRefresh(c.host, viewer, c.holder, now); err != nil {
			logging.Warn("could not release the repository listing", logging.Err(err))
		}
		return
	}

	if len(listing.Repos) == 0 && !listing.Complete {
		next := health.RetryAfter
		if next.Before(now.Add(catalogFailedBackoff)) {
			next = now.Add(catalogFailedBackoff)
		}
		logging.Warn("repository listing failed", "listing", listing.String())
		c.mu.Lock()
		c.updateHealth(func(h *CatalogHealth) { h.FailedAt = now })
		c.mu.Unlock()
		if err := c.store.ReleaseCatalogRefresh(c.host, viewer, c.holder, next); err != nil {
			logging.Warn("could not release the repository listing", logging.Err(err))
		}
		return
	}

	next := now.Add(store.CatalogInterval)
	if !listing.Complete {
		next = now.Add(catalogPartialAfter)
		if health.RetryAfter.After(next) {
			next = health.RetryAfter
		}
	}
	repos := make([]store.CatalogRepo, 0, len(listing.Repos))
	for _, repo := range listing.Repos {
		repos = append(repos, store.CatalogRepo{ID: repo.ID, Owner: repo.Owner, Name: repo.Name,
			Fork: repo.Fork, ParentOwner: repo.ParentOwner, ParentName: repo.ParentName, Archived: repo.Archived})
	}
	err := c.store.FinishCatalogRefresh(c.host, viewer, c.holder, store.CatalogListing{Repos: repos, Complete: listing.Complete}, now, next)
	switch {
	case errors.Is(err, store.ErrCatalogLeaseLost):
		logging.Info("repository listing dropped: another process took the lease")
	case err != nil:
		logging.Warn("could not write the repository listing", logging.Err(err))
	default:
		logging.Info("repository listing written", "listing", listing.String())
	}
}
