package forge

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCatalog answers the listing's queries from canned pages, as `gh api -i` would print them.
type fakeCatalog struct {
	viewerPages [][]string          // repository JSON nodes per page
	orgs        []string            // organisation logins
	orgTotal    int                 // totalCount GitHub reports; len(orgs) when zero
	orgPages    map[string][]string // per organisation: JSON of each page's connection, or "null"
	sso         string              // X-GitHub-SSO header on every reply
	errorsJSON  string              // errors array on the first viewer page
	remaining   int                 // rateLimit.remaining on every reply
	rateLimited bool                // the second request is refused over a quota
	calls       int
}

func node(id int, owner, name string) string {
	return fmt.Sprintf(`{"databaseId":%d,"name":%q,"owner":{"login":%q},"isFork":false,"isArchived":false,"parent":null}`, id, name, owner)
}

func connection(nodes []string, next string) string {
	info := `{"hasNextPage":false,"endCursor":null}`
	if next != "" {
		info = fmt.Sprintf(`{"hasNextPage":true,"endCursor":%q}`, next)
	}
	return fmt.Sprintf(`{"pageInfo":%s,"nodes":[%s]}`, info, strings.Join(nodes, ","))
}

func (f *fakeCatalog) run(args ...string) ([]byte, error) {
	f.calls++
	var query string
	vars := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-f" && args[i] != "-F" {
			continue
		}
		key, value, _ := strings.Cut(args[i+1], "=")
		if key == "query" {
			query = value
		} else {
			vars[key] = value
		}
	}
	remaining := f.remaining
	if remaining == 0 {
		remaining = 4000
	}
	rate := fmt.Sprintf(`"rateLimit":{"cost":1,"remaining":%d,"resetAt":"2026-12-28T10:00:00Z"}`, remaining)
	if f.rateLimited && f.calls == 2 {
		body := `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`
		return f.reply(body), &exec.ExitError{}
	}
	page := func(after string) int {
		if after == "" {
			return 0
		}
		var n int
		fmt.Sscanf(after, "c%d", &n)
		return n
	}
	var data, errs string
	switch {
	case strings.Contains(query, "organization(login"):
		pages := f.orgPages[vars["org"]]
		i := page(vars["after"])
		conn := "null"
		if i < len(pages) {
			conn = pages[i]
		}
		if conn == "null" {
			data = fmt.Sprintf(`{%s,"organization":null}`, rate)
		} else {
			data = fmt.Sprintf(`{%s,"organization":{"repositories":%s}}`, rate, conn)
		}
	case strings.Contains(query, "organizations("):
		var nodes []string
		for _, org := range f.orgs {
			nodes = append(nodes, fmt.Sprintf(`{"login":%q}`, org))
		}
		total := f.orgTotal
		if total == 0 {
			total = len(f.orgs)
		}
		data = fmt.Sprintf(`{%s,"viewer":{"login":"octo","organizations":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}`,
			rate, total, strings.Join(nodes, ","))
	default:
		i := page(vars["after"])
		next := ""
		if i+1 < len(f.viewerPages) {
			next = fmt.Sprintf("c%d", i+1)
		}
		data = fmt.Sprintf(`{%s,"viewer":{"login":"octo","repositories":%s}}`, rate, connection(f.viewerPages[i], next))
		if i == 0 && f.errorsJSON != "" {
			errs = f.errorsJSON
		}
	}
	body := `{"data":` + data
	if errs != "" {
		body += `,"errors":` + errs
	}
	body += "}"
	if errs != "" {
		return f.reply(body), &exec.ExitError{}
	}
	return f.reply(body), nil
}

func (f *fakeCatalog) reply(body string) []byte {
	headers := "HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n"
	if f.sso != "" {
		headers += "X-Github-Sso: " + f.sso + "\r\n"
	}
	return []byte(headers + "\r\n" + body)
}

func catalogGitHub(f *fakeCatalog) *GitHub {
	return &GitHub{Run: f.run, Now: func() time.Time { return time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC) }}
}

func ids(listing RepoListing) []int64 {
	var out []int64
	for _, repo := range listing.Repos {
		out = append(out, repo.ID)
	}
	slices.Sort(out)
	return out
}

func TestListReposUnionsViewerAndOrganisationsByID(t *testing.T) {
	f := &fakeCatalog{
		viewerPages: [][]string{{node(1, "octo", "a"), node(2, "acme", "b")}, {node(3, "acme", "c")}},
		orgs:        []string{"acme"},
		orgPages: map[string][]string{"acme": {
			connection([]string{node(2, "acme", "b"), node(4, "acme", "d")}, "c1"),
			connection([]string{node(5, "acme", "e")}, ""),
		}},
	}
	listing, health := catalogGitHub(f).ListRepos()
	if !health.OK || !listing.Complete {
		t.Fatalf("health %+v, listing %v", health, listing)
	}
	if got := ids(listing); !slices.Equal(got, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("ids %v", got)
	}
	if listing.Viewer != "octo" || listing.Requests != 5 || listing.Cost != 5 {
		t.Fatalf("viewer %q, %d requests, %d points", listing.Viewer, listing.Requests, listing.Cost)
	}
}

