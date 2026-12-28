package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// catalogClaimEnv makes the test binary one of the processes racing for the catalog lease in
// TestCatalogLeaseGoesToOneProcess. It runs from init so the package's TestMain is untouched.
const catalogClaimEnv = "GATE_INBOX_CATALOG_CLAIM_HELPER"

func init() {
	spec := os.Getenv(catalogClaimEnv)
	if spec == "" {
		return
	}
	path, startAt, _ := strings.Cut(spec, "|")
	os.Exit(catalogClaimHelper(path, startAt))
}

func catalogClaimHelper(path, startAt string) int {
	st, err := Open(path)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	defer st.Close()
	at, _ := strconv.ParseInt(startAt, 10, 64)
	time.Sleep(time.Until(time.Unix(0, at)))
	claimed, err := st.ClaimCatalogRefresh("github.com", "octo", fmt.Sprintf("pid-%d", os.Getpid()), time.Now(), time.Minute)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	fmt.Println("claimed", claimed)
	return 0
}

func openCatalog(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(tmuxtest.ScratchDir(t), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, path
}

var catalogNow = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

// list claims the lease and writes one listing as holder, failing the test on any error.
func list(t *testing.T, st *Store, viewer string, at time.Time, complete bool, repos ...CatalogRepo) {
	t.Helper()
	claimed, err := st.ClaimCatalogRefresh("github.com", viewer, "h", at, 10*time.Minute)
	if err != nil || !claimed {
		t.Fatalf("claim at %v: %v %v", at, claimed, err)
	}
	if err := st.FinishCatalogRefresh("github.com", viewer, "h", CatalogListing{Repos: repos, Complete: complete}, at, at.Add(CatalogInterval)); err != nil {
		t.Fatal(err)
	}
}

func known(t *testing.T, st *Store, viewer string) map[string][]string {
	t.Helper()
	got, err := st.KnownRepos("github.com", viewer)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCatalogLeaseGoesToOneProcess(t *testing.T) {
	st, path := openCatalog(t)
	st.Close()
	start := time.Now().Add(1500 * time.Millisecond).UnixNano()
	const racers = 4
	var cmds []*exec.Cmd
	var outs []*strings.Builder
	for range racers {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(tmuxtest.Environ(), fmt.Sprintf("%s=%s|%d", catalogClaimEnv, path, start))
		out := &strings.Builder{}
		cmd.Stdout, cmd.Stderr = out, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, cmd), append(outs, out)
	}
	winners := 0
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("racer %d: %v (%s)", i, err, outs[i])
		}
		switch strings.TrimSpace(outs[i].String()) {
		case "claimed true":
			winners++
		case "claimed false":
		default:
			t.Fatalf("racer %d said %q", i, outs[i])
		}
	}
	if winners != 1 {
		t.Fatalf("%d processes took the lease, want exactly 1", winners)
	}
}

func TestCatalogLeaseExpiresAfterACrash(t *testing.T) {
	st, _ := openCatalog(t)
	if ok, err := st.ClaimCatalogRefresh("github.com", "octo", "crashed", catalogNow, 10*time.Minute); err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	// The holder dies without finishing. Nobody else may list while its lease runs...
	if ok, _ := st.ClaimCatalogRefresh("github.com", "octo", "other", catalogNow.Add(9*time.Minute), 10*time.Minute); ok {
		t.Fatal("a live lease was taken")
	}
	// ...and anyone may once it has run out.
	if ok, err := st.ClaimCatalogRefresh("github.com", "octo", "other", catalogNow.Add(10*time.Minute), 10*time.Minute); err != nil || !ok {
		t.Fatalf("expired lease not taken: %v %v", ok, err)
	}
	// The crashed holder coming back late must not write over the new holder's listing.
	err := st.FinishCatalogRefresh("github.com", "octo", "crashed", CatalogListing{Complete: true,
		Repos: []CatalogRepo{{ID: 1, Owner: "acme", Name: "widgets"}}}, catalogNow.Add(11*time.Minute), catalogNow.Add(CatalogInterval))
	if !errors.Is(err, ErrCatalogLeaseLost) {
		t.Fatalf("late finish: %v, want ErrCatalogLeaseLost", err)
	}
	if got := known(t, st, "octo"); got != nil {
		t.Fatalf("late finish wrote %v", got)
	}
}

