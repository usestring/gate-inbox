package worktracker

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worklink"
)

// A reference is counted once per session however often the session is rediscovered or repeats
// it, moves to its new outcome when the catalog learns its name, and stays counted after the
// session is dropped.
func TestLinkStatsCountEachReferenceOncePerSession(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: forge.RepoListing{Complete: true}}
	tr := catalogTracker(t, st, f, &now)

	text := "see widgets#12 and example-org/gizmos#3, then widgets#12 again"
	s1 := Session{ID: "s1", Text: text}
	for range 3 {
		tr.Discover(s1)
	}
	s1.Text += "\nWIDGETS#12 once more"
	tr.Discover(s1)
	stats := tr.LinkStats()
	if stats.References != 2 || stats.Sessions != 1 {
		t.Fatalf("references=%d sessions=%d, want 2 and 1", stats.References, stats.Sessions)
	}
	if stats.ByForm[worklink.FormShort] != 1 || stats.ByForm[worklink.FormFull] != 1 {
		t.Fatalf("by form %v", stats.ByForm)
	}
	if stats.ByOutcome[worklink.Unknown] != 1 || stats.ByOutcome[worklink.Linked] != 1 {
		t.Fatalf("by outcome %v", stats.ByOutcome)
	}
	if stats.BySource[worklink.SourceWritten] != 1 || stats.BySource[worklink.SourceNone] != 1 {
		t.Fatalf("by source %v", stats.BySource)
	}

	// The catalog learns widgets: the same reference is now linked, still counted once.
	f.listing = forge.RepoListing{Complete: true, Repos: []forge.ListedRepo{{ID: 1, Owner: "acme", Name: "widgets"}}}
	now = now.Add(store.CatalogInterval)
	settle(tr, s1)
	settle(tr, s1)
	tr.Discover(s1)
	stats = tr.LinkStats()
	if stats.References != 2 || stats.ByOutcome[worklink.Linked] != 2 || stats.BySource[worklink.SourceCatalog] != 1 {
		t.Fatalf("after the catalog: %+v", stats)
	}

	// Another session writing the same reference counts it again; dropping both keeps both.
	tr.Discover(Session{ID: "s2", Text: "widgets#12"})
	settle(tr)
	stats = tr.LinkStats()
	if stats.References != 3 || stats.Sessions != 2 {
		t.Fatalf("after both sessions ended: references=%d sessions=%d, want 3 and 2", stats.References, stats.Sessions)
	}
	tr.mu.RLock()
	left := len(tr.tally.live)
	tr.mu.RUnlock()
	if left != 0 {
		t.Fatalf("%d dropped sessions still held", left)
	}
}

// The counts work without a catalog too: GitHub off still draws links.
func TestLinkStatsWithoutACatalog(t *testing.T) {
	tr := New(fakeGit{}, nil, nil)
	tr.Discover(Session{ID: "s1", Text: "example-org/widgets#1 widgets#2"})
	stats := tr.LinkStats()
	if stats.References != 2 || stats.ByOutcome[worklink.Linked] != 2 || stats.BySource[worklink.SourceScreen] != 1 {
		t.Fatalf("stats %+v", stats)
	}
	if stats.Catalog.On {
		t.Fatal("a catalog with GitHub off")
	}
	if out := stats.Format(time.Now()); !strings.Contains(out, "catalog: off") {
		t.Fatalf("format:\n%s", out)
	}
}

// The printed stats carry counts and nothing a session wrote.
func TestLinkStatsFormatNamesNothing(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)
	session := Session{ID: "s1", Text: "acme/widgets#12 widgets#13 secretrepo#4 #5"}
	tr.Discover(session)
	settle(tr, session)
	settle(tr, session)
	out := tr.LinkStats().Format(now)
	for _, leak := range []string{"acme", "widgets", "secretrepo", "octo", "github.com", "#"} {
		if strings.Contains(out, leak) {
			t.Fatalf("stats name %q:\n%s", leak, out)
		}
	}
	for _, want := range []string{"references=", "form:", "outcome:", "catalog: signedIn=true repos=1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stats lack %q:\n%s", want, out)
		}
	}
}

// Catalog health follows the listings: complete, then partial, then failed.
func TestLinkStatsCatalogHealth(t *testing.T) {
	st := catalogStore(t)
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	now := start
	f := &listingForge{login: "octo", listing: forge.RepoListing{Complete: true, Repos: []forge.ListedRepo{
		{ID: 1, Owner: "acme", Name: "widgets"}, {ID: 2, Owner: "other", Name: "widgets"},
	}}}
	tr := catalogTracker(t, st, f, &now)
	settle(tr)
	settle(tr)
	h := tr.LinkStats().Catalog
	if !h.On || !h.SignedIn || h.Repos != 2 || h.Partial || !h.CompleteAt.Equal(start) || h.Listing {
		t.Fatalf("after a complete listing %+v", h)
	}

	f.listing = forge.RepoListing{Repos: []forge.ListedRepo{{ID: 3, Owner: "acme", Name: "gizmos"}}}
	now = now.Add(store.CatalogInterval)
	settle(tr)
	settle(tr)
	h = tr.LinkStats().Catalog
	if !h.Partial || !h.CompleteAt.Equal(start) || !h.ListedAt.Equal(now) {
		t.Fatalf("after a partial listing %+v", h)
	}

	f.listing = forge.RepoListing{}
	f.health = forge.Health{Reason: "gh exited with an error"}
	now = now.Add(catalogPartialAfter)
	settle(tr)
	settle(tr)
	if h = tr.LinkStats().Catalog; !h.FailedAt.Equal(now) {
		t.Fatalf("after a failed listing %+v", h)
	}
}

// A listing that fails keeps what the last good one placed: the links stay, nothing is dropped.
func TestFailedListingKeepsTheLastLinks(t *testing.T) {
	st := catalogStore(t)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	f := &listingForge{login: "octo", listing: widgets()}
	tr := catalogTracker(t, st, f, &now)
	session := Session{ID: "s1", Text: "widgets#12"}
	tr.Discover(session)
	settle(tr, session)
	settle(tr, session)
	want := map[string][]string{"widgets": {"acme/widgets"}}

	f.listing = forge.RepoListing{}
	f.health = forge.Health{Reason: "gh exited with an error"}
	now = now.Add(store.CatalogInterval)
	settle(tr, session)
	settle(tr, session)
	if f.listings != 2 {
		t.Fatalf("%d listings, want the failed second one to have run", f.listings)
	}
	if got := knownOf(tr); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failed listing known %v", got)
	}
	tr.Discover(session)
	refs := worklink.Resolve(session.Text, *tr.LinkContext("s1"), nil)
	if len(refs) != 1 || refs[0].Outcome != worklink.Linked || refs[0].Repo != "acme/widgets" {
		t.Fatalf("after a failed listing %+v", refs)
	}
}