func TestListReposKeepsTheForkParent(t *testing.T) {
	fork := `{"databaseId":7,"name":"widgets","owner":{"login":"octo"},"isFork":true,"isArchived":true,"parent":{"name":"widgets","owner":{"login":"acme"}}}`
	listing, _ := catalogGitHub(&fakeCatalog{viewerPages: [][]string{{fork}}}).ListRepos()
	want := ListedRepo{ID: 7, Owner: "octo", Name: "widgets", Fork: true, Archived: true, ParentOwner: "acme", ParentName: "widgets"}
	if len(listing.Repos) != 1 || listing.Repos[0] != want {
		t.Fatalf("got %+v", listing.Repos)
	}
}

func TestListReposIsPartialWhen(t *testing.T) {
	base := func() *fakeCatalog {
		return &fakeCatalog{
			viewerPages: [][]string{{node(1, "octo", "a")}},
			orgs:        []string{"acme"},
			orgPages:    map[string][]string{"acme": {connection([]string{node(2, "acme", "b")}, "")}},
		}
	}
	cases := map[string]func(*fakeCatalog){
		"single sign-on withholds organisations": func(f *fakeCatalog) { f.sso = "partial-results; organizations=21955855" },
		"single sign-on asks for authorisation":  func(f *fakeCatalog) { f.sso = "required; url=https://example.com/sso" },
		"a page carries an error": func(f *fakeCatalog) {
			f.errorsJSON = `[{"type":"FORBIDDEN","message":"Resource protected by organization SAML enforcement."}]`
		},
		"an organisation comes back null":       func(f *fakeCatalog) { f.orgPages["acme"] = []string{"null"} },
		"organisations are withheld from count": func(f *fakeCatalog) { f.orgTotal = 3 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := base()
			mutate(f)
			listing, _ := catalogGitHub(f).ListRepos()
			if listing.Complete || listing.Reason == "" {
				t.Fatalf("complete %v, reason %q", listing.Complete, listing.Reason)
			}
			if len(listing.Repos) == 0 {
				t.Fatal("a partial listing kept nothing it read")
			}
		})
	}
}

func TestListReposStopsAtTheRateLimit(t *testing.T) {
	f := &fakeCatalog{
		viewerPages: [][]string{{node(1, "octo", "a")}, {node(2, "octo", "b")}},
		rateLimited: true,
	}
	listing, health := catalogGitHub(f).ListRepos()
	if listing.Complete || health.OK || health.RetryAfter.IsZero() {
		t.Fatalf("complete %v, health %+v", listing.Complete, health)
	}
	if f.calls != 2 {
		t.Fatalf("%d calls after the quota ran out, want it to stop at 2", f.calls)
	}
}

func TestListReposStopsAtTheBudgetReserve(t *testing.T) {
	f := &fakeCatalog{
		viewerPages: [][]string{{node(1, "octo", "a")}, {node(2, "octo", "b")}},
		remaining:   budgetReserve - 1,
	}
	listing, health := catalogGitHub(f).ListRepos()
	if listing.Complete || health.RetryAfter.IsZero() || f.calls != 1 {
		t.Fatalf("complete %v, health %+v, %d calls", listing.Complete, health, f.calls)
	}
}

func TestListReposWithoutGitHub(t *testing.T) {
	g := &GitHub{Run: func(...string) ([]byte, error) {
		return nil, errors.New("exec: \"gh\": executable file not found in $PATH")
	}, Now: time.Now}
	listing, health := g.ListRepos()
	if health.OK || listing.Complete || len(listing.Repos) != 0 {
		t.Fatalf("health %+v, listing %v", health, listing)
	}
	// The log says gh failed, not that GitHub sent something unreadable.
	if !strings.Contains(listing.String(), "gh exited with an error") {
		t.Fatalf("listing %v", listing)
	}
}

func TestSplitIncludedReadsHeaders(t *testing.T) {
	headers, body := splitIncluded([]byte("HTTP/2.0 200 OK\nX-GitHub-SSO: partial-results; organizations=1\n\n{\"data\":{}}"))
	if got := headerValue(headers, "x-github-sso"); got != "partial-results; organizations=1" {
		t.Fatalf("header %q", got)
	}
	if string(body) != `{"data":{}}` {
		t.Fatalf("body %q", body)
	}
}