func TestCatalogListsOnceADay(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if ok, _ := st.ClaimCatalogRefresh("github.com", "octo", "h", catalogNow.Add(23*time.Hour), time.Minute); ok {
		t.Fatal("claimed before the day was out")
	}
	if ok, _ := st.ClaimCatalogRefresh("github.com", "octo", "h", catalogNow.Add(CatalogInterval), time.Minute); !ok {
		t.Fatal("not claimable after a day")
	}
	// A listing that wrote nothing gives the lease back and keeps the snapshot.
	if err := st.ReleaseCatalogRefresh("github.com", "octo", "h", catalogNow.Add(CatalogInterval+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, map[string][]string{"widgets": {"acme/widgets"}}) {
		t.Fatalf("snapshot after a failed listing: %v", got)
	}
	if ok, _ := st.ClaimCatalogRefresh("github.com", "octo", "h", catalogNow.Add(CatalogInterval+30*time.Minute), time.Minute); ok {
		t.Fatal("claimed during the backoff a failed listing set")
	}
}

func TestCatalogIsUnknownUntilAListingCompletes(t *testing.T) {
	st, _ := openCatalog(t)
	if got := known(t, st, "octo"); got != nil {
		t.Fatalf("no listing yet: %v", got)
	}
	list(t, st, "octo", catalogNow, false, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if got := known(t, st, "octo"); got != nil {
		t.Fatalf("a partial listing alone backs nothing: %v", got)
	}
	list(t, st, "octo", catalogNow.Add(CatalogInterval), true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, map[string][]string{"widgets": {"acme/widgets"}}) {
		t.Fatalf("after a complete listing: %v", got)
	}
}

// A partial listing adds owners to a name a complete one confirmed, but cannot introduce a name
// as unique, and never removes anything.
func TestPartialListingOnlyAddsOwners(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true,
		CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"},
		CatalogRepo{ID: 2, Owner: "acme", Name: "gadgets"})
	list(t, st, "octo", catalogNow.Add(CatalogInterval), false,
		CatalogRepo{ID: 3, Owner: "other", Name: "widgets"},
		CatalogRepo{ID: 4, Owner: "other", Name: "sprockets"})
	want := map[string][]string{
		"widgets": {"acme/widgets", "other/widgets"}, // gained an owner
		"gadgets": {"acme/gadgets"},                  // missing from the partial listing, kept
		// sprockets: only a partial listing saw it, so nothing says it has one owner
	}
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	state, _ := st.CatalogState("github.com", "octo")
	if !state.CompleteAt.Equal(catalogNow) {
		t.Fatalf("a partial listing moved the complete time to %v", state.CompleteAt)
	}
}

func TestDisappearedRepoStaysACandidate(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true,
		CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"},
		CatalogRepo{ID: 2, Owner: "other", Name: "widgets"})
	list(t, st, "octo", catalogNow.Add(CatalogInterval), true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if got := known(t, st, "octo")["widgets"]; !reflect.DeepEqual(got, []string{"acme/widgets", "other/widgets"}) {
		t.Fatalf("widgets: %v", got)
	}
}

func TestRenameKeepsTheOldName(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	list(t, st, "octo", catalogNow.Add(CatalogInterval), true, CatalogRepo{ID: 1, Owner: "acme", Name: "gizmos"})
	want := map[string][]string{"widgets": {"acme/widgets"}, "gizmos": {"acme/gizmos"}}
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTransferMakesTheNameAmbiguous(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "octo", Name: "widgets"})
	list(t, st, "octo", catalogNow.Add(CatalogInterval), true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if got := known(t, st, "octo")["widgets"]; !reflect.DeepEqual(got, []string{"acme/widgets", "octo/widgets"}) {
		t.Fatalf("widgets: %v", got)
	}
}

func TestForkParentIsACandidate(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true,
		CatalogRepo{ID: 1, Owner: "octo", Name: "widgets", Fork: true, ParentOwner: "acme", ParentName: "widgets"},
		CatalogRepo{ID: 2, Owner: "octo", Name: "my-gizmos", Fork: true, ParentOwner: "acme", ParentName: "gizmos"})
	want := map[string][]string{
		"widgets":   {"acme/widgets", "octo/widgets"},
		"my-gizmos": {"acme/gizmos", "octo/my-gizmos"},
		// gizmos: only the parent holds it, so it cannot be unique
	}
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAccountSwitchKeepsCatalogsApart(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "Octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	list(t, st, "hubot", catalogNow, true, CatalogRepo{ID: 2, Owner: "other", Name: "widgets"})
	if got := known(t, st, "octo")["widgets"]; !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Fatalf("octo: %v", got)
	}
	if got := known(t, st, "hubot")["widgets"]; !reflect.DeepEqual(got, []string{"other/widgets"}) {
		t.Fatalf("hubot: %v", got)
	}
	if got := known(t, st, "nobody"); got != nil {
		t.Fatalf("an account never listed: %v", got)
	}
}

