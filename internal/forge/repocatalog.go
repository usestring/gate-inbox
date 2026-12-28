package forge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// The repository listing behind the board's repository catalog (internal/store/repocatalog.go):
// every repository the signed-in account can see, so a short name in a session's text can be
// told from one that means two repositories.
//
// Two sources, unioned by ID, because neither alone is complete. viewer.repositories with every
// affiliation returned 407 repositories in 5 pages on one login, and listing each of that
// login's organisations directly found 3 more (repositories an organisation member can read
// without being affiliated with them). The whole listing was 16 requests at 1 point each.
//
// A listing is complete only when every page came back with no error and nothing withheld.
// Anything less is partial: the catalog may take owners from it but never trusts it to say a
// name has only one.

// RepoListing is one listing of the viewer's repositories.
type RepoListing struct {
	// Viewer is the login the listing ran as, as GitHub reported it.
	Viewer string
	Repos  []ListedRepo
	// Complete says every page succeeded with no error, nothing was withheld by single sign-on
	// and nothing was cut short. Reason says why not.
	Complete bool
	Reason   string
	// Requests and Cost are what the listing spent: gh calls made and GraphQL points.
	Requests, Cost int
}

// ListedRepo is one repository a listing returned.
type ListedRepo struct {
	ID                      int64
	Owner, Name             string
	Fork, Archived          bool
	ParentOwner, ParentName string
}

// RepoLister lists the viewer's repositories. GitHub implements it.
type RepoLister interface {
	Viewer() (string, Health)
	ListRepos() (RepoListing, Health)
}

// catalogRequestCap bounds one listing: 300 pages is 30,000 repositories, far past any login
// measured. A listing that reaches it is partial rather than unbounded.
const catalogRequestCap = 300

// CatalogHost is the GitHub host gh talks to, which is what a catalog is kept under.
func CatalogHost() string {
	if host := strings.TrimSpace(os.Getenv("GH_HOST")); host != "" {
		return strings.ToLower(host)
	}
	return "github.com"
}

// Viewer is the login gh is signed in as, asked every time: the caller decides how often, and an
// account switch must show up.
func (g *GitHub) Viewer() (string, Health) {
	out, err := g.Run("api", "user", "--jq", ".login")
	if err != nil {
		return "", g.failed(ghReason(err), rateLimitedBy(err), nil)
	}
	login := strings.TrimSpace(string(out))
	if login == "" {
		return "", Health{Reason: "gh did not say which login it is signed in as"}
	}
	return login, Health{OK: true}
}

const listedRepoFields = `databaseId name owner { login } isFork isArchived parent { name owner { login } }`

