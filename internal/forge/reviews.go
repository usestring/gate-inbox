package forge

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Trigger is what put a pull request in front of the operator for review.
type Trigger string

const (
	// TriggerRequested is the operator named in the pull request's Reviewers.
	TriggerRequested Trigger = "requested"
	// TriggerLabel is the review label added to the pull request.
	TriggerLabel Trigger = "label"
	// TriggerComment is the review command written in a comment.
	TriggerComment Trigger = "comment"
	// TriggerMine is an open pull request the operator authored, one their agents opened
	// included. Nobody asked for it, so it is never acknowledged; its one ask per pull request
	// is MineTriggerID.
	TriggerMine Trigger = "mine"
)

// MineTriggerID is the ask id of every TriggerMine row: authorship is one standing ask per pull
// request, so the same pull request found again is the same row, and a dismissal sticks.
const MineTriggerID = "author"

// minePageSize and minePages bound the authored search: pages of 50, up to 500 pull requests.
// Unlike the asks, an operator's own open pull requests routinely outnumber searchFirst.
const (
	minePageSize = 50
	minePages    = 10
	// MineLimit is the most authored pull requests one fetch reads. A fetch that reached it may
	// have missed some, so its list must not be taken as complete.
	MineLimit = minePageSize * minePages
)

// ReviewSearch is what counts as a request for the operator's review.
type ReviewSearch struct {
	Triggers []Trigger
	// Label and Command are searched only inside Orgs: a label name or a phrase is not the
	// operator's to claim across the whole of GitHub, so with no orgs those triggers are off.
	Label   string
	Command string
	Orgs    []string
	// Commenters, when set, is who may ask by comment. Empty is anyone who can comment.
	Commenters []string
}

// ReviewRequest is one ask for the operator's review: the pull request, and which trigger asked.
//
// TriggerID names the ask itself -- the review-request event, the labelling, the comment -- so a
// pull request asked about again is a new request rather than the old one found twice.
type ReviewRequest struct {
	Repo         string
	Number       int
	NodeID       string
	Title        string
	Author       string
	URL          string
	HeadSHA      string
	Draft        bool
	Additions    int
	Deletions    int
	ChangedFiles int
	Checks       ChecksState
	// BaseRef is the branch the pull request merges into. Conflicting is GitHub's explicit
	// CONFLICTING verdict; UNKNOWN, GitHub still computing, never counts as a conflict.
	BaseRef     string
	Conflicting bool
	Trigger     Trigger
	TriggerID   string
	// AckSubject is the node a reaction acknowledging the ask goes on: the comment that asked,
	// or the pull request for the other triggers.
	AckSubject  string
	TriggeredAt time.Time
	// OriginHints are the ids the body names for the session that opened the pull request; see
	// originHints. Only the operator's own pull requests are read for them.
	OriginHints []string
}

// Key is the request's identity: one pull request, one ask.
func (r ReviewRequest) Key() string {
	return fmt.Sprintf("%s#%d/%s/%s", r.Repo, r.Number, r.Trigger, r.TriggerID)
}

// searchFirst caps each search. A queue of more than this many open asks is not one an operator
// works through by hand, and the nested timelines make every node costly.
const searchFirst = 30

// pullRequestFields is what every row reads about the pull request itself.
const pullRequestFields = `
		id number title url isDraft headRefOid baseRefName mergeable additions deletions changedFiles updatedAt createdAt
		author { login }
		repository { nameWithOwner }
		commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
`

const reviewPRFields = `
	... on PullRequest {` + pullRequestFields + `
		timelineItems(last: 30, itemTypes: [REVIEW_REQUESTED_EVENT, LABELED_EVENT]) {` + reviewTimelineFields + `}
		comments(last: 50) {` + reviewCommentFields + `}
	}
`

const reviewTimelineFields = `
		pageInfo { hasPreviousPage startCursor }
		nodes {
			__typename
			... on ReviewRequestedEvent { id createdAt requestedReviewer {
				__typename ... on User { login } } }
			... on LabeledEvent { id createdAt label { name } }
		}
`