// Junk names bring a listing forward at most once an hour, and a name a listing has looked for
// and not found cannot do it again within the day.
func TestUnknownNamesBringTheListingForwardSparingly(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})

	ask := func(at time.Time, names ...string) bool {
		t.Helper()
		brought, err := st.RequestCatalogNames("github.com", "octo", names, at)
		if err != nil {
			t.Fatal(err)
		}
		return brought
	}
	at := catalogNow.Add(2 * time.Hour)
	if !ask(at, "junk1") {
		t.Fatal("the first unknown name did not bring the listing forward")
	}
	if ask(at.Add(time.Minute), "junk2", "junk3") {
		t.Fatal("brought forward twice within the hour")
	}
	// The early listing runs and finds none of them.
	list(t, st, "octo", at.Add(2*time.Minute), true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})

	at = at.Add(CatalogEarlyEvery + 3*time.Minute)
	if ask(at, "junk1", "junk2", "junk3") {
		t.Fatal("names a listing just failed to find brought it forward again")
	}
	if !ask(at, "fresh") {
		t.Fatal("a new name an hour later did not bring the listing forward")
	}
	list(t, st, "octo", at.Add(time.Minute), true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	// A day on, the misses have lapsed and may ask once more.
	if !ask(at.Add(CatalogMissedFor-30*time.Minute), "junk1") {
		t.Fatal("a miss did not lapse after a day")
	}

	// However much junk a pane holds, the table stays bounded.
	var junk []string
	for i := range 3 * catalogWantedCap {
		junk = append(junk, fmt.Sprintf("noise%d", i))
	}
	ask(at.Add(CatalogMissedFor+3*time.Hour), junk...)
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM repo_catalog_wanted`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n > catalogWantedCap {
		t.Fatalf("%d names waiting, cap %d", n, catalogWantedCap)
	}
}

func TestFoundNameStopsWaiting(t *testing.T) {
	st, _ := openCatalog(t)
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	at := catalogNow.Add(2 * time.Hour)
	if brought, err := st.RequestCatalogNames("github.com", "octo", []string{"Gizmos"}, at); err != nil || !brought {
		t.Fatalf("%v %v", brought, err)
	}
	list(t, st, "octo", at, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"}, CatalogRepo{ID: 2, Owner: "acme", Name: "gizmos"})
	if got := known(t, st, "octo")["gizmos"]; !reflect.DeepEqual(got, []string{"acme/gizmos"}) {
		t.Fatalf("gizmos: %v", got)
	}
	var n int
	st.db.QueryRow(`SELECT count(*) FROM repo_catalog_wanted`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d names still waiting", n)
	}
}

// A database from the previous schema gains the catalog when the board opens it, keeping what
// it held; one held behind the migration runs without a catalog instead of failing.
func TestCatalogMigratesFromThePreviousSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(tmuxtest.ScratchDir(t), "state.db")
	old, err := connect(path)
	if err != nil {
		t.Fatal(err)
	}
	migrator, err := newMigrator(old.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, 12); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`INSERT INTO pr_priorities (repo, number, tier) VALUES ('acme/widgets', 3, 'high')`); err != nil {
		t.Fatal(err)
	}
	// The previous schema, as a process behind the migration sees it.
	if got, err := old.KnownRepos("github.com", "octo"); err != nil || got != nil {
		t.Fatalf("behind: %v %v", got, err)
	}
	if ok, err := old.ClaimCatalogRefresh("github.com", "octo", "h", catalogNow, time.Minute); err != nil || ok {
		t.Fatalf("behind claim: %v %v", ok, err)
	}
	if brought, err := old.RequestCatalogNames("github.com", "octo", []string{"x"}, catalogNow); err != nil || brought {
		t.Fatalf("behind request: %v %v", brought, err)
	}
	old.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var tier string
	if err := st.db.QueryRow(`SELECT tier FROM pr_priorities WHERE repo = 'acme/widgets'`).Scan(&tier); err != nil || tier != "high" {
		t.Fatalf("earlier data: %q %v", tier, err)
	}
	list(t, st, "octo", catalogNow, true, CatalogRepo{ID: 1, Owner: "acme", Name: "widgets"})
	if got := known(t, st, "octo"); !reflect.DeepEqual(got, map[string][]string{"widgets": {"acme/widgets"}}) {
		t.Fatalf("after migrating: %v", got)
	}
}
