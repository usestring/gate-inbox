package worktracker

import (
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// listingForge is a GitHub that can also list repositories.
type listingForge struct {
	fakeForge
	mu       sync.Mutex
	login    string
	listing  forge.RepoListing
	health   forge.Health
	viewers  int
	listings int
}

func (f *listingForge) Viewer() (string, forge.Health) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.viewers++
	return f.login, forge.Health{OK: true}
}

func (f *listingForge) ListRepos() (forge.RepoListing, forge.Health) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listings++
	listing := f.listing
	if listing.Viewer == "" {
		listing.Viewer = f.login
	}
	health := f.health
	if !health.OK && health.Reason == "" {
		health.OK = true
	}
	return listing, health
}

func catalogStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func catalogTracker(t *testing.T, st *store.Store, f *listingForge, now *time.Time) *Tracker {
	t.Helper()
	tr := New(fakeGit{}, f, nil)
	tr.Now = func() time.Time { return *now }
	tr.WithSeen(st)
	return tr
}

// settle runs a pass and waits for any listing it started.
func settle(tr *Tracker) {
	tr.Refresh(nil)
	tr.mu.RLock()
	c := tr.catalog
	tr.mu.RUnlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done != nil {
		<-done
	}
}

func knownOf(tr *Tracker) map[string][]string {
	tr.mu.RLock()
	defer tr.mu.RUnlock()
	return tr.known
}

func widgets() forge.RepoListing {
	return forge.RepoListing{Complete: true, Repos: []forge.ListedRepo{{ID: 1, Owner: "acme", Name: "widgets"}}}
}

func TestTrackerListsTheCatalogAndPublishesIt(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)

	settle(tr) // lists
	settle(tr) // reads what the listing wrote
	if got := knownOf(tr); !reflect.DeepEqual(got, map[string][]string{"widgets": {"acme/widgets"}}) {
		t.Fatalf("known %v", got)
	}
	before := knownOf(tr)
	now = now.Add(time.Hour)
	settle(tr)
	if f.listings != 1 {
		t.Fatalf("%d listings within the day, want 1", f.listings)
	}
	if got := knownOf(tr); reflect.ValueOf(got).UnsafePointer() != reflect.ValueOf(before).UnsafePointer() {
		t.Fatal("an unchanged catalog was republished")
	}
	if f.viewers != 2 {
		t.Fatalf("%d login checks over an hour, want 2", f.viewers)
	}
}

// Two board processes on one database: one lists, the other reads its result.
func TestTwoTrackersShareOneListing(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	a := &listingForge{login: "octo", listing: widgets()}
	b := &listingForge{login: "octo", listing: widgets()}
	ta, tb := catalogTracker(t, st, a, &now), catalogTracker(t, st, b, &now)
	settle(ta)
	settle(tb)
	settle(tb)
	if a.listings+b.listings != 1 {
		t.Fatalf("%d listings, want 1", a.listings+b.listings)
	}
	if got := knownOf(tb); !reflect.DeepEqual(got, map[string][]string{"widgets": {"acme/widgets"}}) {
		t.Fatalf("second tracker known %v", got)
	}
}

func TestTrackerAccountSwitchDropsTheSnapshot(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)
	settle(tr)
	settle(tr)

	f.login = "hubot"
	f.listing = forge.RepoListing{Complete: true, Repos: []forge.ListedRepo{{ID: 2, Owner: "other", Name: "gizmos"}}}
	now = now.Add(catalogViewerEvery)
	settle(tr)
	settle(tr)
	if got := knownOf(tr); !reflect.DeepEqual(got, map[string][]string{"gizmos": {"other/gizmos"}}) {
		t.Fatalf("after the switch %v", got)
	}
}

// A listing that comes back as another login than it was claimed for writes nothing.
func TestTrackerListingAsAnotherAccountWritesNothing(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	f.listing.Viewer = "hubot"
	tr := catalogTracker(t, st, f, &now)
	settle(tr)
	settle(tr)
	if got := knownOf(tr); got != nil {
		t.Fatalf("known %v", got)
	}
	for _, viewer := range []string{"octo", "hubot"} {
		if got, _ := st.KnownRepos(forge.CatalogHost(), viewer); got != nil {
			t.Fatalf("%s's catalog holds %v", viewer, got)
		}
	}
}

func TestTrackerWithGitHubOffHasNoCatalog(t *testing.T) {
	st := catalogStore(t)
	tr := New(fakeGit{}, nil, nil)
	tr.WithSeen(st)
	tr.Refresh(nil)
	if tr.catalog != nil {
		t.Fatal("a catalog with GitHub off")
	}
}

func TestTrackerDoesNotListWhileGitHubIsQuiet(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)
	tr.quiet.gh = now.Add(time.Hour) // a rate limit named this reset
	settle(tr)
	if f.listings != 0 || f.viewers != 0 {
		t.Fatalf("%d listings, %d login checks while GitHub asked to be left alone", f.listings, f.viewers)
	}
}

func TestTrackerFailedListingBacksOff(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", health: forge.Health{Reason: "gh is not installed"}}
	tr := catalogTracker(t, st, f, &now)
	settle(tr)
	now = now.Add(30 * time.Minute)
	settle(tr)
	if f.listings != 1 {
		t.Fatalf("%d listings within the backoff, want 1", f.listings)
	}
	now = now.Add(catalogFailedBackoff)
	settle(tr)
	if f.listings != 2 {
		t.Fatalf("%d listings after the backoff, want 2", f.listings)
	}
}

// Unknown names reach the store's early-refresh rule, which brings one listing forward.
func TestTrackerUnknownNamesBringOneListingForward(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)
	settle(tr)
	now = now.Add(2 * time.Hour)
	for i := range 5 {
		tr.wantRepoNames([]string{"junk", "noise"})
		settle(tr)
		now = now.Add(time.Duration(i+1) * time.Minute)
	}
	if f.listings != 2 {
		t.Fatalf("%d listings, want the daily one and one brought forward", f.listings)
	}
}