type listedRepoNode struct {
	DatabaseID int64  `json:"databaseId"`
	Name       string `json:"name"`
	Owner      struct {
		Login string `json:"login"`
	} `json:"owner"`
	IsFork     bool `json:"isFork"`
	IsArchived bool `json:"isArchived"`
	Parent     *struct {
		Name  string `json:"name"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"parent"`
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type repoConnection struct {
	PageInfo pageInfo         `json:"pageInfo"`
	Nodes    []listedRepoNode `json:"nodes"`
}

// catalogPage is one reply, with what its headers said.
type catalogPage struct {
	Data struct {
		RateLimit *struct {
			Cost      int       `json:"cost"`
			Remaining int       `json:"remaining"`
			ResetAt   time.Time `json:"resetAt"`
		} `json:"rateLimit"`
		Viewer *struct {
			Login         string          `json:"login"`
			Repositories  *repoConnection `json:"repositories"`
			Organizations *struct {
				TotalCount int      `json:"totalCount"`
				PageInfo   pageInfo `json:"pageInfo"`
				Nodes      []struct {
					Login string `json:"login"`
				} `json:"nodes"`
			} `json:"organizations"`
		} `json:"viewer"`
		Organization *struct {
			Repositories *repoConnection `json:"repositories"`
		} `json:"organization"`
	} `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"errors"`
	// sso is the X-GitHub-SSO header, which names organisations whose results single sign-on
	// withheld ("partial-results; organizations=...") or asks for authorisation ("required;
	// url=..."). GitHub documents it for REST; a GraphQL reply that carries it is read the same
	// way, and either form makes the listing partial.
	sso string
}

// splitIncluded splits `gh api -i` output into its headers and body.
func splitIncluded(out []byte) (headers string, body []byte) {
	if !bytes.HasPrefix(out, []byte("HTTP/")) {
		return "", out
	}
	for _, sep := range [][]byte{[]byte("\r\n\r\n"), []byte("\n\n")} {
		if i := bytes.Index(out, sep); i >= 0 {
			return string(out[:i]), out[i+len(sep):]
		}
	}
	return string(out), nil
}

func headerValue(headers, name string) string {
	for line := range strings.SplitSeq(headers, "\n") {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// lister carries one listing's running state.
type lister struct {
	g       *GitHub
	listing RepoListing
	seen    map[int64]bool
	health  Health
	stopped bool
}

// partial marks the listing incomplete, keeping the first reason.
func (l *lister) partial(reason string) {
	l.listing.Complete = false
	if l.listing.Reason == "" {
		l.listing.Reason = reason
	}
}

// ask runs one query and reports whether its data can be read. It stops the listing on a quota,
// a spent budget or a request cap, and marks it partial on anything a page could have left out.
func (l *lister) ask(query string, vars map[string]string) (catalogPage, bool) {
	var page catalogPage
	if l.listing.Requests >= catalogRequestCap {
		l.partial("the listing reached its request cap")
		l.stopped = true
		return page, false
	}
	args := []string{"api", "graphql", "-i", "-f", "query=" + query}
	for key, value := range vars {
		args = append(args, "-f", key+"="+value)
	}
	l.listing.Requests++
	out, runErr := l.g.Run(args...)
	headers, body := splitIncluded(out)
	if json.Unmarshal(body, &page) != nil {
		if runErr != nil {
			l.health = l.g.failed(ghReason(runErr), rateLimitedBy(runErr), nil)
			l.partial("gh exited with an error and no response")
		} else {
			l.health = Health{Reason: "could not read gh's response"}
			l.partial("gh's response could not be read")
		}
		l.stopped = true
		return page, false
	}
	page.sso = headerValue(headers, "X-GitHub-SSO")

	limit := page.Data.RateLimit
	if limit != nil {
		l.listing.Cost += limit.Cost
	}
	limited := rateLimitedBy(runErr)
	for _, failure := range page.Errors {
		if strings.EqualFold(failure.Type, "RATE_LIMITED") {
			limited = true
		}
	}
	var budget *rateBudget
	if limit != nil {
		budget = &rateBudget{Remaining: limit.Remaining, ResetAt: limit.ResetAt}
	}
	switch {
	case limited:
		l.health = l.g.failed("GitHub rate limit reached", true, budget)
		l.partial("GitHub rate limit reached")
		l.stopped = true
		return page, false
	// Fixed reasons rather than GitHub's own wording: the reason reaches the log, and GitHub's
	// messages name the organisation or repository they are about.
	case len(page.Errors) > 0:
		l.partial("GitHub reported an error (" + page.Errors[0].Type + ")")
	case runErr != nil:
		l.partial("gh exited with an error")
	}
	if page.sso != "" {
		l.partial("single sign-on withheld part of the listing")
	}
	if budget != nil && budget.Remaining < budgetReserve {
		// The rest of the hour belongs to everything else that uses this login.
		l.health = Health{RetryAfter: budget.ResetAt, Reason: "GitHub quota is below the inbox's reserve"}
		l.partial("GitHub quota is below the inbox's reserve")
		l.stopped = true
	}
	return page, true
}

func (l *lister) take(conn *repoConnection) {
	for _, node := range conn.Nodes {
		if node.DatabaseID == 0 || node.Owner.Login == "" || node.Name == "" {
			l.partial("GitHub returned a repository without its identity")
			continue
		}
		if l.seen[node.DatabaseID] {
			continue
		}
		l.seen[node.DatabaseID] = true
		repo := ListedRepo{ID: node.DatabaseID, Owner: node.Owner.Login, Name: node.Name,
			Fork: node.IsFork, Archived: node.IsArchived}
		if node.Parent != nil {
			repo.ParentOwner, repo.ParentName = node.Parent.Owner.Login, node.Parent.Name
		}
		l.listing.Repos = append(l.listing.Repos, repo)
	}
}

// ListRepos lists every repository the viewer can see: its own, its collaborations and its
// organisations' through viewer.repositories, then each organisation it belongs to directly.
//
// The returned Health is unhealthy only when nothing could be read at all, or when the quota
// stopped the listing; RetryAfter then says when to come back. A partial listing is otherwise a
// healthy answer that says it is partial.
func (g *GitHub) ListRepos() (RepoListing, Health) {
	l := &lister{g: g, listing: RepoListing{Complete: true}, seen: map[int64]bool{}, health: Health{OK: true}}

	const viewerQuery = `query($after: String) { rateLimit { cost remaining resetAt } viewer { login
		repositories(first: 100, after: $after,
			affiliations: [OWNER, COLLABORATOR, ORGANIZATION_MEMBER],
			ownerAffiliations: [OWNER, COLLABORATOR, ORGANIZATION_MEMBER]) {
			pageInfo { hasNextPage endCursor } nodes { ` + listedRepoFields + ` } } } }`
	if !l.pages(viewerQuery, nil, func(page catalogPage) *repoConnection {
		if page.Data.Viewer == nil {
			return nil
		}
		if l.listing.Viewer == "" {
			l.listing.Viewer = page.Data.Viewer.Login
		}
		return page.Data.Viewer.Repositories
	}) {
		return l.finish()
	}

	var orgs []string
	const orgQuery = `query($after: String) { rateLimit { cost remaining resetAt } viewer { login
		organizations(first: 100, after: $after) { totalCount pageInfo { hasNextPage endCursor } nodes { login } } } }`
	after := ""
	for !l.stopped {
		vars := map[string]string{}
		if after != "" {
			vars["after"] = after
		}
		page, ok := l.ask(orgQuery, vars)
		if !ok {
			break
		}
		if page.Data.Viewer == nil || page.Data.Viewer.Organizations == nil {
			l.partial("GitHub did not list the viewer's organisations")
			break
		}
		conn := page.Data.Viewer.Organizations
		for _, org := range conn.Nodes {
			if org.Login != "" {
				orgs = append(orgs, org.Login)
			}
		}
		if !conn.PageInfo.HasNextPage {
			if len(orgs) < conn.TotalCount {
				l.partial("GitHub withheld some of the viewer's organisations")
			}
			break
		}
		after = conn.PageInfo.EndCursor
	}

	const orgReposQuery = `query($org: String!, $after: String) { rateLimit { cost remaining resetAt }
		organization(login: $org) { repositories(first: 100, after: $after) {
			pageInfo { hasNextPage endCursor } nodes { ` + listedRepoFields + ` } } } }`
	for _, org := range orgs {
		if l.stopped {
			break
		}
		l.pages(orgReposQuery, map[string]string{"org": org}, func(page catalogPage) *repoConnection {
			if page.Data.Organization == nil {
				return nil
			}
			return page.Data.Organization.Repositories
		})
	}
	return l.finish()
}

// pages walks one connection to its end, reporting false when the listing has to stop.
func (l *lister) pages(query string, fixed map[string]string, conn func(catalogPage) *repoConnection) bool {
	after := ""
	for !l.stopped {
		vars := map[string]string{}
		for key, value := range fixed {
			vars[key] = value
		}
		if after != "" {
			vars["after"] = after
		}
		page, ok := l.ask(query, vars)
		if !ok {
			return false
		}
		c := conn(page)
		if c == nil {
			l.partial("GitHub left a listing empty")
			return !l.stopped
		}
		l.take(c)
		if !c.PageInfo.HasNextPage {
			return !l.stopped
		}
		if c.PageInfo.EndCursor == "" {
			l.partial("GitHub gave no cursor for the next page")
			return !l.stopped
		}
		after = c.PageInfo.EndCursor
	}
	return false
}

func (l *lister) finish() (RepoListing, Health) {
	if l.listing.Viewer == "" {
		l.partial("GitHub did not say which login the listing ran as")
		if l.health.OK {
			l.health = Health{Reason: l.listing.Reason}
		}
	}
	if !l.listing.Complete && l.listing.Reason == "" {
		l.listing.Reason = "the listing is incomplete"
	}
	return l.listing, l.health
}

// String is a one-line summary for the log: counts and cost, no repository names.
func (r RepoListing) String() string {
	state := "complete"
	if !r.Complete {
		state = "partial (" + r.Reason + ")"
	}
	return fmt.Sprintf("%d repositories, %s, %d requests, %d points", len(r.Repos), state, r.Requests, r.Cost)
}