const reviewCommentFields = `
		pageInfo { hasPreviousPage startCursor }
		nodes { id body createdAt author { login } }
`

type reviewPRNode struct {
	ID           string    `json:"id"`
	Number       int       `json:"number"`
	Title        string    `json:"title"`
	URL          string    `json:"url"`
	IsDraft      bool      `json:"isDraft"`
	HeadRefOid   string    `json:"headRefOid"`
	BaseRefName  string    `json:"baseRefName"`
	Mergeable    string    `json:"mergeable"`
	Additions    int       `json:"additions"`
	Deletions    int       `json:"deletions"`
	ChangedFiles int       `json:"changedFiles"`
	UpdatedAt    time.Time `json:"updatedAt"`
	CreatedAt    time.Time `json:"createdAt"`
	Body         string    `json:"body"`
	Author       *struct {
		Login string `json:"login"`
	} `json:"author"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	TimelineItems struct {
		PageInfo struct {
			HasPreviousPage bool   `json:"hasPreviousPage"`
			StartCursor     string `json:"startCursor"`
		} `json:"pageInfo"`
		Nodes []struct {
			Typename          string    `json:"__typename"`
			ID                string    `json:"id"`
			CreatedAt         time.Time `json:"createdAt"`
			RequestedReviewer *struct {
				Typename string `json:"__typename"`
				Login    string `json:"login"`
			} `json:"requestedReviewer"`
			Label *struct {
				Name string `json:"name"`
			} `json:"label"`
		} `json:"nodes"`
	} `json:"timelineItems"`
	Comments struct {
		PageInfo struct {
			HasPreviousPage bool   `json:"hasPreviousPage"`
			StartCursor     string `json:"startCursor"`
		} `json:"pageInfo"`
		Nodes []struct {
			ID        string    `json:"id"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"createdAt"`
			Author    *struct {
				Login string `json:"login"`
			} `json:"author"`
		} `json:"nodes"`
	} `json:"comments"`
}

// reviewQuery is one GraphQL document holding a search per enabled trigger, aliased by trigger.
func reviewQuery(search ReviewSearch, login string) (string, bool) {
	scope := ""
	for _, org := range search.Orgs {
		if org = strings.TrimSpace(org); org != "" {
			scope += " org:" + org
		}
	}
	var parts []string
	add := func(trigger Trigger, q string) {
		parts = append(parts, fmt.Sprintf(
			`%s: search(query: %q, type: ISSUE, first: %d) { nodes { %s } }`,
			trigger, "is:open is:pr archived:false "+q, searchFirst, reviewPRFields))
	}
	for _, trigger := range search.Triggers {
		switch trigger {
		case TriggerRequested:
			if login != "" {
				add(trigger, "review-requested:"+login)
			}
		case TriggerLabel:
			if scope != "" && search.Label != "" {
				add(trigger, fmt.Sprintf("label:%q", search.Label)+scope)
			}
		case TriggerComment:
			if scope != "" && search.Command != "" {
				add(trigger, fmt.Sprintf("in:comments %q", search.Command)+scope)
			}
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return "query { rateLimit { remaining resetAt } " + strings.Join(parts, " ") + "}", true
}

// viewerLogin is the login gh is signed in as, asked once and kept: the requested search names it.
func (g *GitHub) viewerLogin() (string, Health) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.login != "" {
		return g.login, Health{OK: true}
	}
	out, err := g.Run("api", "user", "--jq", ".login")
	if err != nil {
		return "", g.failed(ghReason(err), rateLimitedBy(err), nil)
	}
	if g.login = strings.TrimSpace(string(out)); g.login == "" {
		return "", Health{Reason: "gh did not say which login it is signed in as"}
	}
	return g.login, Health{OK: true}
}

// ReviewRequests asks GitHub for every open ask for the operator's review.
//
// A search hit is only a candidate. The comment search matches the phrase anywhere in any comment,
// so each hit is confirmed against the comments themselves: a comment counts when one of its lines
// starts with the command. A label hit carries the labelling that applied it, and a requested hit
// the request that named the operator, so the same ask is the same key across ingests.
func (g *GitHub) ReviewRequests(search ReviewSearch) ([]ReviewRequest, Health) {
	login := ""
	if slices.Contains(search.Triggers, TriggerRequested) || slices.Contains(search.Triggers, TriggerMine) {
		var health Health
		if login, health = g.viewerLogin(); !health.OK {
			return nil, health
		}
	}
	asks, health := g.askedReviews(search, login)
	if !health.OK || !slices.Contains(search.Triggers, TriggerMine) {
		return asks, health
	}
	mine, mineHealth := g.authoredPRs(login)
	if !mineHealth.OK {
		return nil, mineHealth
	}
	if health.RetryAfter.IsZero() {
		health.RetryAfter = mineHealth.RetryAfter
	}
	return append(asks, mine...), health
}

// askedReviews is the requested, label and comment asks, in one search per trigger.
func (g *GitHub) askedReviews(search ReviewSearch, login string) ([]ReviewRequest, Health) {
	query, ok := reviewQuery(search, login)
	if !ok {
		return nil, Health{OK: true}
	}
	out, runErr := g.Run("api", "graphql", "-f", "query="+query)

	var response prResponse
	if json.Unmarshal(out, &response) != nil {
		if runErr != nil {
			return nil, g.failed(ghReason(runErr), rateLimitedBy(runErr), nil)
		}
		return nil, Health{Reason: "could not read gh's response"}
	}

	limited, wider := rateLimitedBy(runErr), ""
	for _, failure := range response.Errors {
		if strings.EqualFold(failure.Type, "RATE_LIMITED") {
			limited = true
		} else if wider == "" {
			wider = firstLine(failure.Message)
		}
	}
	if limited {
		return nil, g.failed("GitHub rate limit reached", true, response.budget())
	}

	var requests []ReviewRequest
	for _, trigger := range search.Triggers {
		var result struct {
			Nodes []reviewPRNode `json:"nodes"`
		}
		if json.Unmarshal(response.Data[string(trigger)], &result) != nil {
			continue
		}
		for _, node := range result.Nodes {
			if node.Number == 0 {
				continue
			}
			asks := reviewRequestsFrom(node, trigger, search, login)
			for len(asks) == 0 && trigger != TriggerComment && node.TimelineItems.PageInfo.HasPreviousPage {
				page, health := g.olderReviewPage(node, trigger)
				if !health.OK {
					return nil, health
				}
				node.TimelineItems = page.TimelineItems
				asks = reviewRequestsFrom(node, trigger, search, login)
			}
			for trigger == TriggerComment && node.Comments.PageInfo.HasPreviousPage {
				page, health := g.olderReviewPage(node, trigger)
				if !health.OK {
					return nil, health
				}
				node.Comments = page.Comments
				asks = append(asks, reviewRequestsFrom(node, trigger, search, login)...)
			}
			requests = append(requests, asks...)
		}
	}

	health := Health{OK: true}
	switch {
	case wider != "":
		health = Health{Reason: wider}
	case runErr != nil && len(response.Errors) == 0:
		return nil, g.failed(ghReason(runErr), false, response.budget())
	default:
		if budget := response.budget(); budget != nil && budget.Remaining < budgetReserve {
			health.RetryAfter = budget.ResetAt
		}
	}
	return requests, health
}

// authoredPRs is every open pull request login authored, newest first, a page at a time. It reads
// none of the timelines and comments the asks need, so a long list stays cheap.
func (g *GitHub) authoredPRs(login string) ([]ReviewRequest, Health) {
	q := "is:open is:pr archived:false sort:created-desc author:" + login
	var out []ReviewRequest
	var budget *rateBudget
	after := ""
	for page := 0; page < minePages; page++ {
		cursor := ""
		if after != "" {
			cursor = ", after: " + gqlString(after)
		}
		query := fmt.Sprintf(`query { rateLimit { remaining resetAt } mine: search(query: %s, type: ISSUE, first: %d%s) {
			pageInfo { hasNextPage endCursor } nodes { %s } } }`, gqlString(q), minePageSize, cursor, minePRFields)
		raw, runErr := g.Run("api", "graphql", "-f", "query="+query)
		var response prResponse
		if json.Unmarshal(raw, &response) != nil {
			if runErr != nil {
				return nil, g.failed(ghReason(runErr), rateLimitedBy(runErr), nil)
			}
			return nil, Health{Reason: "could not read gh's response"}
		}
		for _, failure := range response.Errors {
			if strings.EqualFold(failure.Type, "RATE_LIMITED") {
				return nil, g.failed("GitHub rate limit reached", true, response.budget())
			}
		}
		if len(response.Errors) > 0 {
			return nil, Health{Reason: firstLine(response.Errors[0].Message)}
		}
		if runErr != nil {
			return nil, g.failed(ghReason(runErr), rateLimitedBy(runErr), response.budget())
		}
		budget = response.budget()
		var result struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []reviewPRNode `json:"nodes"`
		}
		if err := json.Unmarshal(response.Data["mine"], &result); err != nil {
			return nil, Health{Reason: "could not read your pull requests"}
		}
		for _, node := range result.Nodes {
			if node.Number != 0 {
				out = append(out, mineRequest(node))
			}
		}
		if !result.PageInfo.HasNextPage || result.PageInfo.EndCursor == "" || result.PageInfo.EndCursor == after {
			break
		}
		after = result.PageInfo.EndCursor
	}
	health := Health{OK: true}
	if budget != nil && budget.Remaining < budgetReserve {
		health.RetryAfter = budget.ResetAt
	}
	return out, health
}

const minePRFields = `... on PullRequest {` + pullRequestFields + ` body }`

// mineRequest is the standing ask for one of the operator's own pull requests, dated when it was
// opened so the queue can put the newest first.
func mineRequest(node reviewPRNode) ReviewRequest {
	r := pullRequestRow(node, TriggerMine)
	r.TriggerID, r.TriggeredAt = MineTriggerID, node.CreatedAt
	r.OriginHints = originHints(node.Body)
	return r
}

var (
	// boardSessionName is a board session's tmux session, gi_ and its id, as an agent that opened
	// the pull request from one may record it in the body.
	boardSessionName = regexp.MustCompile(`\bgi_([0-9a-f]{6,})\b`)
	// agentSessionLine is a "Session: <id>" line naming the agent's own conversation, a UUID for
	// Claude and Codex and ses_ for OpenCode. Ids are matched as written: OpenCode's are
	// case-sensitive.
	agentSessionLine = regexp.MustCompile("(?mi)^[\\s*-]*session:\\s*`?([A-Za-z0-9_-]{8,})`?\\s*$")
)

// originHints is every session id body names, board and agent session ids alike. The store
// matches them against the board's sessions, so an id from another board matches nothing.
func originHints(body string) []string {
	var hints []string
	for _, m := range boardSessionName.FindAllStringSubmatch(body, -1) {
		hints = append(hints, m[1])
	}
	for _, m := range agentSessionLine.FindAllStringSubmatch(body, -1) {
		hints = append(hints, m[1])
	}
	return hints
}

// pullRequestRow is the pull request's own fields as a row under trigger, before any ask is
// read from it.
func pullRequestRow(node reviewPRNode, trigger Trigger) ReviewRequest {
	r := ReviewRequest{
		Repo:         node.Repository.NameWithOwner,
		Number:       node.Number,
		NodeID:       node.ID,
		Title:        node.Title,
		URL:          node.URL,
		HeadSHA:      node.HeadRefOid,
		Draft:        node.IsDraft,
		Additions:    node.Additions,
		Deletions:    node.Deletions,
		ChangedFiles: node.ChangedFiles,
		Checks:       reviewChecks(node),
		BaseRef:      node.BaseRefName,
		Conflicting:  node.Mergeable == "CONFLICTING",
		Trigger:      trigger,
	}
	if node.Author != nil {
		r.Author = node.Author.Login
	}
	return r
}

func (g *GitHub) olderReviewPage(node reviewPRNode, trigger Trigger) (reviewPRNode, Health) {
	cursor := node.TimelineItems.PageInfo.StartCursor
	connection, filters, fields := "timelineItems", ", itemTypes: [REVIEW_REQUESTED_EVENT, LABELED_EVENT]", reviewTimelineFields
	if trigger == TriggerComment {
		cursor = node.Comments.PageInfo.StartCursor
		connection, filters, fields = "comments", "", reviewCommentFields
	}
	if cursor == "" {
		return reviewPRNode{}, Health{Reason: "review connection is missing its pagination cursor"}
	}
	query := fmt.Sprintf(`query { rateLimit { remaining resetAt } node(id: %q) {
		... on PullRequest { %s(last: 100, before: %q%s) { %s } }
	} }`, node.ID, connection, cursor, filters, fields)
	out, runErr := g.Run("api", "graphql", "-f", "query="+query)
	var response prResponse
	if err := json.Unmarshal(out, &response); err != nil {
		if runErr != nil {
			return reviewPRNode{}, g.failed(ghReason(runErr), rateLimitedBy(runErr), nil)
		}
		return reviewPRNode{}, Health{Reason: "could not read review pagination response"}
	}
	for _, failure := range response.Errors {
		if strings.EqualFold(failure.Type, "RATE_LIMITED") {
			return reviewPRNode{}, g.failed("GitHub rate limit reached", true, response.budget())
		}
	}
	if len(response.Errors) > 0 {
		return reviewPRNode{}, Health{Reason: firstLine(response.Errors[0].Message)}
	}
	if runErr != nil {
		return reviewPRNode{}, g.failed(ghReason(runErr), rateLimitedBy(runErr), response.budget())
	}
	var page reviewPRNode
	if err := json.Unmarshal(response.Data["node"], &page); err != nil {
		return reviewPRNode{}, Health{Reason: "could not read older review events"}
	}
	count := len(page.TimelineItems.Nodes)
	hasPrevious, nextCursor := page.TimelineItems.PageInfo.HasPreviousPage, page.TimelineItems.PageInfo.StartCursor
	if trigger == TriggerComment {
		count = len(page.Comments.Nodes)
		hasPrevious, nextCursor = page.Comments.PageInfo.HasPreviousPage, page.Comments.PageInfo.StartCursor
	}
	if count == 0 {
		return reviewPRNode{}, Health{Reason: "could not read older review events"}
	}
	if hasPrevious && (nextCursor == "" || nextCursor == cursor) {
		return reviewPRNode{}, Health{Reason: "review pagination did not advance"}
	}
	return page, Health{OK: true}
}

// reviewRequestsFrom is the asks one search hit stands for under one trigger: none when the hit
// does not hold up, one for a request or a label, and one per asking comment.
func reviewRequestsFrom(node reviewPRNode, trigger Trigger, search ReviewSearch, viewer string) []ReviewRequest {
	base := pullRequestRow(node, trigger)
	base.AckSubject = node.ID

	switch trigger {
	case TriggerRequested:
		for _, item := range node.TimelineItems.Nodes {
			if item.Typename != "ReviewRequestedEvent" || item.RequestedReviewer == nil {
				continue
			}
			who := item.RequestedReviewer
			if who.Typename != "User" || !strings.EqualFold(who.Login, viewer) {
				continue
			}
			base.TriggerID, base.TriggeredAt = item.ID, item.CreatedAt
		}
		if base.TriggerID == "" {
			return nil
		}
		return []ReviewRequest{base}
	case TriggerLabel:
		found := false
		for _, item := range node.TimelineItems.Nodes {
			if item.Typename == "LabeledEvent" && item.Label != nil && strings.EqualFold(item.Label.Name, search.Label) {
				base.TriggerID, base.TriggeredAt, found = item.ID, item.CreatedAt, true
			}
		}
		if !found {
			return nil
		}
		return []ReviewRequest{base}
	case TriggerComment:
		var out []ReviewRequest
		for _, comment := range node.Comments.Nodes {
			author := ""
			if comment.Author != nil {
				author = comment.Author.Login
			}
			if !asksForReview(comment.Body, search.Command) {
				continue
			}
			if len(search.Commenters) > 0 && !slices.ContainsFunc(search.Commenters, func(c string) bool {
				return strings.EqualFold(c, author)
			}) {
				continue
			}
			ask := base
			ask.TriggerID, ask.AckSubject, ask.TriggeredAt = comment.ID, comment.ID, comment.CreatedAt
			out = append(out, ask)
		}
		return out
	}
	return nil
}

// asksForReview is whether a comment has a line that starts with the command. A comment quoting
// the command mid-sentence, or in a reply quote, is talking about it rather than asking.
func asksForReview(body, command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, command) && (len(line) == len(command) || line[len(command)] == ' ') {
			return true
		}
	}
	return false
}

func reviewChecks(node reviewPRNode) ChecksState {
	if len(node.Commits.Nodes) == 0 || node.Commits.Nodes[0].Commit.StatusCheckRollup == nil {
		return ChecksNone
	}
	switch strings.ToUpper(node.Commits.Nodes[0].Commit.StatusCheckRollup.State) {
	case "SUCCESS":
		return ChecksPassing
	case "FAILURE", "ERROR":
		return ChecksFailing
	default:
		return ChecksPending
	}
}

// Acknowledge leaves an eyes reaction on each subject, so whoever asked sees the ask was picked up. One
// mutation for all of them; a reaction the viewer already left is a no-op on GitHub's side.
func (g *GitHub) Acknowledge(subjects []string) error {
	var parts []string
	for i, subject := range subjects {
		if subject == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf(`a%d: addReaction(input: {subjectId: %q, content: EYES}) { clientMutationId }`, i, subject))
	}
	if len(parts) == 0 {
		return nil
	}
	out, err := g.Run("api", "graphql", "-f", "query=mutation { "+strings.Join(parts, " ")+" }")
	if err != nil {
		var response prResponse
		if json.Unmarshal(out, &response) == nil && len(response.Errors) > 0 {
			return fmt.Errorf("%s", firstLine(response.Errors[0].Message))
		}
		return fmt.Errorf("%s", ghReason(err))
	}
	return nil
}

// MergePullRequest merges an open pull request with the repository's default
// merge method. headSHA pins the commit the operator was looking at: GitHub
// refuses the merge when the branch has moved since, so a page left open
// cannot land code nobody read.
func (g *GitHub) MergePullRequest(repo string, number int, headSHA string) error {
	args := []string{"api", "-X", "PUT", fmt.Sprintf("repos/%s/pulls/%d/merge", repo, number)}
	if headSHA != "" {
		args = append(args, "-f", "sha="+headSHA)
	}
	out, err := g.Run(args...)
	var answer struct {
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if json.Unmarshal(out, &answer) == nil && !answer.Merged && answer.Message != "" {
		return fmt.Errorf("%s", firstLine(answer.Message))
	}
	if err != nil {
		return fmt.Errorf("%s", ghReason(err))
	}
	if answer.Merged {
		return nil
	}
	return fmt.Errorf("GitHub did not merge the pull request")
}

// SetPullRequestDraft turns a pull request into a draft, or marks it ready for
// review. GitHub spells the two directions as separate mutations rather than
// one field, so the node id is read first and the matching mutation sent.
func (g *GitHub) SetPullRequestDraft(repo string, number int, draft bool) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return fmt.Errorf("not a pull request: %s#%d", repo, number)
	}
	query := fmt.Sprintf(`query { repository(owner: %s, name: %s) { pullRequest(number: %d) { id } } }`,
		gqlString(owner), gqlString(name), number)
	out, err := g.Run("api", "graphql", "-f", "query="+query)
	var response prResponse
	if decodeErr := json.Unmarshal(out, &response); decodeErr != nil {
		if err != nil {
			return fmt.Errorf("%s", ghReason(err))
		}
		return fmt.Errorf("read pull request: %w", decodeErr)
	}
	if len(response.Errors) > 0 {
		return fmt.Errorf("%s", firstLine(response.Errors[0].Message))
	}
	if err != nil {
		return fmt.Errorf("%s", ghReason(err))
	}
	var repository struct {
		PullRequest struct {
			ID string `json:"id"`
		} `json:"pullRequest"`
	}
	if err := json.Unmarshal(response.Data["repository"], &repository); err != nil {
		return fmt.Errorf("read pull request: %w", err)
	}
	if repository.PullRequest.ID == "" {
		return fmt.Errorf("pull request %s#%d not found", repo, number)
	}
	mutation, verb := "convertPullRequestToDraft", "turn into a draft"
	if !draft {
		mutation, verb = "markPullRequestReadyForReview", "mark ready for review"
	}
	update := fmt.Sprintf(`mutation { %s(input: {pullRequestId: %s}) { pullRequest { isDraft } } }`,
		mutation, gqlString(repository.PullRequest.ID))
	out, err = g.Run("api", "graphql", "-f", "query="+update)
	response = prResponse{}
	if decodeErr := json.Unmarshal(out, &response); decodeErr != nil {
		if err != nil {
			return fmt.Errorf("%s", ghReason(err))
		}
		return fmt.Errorf("could not %s: %w", verb, decodeErr)
	}
	if len(response.Errors) > 0 {
		return fmt.Errorf("%s", firstLine(response.Errors[0].Message))
	}
	if err != nil {
		return fmt.Errorf("%s", ghReason(err))
	}
	return nil
}

// Review events SubmitReview accepts, as GitHub names them.
const (
	ReviewComment        = "COMMENT"
	ReviewApprove        = "APPROVE"
	ReviewRequestChanges = "REQUEST_CHANGES"
)

// DraftThread is one inline comment a review carries.
type DraftThread struct {
	Path string
	Line int
	Side string
	Body string
}

// SubmitReview posts one review on the pull request with node id prID after checking the
// displayed head is still current. commitOID pins the review, but is not a precondition.
func (g *GitHub) SubmitReview(prID, headSHA, event, body string, threads []DraftThread) error {
	query := fmt.Sprintf(`query { node(id: %s) { ... on PullRequest { headRefOid } } }`, gqlString(prID))
	out, err := g.Run("api", "graphql", "-f", "query="+query)
	var snapshot prResponse
	if decodeErr := json.Unmarshal(out, &snapshot); decodeErr != nil {
		if err != nil {
			return fmt.Errorf("%s", ghReason(err))
		}
		return fmt.Errorf("read pull request head: %w", decodeErr)
	}
	if len(snapshot.Errors) > 0 {
		return fmt.Errorf("%s", firstLine(snapshot.Errors[0].Message))
	}
	if err != nil {
		return fmt.Errorf("%s", ghReason(err))
	}
	var node struct {
		HeadSHA string `json:"headRefOid"`
	}
	if err := json.Unmarshal(snapshot.Data["node"], &node); err != nil {
		return fmt.Errorf("read pull request head: %w", err)
	}
	if node.HeadSHA == "" || headSHA == "" {
		return fmt.Errorf("could not verify the pull request head; refresh before submitting")
	}
	if node.HeadSHA != headSHA {
		return fmt.Errorf("the pull request head changed; refresh before submitting")
	}
	var parts []string
	for _, t := range threads {
		parts = append(parts, fmt.Sprintf(`{path: %s, line: %d, side: %s, body: %s}`,
			gqlString(t.Path), t.Line, t.Side, gqlString(t.Body)))
	}
	mutation := fmt.Sprintf(`mutation { addPullRequestReview(input: {pullRequestId: %s, commitOID: %s, event: %s, body: %s, threads: [%s]}) { pullRequestReview { id } } }`,
		gqlString(prID), gqlString(headSHA), event, gqlString(body), strings.Join(parts, ", "))
	out, err = g.Run("api", "graphql", "-f", "query="+mutation)
	var response prResponse
	if json.Unmarshal(out, &response) == nil && len(response.Errors) > 0 {
		return fmt.Errorf("%s", firstLine(response.Errors[0].Message))
	}
	if err != nil {
		return fmt.Errorf("%s", ghReason(err))
	}
	return nil
}

// gqlString quotes s as a GraphQL string literal; JSON's escapes are a subset GraphQL accepts.
func gqlString(s string) string {
	quoted, _ := json.Marshal(s)
	return string(quoted)
}
