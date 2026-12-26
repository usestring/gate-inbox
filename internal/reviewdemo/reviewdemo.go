// Package reviewdemo is the synthetic data behind `gate-inbox demo reviews`.
//
// It exists so the review queue can be walked end to end -- fetch, prepared
// briefing, pull request page, inline drafts, submission -- without a GitHub
// account, a model call, or a real repository. Everything here is invented;
// the values are chosen to exercise the states the real flow has: passing and
// failing checks, unresolved and resolved threads, a draft on an old commit,
// and a trivial change.
package reviewdemo

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
)

// Repo is the only repository the demo knows.
const Repo = "example-org/storefront"

// Reviewer is the login the demo's gh reports, so the requested trigger
// matches the seeded asks.
const Reviewer = "demo-reviewer"

// PR is one synthetic pull request. The fields feed both the review queue's
// search result and the pull request's own page.
type PR struct {
	Number       int
	Title        string
	Author       string
	Head         string
	Additions    int
	Deletions    int
	ChangedFiles int
	Checks       string
	Draft        bool
	Body         string
	Files        []forge.PRFile
	Threads      []forge.ReviewThread
	Comments     []forge.PRComment
	Reviews      []forge.PRComment
	CheckRuns    []forge.CheckRun
}

// PRs is the demo's whole review queue, oldest ask first.
func PRs() []PR {
	return []PR{
		{
			Number: 405, Title: "Update install steps in README", Author: "sam",
			Head: "405a1b2c3d4e5", Additions: 6, Deletions: 2, ChangedFiles: 1,
			Checks: "SUCCESS",
			Body:   "The install section still says `go get`, which no longer builds a binary. This replaces it with `go install` and names where the binary lands.",
			Files: []forge.PRFile{{
				Path: "README.md", Status: "modified", Additions: 6, Deletions: 2,
				Patch: "@@ -12,6 +12,10 @@\n ### Install\n-    go get github.com/example-org/storefront\n+    go install github.com/example-org/storefront@latest\n+\n+The binary lands in `$(go env GOPATH)/bin`.\n+\n Run `storefront serve` from the checkout.\n",
			}},
			CheckRuns: []forge.CheckRun{
				{Name: "docs", State: forge.ChecksPassing, Verdict: "SUCCESS"},
				{Name: "unit-tests", State: forge.ChecksPassing, Verdict: "SUCCESS"},
			},
		},
		{
			Number: 412, Title: "Add CSV export to billing", Author: "alex",
			Head: "412f6e7d8c9b0", Additions: 86, Deletions: 12, ChangedFiles: 4,
			Checks: "SUCCESS",
			Body: "## Why\nFinance currently exports invoices with a hand-run script. A missed run delays the month's close.\n\n" +
				"## Summary\n- Adds `GET /billing/export.csv`, behind the existing billing role.\n- Writes rows through `encoding/csv` so commas and quotes escape.\n\n" +
				"## Risks\nA large month streams for a while; the handler holds no lock while it does.\n\n" +
				"## Trade-offs\nOne CSV shape for now. Finance asked for no column choice yet.\n\n" +
				"## Testing\n- [x] `go test ./billing` covers the header and escaping\n- [x] an empty month writes only the header\n" +
				"- [x] a request without the billing role gets 403\n- [x] commas, quotes and newlines round-trip\n" +
				"- [x] a 50,000-row month streams under a second\n- [x] `go vet ./...` is clean\n- [ ] export a full month on staging",
			Comments: []forge.PRComment{
				{Author: "priya", Body: "Can this reuse the audit writer's paging?", At: time.Date(2026, 11, 28, 15, 4, 0, 0, time.UTC)},
			},
			Reviews: []forge.PRComment{
				{Author: "priya", Body: "The shape looks right. One question about paging.", Review: "COMMENTED", At: time.Date(2026, 11, 28, 15, 5, 0, 0, time.UTC)},
			},
			Files: []forge.PRFile{
				{
					Path: "billing/export.go", Status: "modified", Additions: 26, Deletions: 8,
					Patch: "@@ -10,7 +10,14 @@ func Export(ctx context.Context, w io.Writer) error {\n \tif len(rows) == 0 {\n \t\treturn nil\n \t}\n+\tenc := csv.NewWriter(w)\n+\tdefer enc.Flush()\n \tfor _, row := range rows {\n-\t\tfmt.Fprintln(w, row)\n+\t\tif err := enc.Write(row); err != nil {\n+\t\t\treturn err\n+\t\t}\n \t}\n \treturn nil\n }\n",
				},
				{
					Path: "billing/export_test.go", Status: "modified", Additions: 28, Deletions: 2,
					Patch: "@@ -18,6 +18,15 @@ func TestExport(t *testing.T) {\n \t}\n \twant := \"id,name\\n1,alex\\n\"\n \tif got := buf.String(); got != want {\n \t\tt.Fatalf(\"export = %q, want %q\", got, want)\n \t}\n+\theader, _, _ := strings.Cut(buf.String(), \"\\n\")\n+\tif header != \"id,name\" {\n+\t\tt.Fatalf(\"header = %q, want id,name\", header)\n+\t}\n }\n",
				},
				{
					Path: "docs/billing.md", Status: "modified", Additions: 12, Deletions: 1,
					Patch: "@@ -40,6 +40,18 @@ ## Invoices\n+### CSV export\n+\n+`GET /billing/export.csv` streams every invoice in the caller's org.\n+The response is `text/csv`; the first row is the header.\n+\n ```bash\n curl -H \"Authorization: Bearer $TOKEN\" \\\n   https://api.example.com/billing/export.csv\n ```\n",
				},
				{
					Path: "web/billing.ts", Status: "modified", Additions: 20, Deletions: 1,
					Patch: "@@ -1,3 +1,22 @@\n import { api } from \"./client\";\n+\n+export async function downloadInvoiceCsv(org: string) {\n+  const response = await api.get(`/billing/export.csv?org=${org}`, {\n+    responseType: \"blob\",\n+  });\n+  const url = URL.createObjectURL(response.data);\n+  const link = document.createElement(\"a\");\n+  link.href = url;\n+  link.download = `invoices-${org}.csv`;\n+  link.click();\n+  URL.revokeObjectURL(url);\n+}\n",
				},
			},
			Threads: []forge.ReviewThread{
				{
					Path: "billing/export.go", Side: "RIGHT", Line: 14,
					Comments: []forge.PRComment{{
						Author: "priya", Body: "Deferring Flush is right, but a writer error after the last row would be swallowed. Should this check the deferred error?",
						At: time.Date(2026, 11, 28, 15, 6, 0, 0, time.UTC),
					}},
				},
				{
					Path: "billing/export_test.go", Side: "RIGHT", Line: 22, Resolved: true,
					Comments: []forge.PRComment{{
						Author: "alex", Body: "Added the header assertion.", At: time.Date(2026, 11, 28, 15, 20, 0, 0, time.UTC),
					}},
				},
			},
			CheckRuns: []forge.CheckRun{
				{Name: "unit-tests", State: forge.ChecksPassing, Verdict: "SUCCESS"},
				{Name: "lint", State: forge.ChecksPassing, Verdict: "SUCCESS"},
				{Name: "web-tests", State: forge.ChecksPassing, Verdict: "SUCCESS"},
			},
		},
		{
			Number: 421, Title: "Rate-limit the public API", Author: "priya",
			Head: "421b9c8d7e6f5", Additions: 328, Deletions: 52, ChangedFiles: 2,
			Checks: "FAILURE",
			Body:   "Adds a per-key token bucket to the public API. The client contract says a limited request gets 429 with Retry-After; the tests now assert that.",
			Comments: []forge.PRComment{
				{Author: "alex", Body: "The burst test is red on CI. It looks like the handler still returns 503.", At: time.Date(2026, 11, 29, 9, 12, 0, 0, time.UTC)},
			},
			Reviews: []forge.PRComment{
				{Author: "alex", Body: "Requesting changes until the status code matches the contract.", Review: "CHANGES_REQUESTED", At: time.Date(2026, 11, 29, 9, 14, 0, 0, time.UTC)},
			},
			Files: []forge.PRFile{
				{
					Path: "middleware/limit.go", Status: "modified", Additions: 44, Deletions: 12,
					Patch: "@@ -36,8 +36,15 @@ func Limit(next http.Handler) http.Handler {\n \t\tif !bucket.Allow() {\n-\t\t\thttp.Error(w, \"rate limited\", http.StatusServiceUnavailable)\n+\t\t\tw.Header().Set(\"Retry-After\", \"1\")\n+\t\t\thttp.Error(w, \"rate limited\", http.StatusTooManyRequests)\n \t\t\treturn\n \t\t}\n \t\tnext.ServeHTTP(w, r)\n \t})\n }\n",
				},
				{
					Path: "middleware/limit_test.go", Status: "modified", Additions: 86, Deletions: 18,
					Patch: "@@ -12,7 +12,12 @@ func TestBurst(t *testing.T) {\n \tfor i := 0; i < 10; i++ {\n \t\tw := httptest.NewRecorder()\n \t\th.ServeHTTP(w, req)\n \t}\n+\tif got := w.Code; got != http.StatusTooManyRequests {\n+\t\tt.Fatalf(\"status = %d, want 429\", got)\n+\t}\n }\n",
				},
			},
			Threads: []forge.ReviewThread{
				{
					Path: "middleware/limit.go", Side: "RIGHT", Line: 39,
					Comments: []forge.PRComment{{
						Author: "alex", Body: "The client contract is 429, but the burst test still sees 503 in CI. Is the old error path still reachable from the router?",
						At: time.Date(2026, 11, 29, 9, 13, 0, 0, time.UTC),
					}},
				},
			},
			CheckRuns: []forge.CheckRun{
				{Name: "unit-tests", State: forge.ChecksFailing, Verdict: "FAILURE"},
				{Name: "lint", State: forge.ChecksPassing, Verdict: "SUCCESS"},
				{Name: "integration", State: forge.ChecksPassing, Verdict: "SUCCESS"},
			},
		},
	}
}

func checksState(state string) forge.ChecksState {
	if strings.EqualFold(state, "SUCCESS") {
		return forge.ChecksPassing
	}
	if strings.EqualFold(state, "FAILURE") {
		return forge.ChecksFailing
	}
	return forge.ChecksPending
}

// Requests is the review queue's view of the demo: one requested ask per pull
// request, spread over the last two hours. The biggest change is the oldest,
// so the queue's oldest-first order opens on it.
func Requests(now time.Time) []forge.ReviewRequest {
	var out []forge.ReviewRequest
	for i, pr := range PRs() {
		out = append(out, forge.ReviewRequest{
			Repo: Repo, Number: pr.Number, NodeID: "PR_demo_" + strconv.Itoa(pr.Number),
			Title: pr.Title, Author: pr.Author, URL: fmt.Sprintf("https://github.com/%s/pull/%d", Repo, pr.Number),
			HeadSHA: pr.Head, Draft: pr.Draft, Additions: pr.Additions, Deletions: pr.Deletions,
			ChangedFiles: pr.ChangedFiles, Checks: checksState(pr.Checks),
			Trigger: forge.TriggerRequested, TriggerID: "R_demo_" + strconv.Itoa(pr.Number),
			AckSubject:  "PR_demo_" + strconv.Itoa(pr.Number),
			TriggeredAt: now.Add(-2*time.Hour - time.Duration(i)*time.Minute),
		})
	}
	return out
}

// GH answers the gh calls the board makes in demo mode. It is routed by the
// argument shape rather than shelling out, so the demo data is one Go value
// the tests can inspect.
func GH(args []string) ([]byte, error) {
	if len(args) >= 2 && args[0] == "api" && args[1] == "user" {
		return []byte(Reviewer + "\n"), nil
	}
	if len(args) >= 2 && args[0] == "api" && args[1] == "graphql" {
		query := flagValue(args, "query")
		switch {
		case strings.Contains(query, "addPullRequestReview"):
			return []byte(`{"data":{"addPullRequestReview":{"pullRequestReview":{"id":"PRR_demo"}}}}`), nil
		case strings.Contains(query, "node(id:"):
			return headResponse(query)
		case livePRAlias.MatchString(query):
			return liveResponse(query)
		case strings.Contains(query, "reviewThreads"):
			return detailResponse(args)
		case strings.Contains(query, "search("):
			return searchResponse()
		default:
			return nil, fmt.Errorf("demo gh: no answer for this GraphQL query")
		}
	}
	if len(args) >= 2 && args[0] == "api" {
		for _, arg := range args[1:] {
			if strings.Contains(arg, "/files") {
				return filesResponse(arg)
			}
		}
	}
	return nil, fmt.Errorf("demo gh: unsupported call: %s", strings.Join(args, " "))
}

func flagValue(args []string, name string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value
		}
	}
	return ""
}

func prByNumber(number int) (PR, bool) {
	for _, pr := range PRs() {
		if pr.Number == number {
			return pr, true
		}
	}
	return PR{}, false
}

func searchResponse() ([]byte, error) {
	var nodes []any
	for _, pr := range PRs() {
		nodes = append(nodes, searchNode(pr))
	}
	return json.Marshal(map[string]any{
		"data": map[string]any{
			"rateLimit": map[string]any{"remaining": 4999, "resetAt": "2030-01-01T00:00:00Z"},
			"requested": map[string]any{
				"nodes":    nodes,
				"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""},
			},
		},
	})
}

func searchNode(pr PR) map[string]any {
	return map[string]any{
		"id": "PR_demo_" + strconv.Itoa(pr.Number), "number": pr.Number, "title": pr.Title,
		"url":     fmt.Sprintf("https://github.com/%s/pull/%d", Repo, pr.Number),
		"isDraft": pr.Draft, "headRefOid": pr.Head, "additions": pr.Additions,
		"deletions": pr.Deletions, "changedFiles": pr.ChangedFiles,
		"updatedAt":  time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC).Format(time.RFC3339),
		"author":     map[string]any{"login": pr.Author},
		"repository": map[string]any{"nameWithOwner": Repo},
		"commits": map[string]any{"nodes": []any{map[string]any{
			"commit": map[string]any{"statusCheckRollup": map[string]any{"state": pr.Checks}},
		}}},
		"timelineItems": map[string]any{
			"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""},
			"nodes": []any{map[string]any{
				"__typename": "ReviewRequestedEvent", "id": "R_demo_" + strconv.Itoa(pr.Number),
				"createdAt":         time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC).Format(time.RFC3339),
				"requestedReviewer": map[string]any{"__typename": "User", "login": Reviewer},
			}},
		},
		"comments": map[string]any{
			"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": ""},
			"nodes":    []any{},
		},
	}
}

func detailResponse(args []string) ([]byte, error) {
	// The query is sent with owner/name/number as separate -f/-F flags, so
	// the number is read from the arguments rather than the query text. One
	// repository is enough for the demo.
	number, _ := strconv.Atoi(flagValue(args, "number"))
	if number == 0 {
		return nil, fmt.Errorf("demo gh: no pull request number in the detail call")
	}
	pr, ok := prByNumber(number)
	if !ok {
		return []byte(`{"data":{"repository":{"pullRequest":null}}}`), nil
	}
	return json.Marshal(map[string]any{
		"data": map[string]any{
			"rateLimit":  map[string]any{"remaining": 4999, "resetAt": "2030-01-01T00:00:00Z"},
			"repository": map[string]any{"pullRequest": detailNode(pr)},
		},
	})
}

func detailNode(pr PR) map[string]any {
	comments := make([]any, 0, len(pr.Comments))
	for _, c := range pr.Comments {
		comments = append(comments, commentNode(c))
	}
	reviews := make([]any, 0, len(pr.Reviews))
	for _, r := range pr.Reviews {
		reviews = append(reviews, map[string]any{
			"body": r.Body, "state": r.Review, "submittedAt": r.At.Format(time.RFC3339),
			"author": map[string]any{"login": r.Author},
		})
	}
	threads := make([]any, 0, len(pr.Threads))
	for _, t := range pr.Threads {
		threadComments := make([]any, 0, len(t.Comments))
		for _, c := range t.Comments {
			threadComments = append(threadComments, commentNode(c))
		}
		threads = append(threads, map[string]any{
			"isResolved": t.Resolved, "isOutdated": t.Outdated, "path": t.Path,
			"line": t.Line, "diffSide": t.Side,
			"comments": map[string]any{"nodes": threadComments},
		})
	}
	checks := make([]any, 0, len(pr.CheckRuns))
	for _, c := range pr.CheckRuns {
		checks = append(checks, map[string]any{
			"__typename": "CheckRun", "name": c.Name, "status": "COMPLETED",
			"conclusion": c.Verdict, "detailsUrl": "https://github.com/" + Repo + "/actions",
		})
	}
	return map[string]any{
		"id": "PR_demo_" + strconv.Itoa(pr.Number), "number": pr.Number, "title": pr.Title,
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", Repo, pr.Number), "body": pr.Body,
		"isDraft": pr.Draft, "headRefOid": pr.Head, "baseRefName": "main", "headRefName": "demo/" + strconv.Itoa(pr.Number),
		"additions": pr.Additions, "deletions": pr.Deletions,
		"author":      map[string]any{"login": pr.Author},
		"commitCount": map[string]any{"totalCount": 2},
		"comments":    map[string]any{"nodes": comments},
		"reviews":     map[string]any{"nodes": reviews},
		"reviewThreads": map[string]any{
			"nodes": threads,
		},
		"head": map[string]any{"nodes": []any{map[string]any{
			"commit": map[string]any{"statusCheckRollup": map[string]any{
				"state":    pr.Checks,
				"contexts": map[string]any{"nodes": checks},
			}},
		}}},
	}
}

func commentNode(c forge.PRComment) map[string]any {
	return map[string]any{
		"body": c.Body, "createdAt": c.At.Format(time.RFC3339),
		"author": map[string]any{"login": c.Author},
	}
}

var headNodeID = regexp.MustCompile(`PR_demo_(\d+)`)

// headResponse answers the head check SubmitReview makes before it posts.
func headResponse(query string) ([]byte, error) {
	match := headNodeID.FindStringSubmatch(query)
	if match == nil {
		return nil, fmt.Errorf("demo gh: no pull request id in the head query")
	}
	number, _ := strconv.Atoi(match[1])
	pr, ok := prByNumber(number)
	if !ok {
		return []byte(`{"data":{"node":null}}`), nil
	}
	return json.Marshal(map[string]any{"data": map[string]any{"node": map[string]any{"headRefOid": pr.Head}}})
}

// livePRAlias matches one pull request of the board's batched live look,
// which names each by an alias and a literal number.
var livePRAlias = regexp.MustCompile(`(p\d+): repository\(owner: "[^"]+", name: "[^"]+"\) \{ pullRequest\(number: (\d+)\)`)

// liveResponse answers the live look the review batch makes before it
// admits a pull request: every demo pull request is open and merges cleanly.
func liveResponse(query string) ([]byte, error) {
	data := map[string]any{"rateLimit": map[string]any{"remaining": 4999, "resetAt": "2030-01-01T00:00:00Z"}}
	for _, match := range livePRAlias.FindAllStringSubmatch(query, -1) {
		number, _ := strconv.Atoi(match[2])
		pr, ok := prByNumber(number)
		if !ok {
			data[match[1]] = map[string]any{"pullRequest": nil}
			continue
		}
		data[match[1]] = map[string]any{"pullRequest": map[string]any{
			"number": pr.Number, "title": pr.Title, "isDraft": pr.Draft, "state": "OPEN",
			"mergeable": "MERGEABLE", "headRefOid": pr.Head,
			"url":        fmt.Sprintf("https://github.com/%s/pull/%d", Repo, pr.Number),
			"repository": map[string]any{"nameWithOwner": Repo},
			"commits": map[string]any{"nodes": []any{map[string]any{
				"commit": map[string]any{"oid": pr.Head, "statusCheckRollup": map[string]any{"state": pr.Checks}},
			}}},
		}}
	}
	return json.Marshal(map[string]any{"data": data})
}

var filesPath = regexp.MustCompile(`repos/([^/]+/[^/]+)/pulls/(\d+)/files`)

func filesResponse(arg string) ([]byte, error) {
	match := filesPath.FindStringSubmatch(arg)
	if match == nil || !strings.EqualFold(match[1], Repo) {
		return []byte("[]"), nil
	}
	number, _ := strconv.Atoi(match[2])
	pr, ok := prByNumber(number)
	if !ok {
		return []byte("[]"), nil
	}
	files := make([]any, 0, len(pr.Files))
	for _, f := range pr.Files {
		files = append(files, map[string]any{
			"filename": f.Path, "previous_filename": f.Previous, "status": f.Status,
			"additions": f.Additions, "deletions": f.Deletions, "patch": f.Patch,
		})
	}
	return json.Marshal(files)
}

// Briefing is the fake review session's answer to a prepared prompt. It is
// deliberately shaped like the real default prompt's answer: what and why,
// unresolved threads, mergeability, checks, focus, and a recommendation.
// The closing "demo data" line is what keeps the screen honest.
func Briefing(number int) string {
	pr, ok := prByNumber(number)
	if !ok {
		return "Demo briefing: no such pull request."
	}
	var threads []string
	for _, t := range pr.Threads {
		if t.Resolved || t.Outdated || len(t.Comments) == 0 {
			continue
		}
		threads = append(threads, fmt.Sprintf("%s:%d — %s", t.Path, t.Line, t.Comments[len(t.Comments)-1].Body))
	}
	unresolved := "none"
	if len(threads) > 0 {
		unresolved = strings.Join(threads, "\n  ")
	}
	checks := "all passing"
	if pr.Checks == "FAILURE" {
		checks = "1 failing: unit-tests (TestBurst expects 429, the handler still returns 503)"
	}
	return fmt.Sprintf("Demo briefing for %s#%d (synthetic data)\n\n"+
		"What it changes: %s\n"+
		"Author: %s · +%d −%d across %d files\n\n"+
		"Unresolved threads:\n  %s\n\n"+
		"Merge: clean; no conflicts.\n"+
		"Checks: %s\n\n"+
		"Focus: %s\n"+
		"Recommendation: %s\n\n"+
		"This briefing is generated from canned demo data. No GitHub call, model or account was used.",
		Repo, pr.Number, pr.Title, pr.Author, pr.Additions, pr.Deletions, len(pr.Files),
		unresolved, checks, focus(pr), recommendation(pr))
}

func focus(pr PR) string {
	if len(pr.Files) == 0 {
		return "the changed files"
	}
	return pr.Files[0].Path
}

func recommendation(pr PR) string {
	if pr.Checks == "FAILURE" {
		return "request changes — fix the 429 path before merging"
	}
	if len(pr.Threads) > 0 && !pr.Threads[0].Resolved {
		return "comment on the unresolved thread, then approve once it is settled"
	}
	return "approve — the change is small and the checks pass"
}

// Brief is the structured brief the fake review session records with
// pr_brief, so the demo's queue and review page show a written briefing
// rather than one that never arrived.
type Brief struct {
	Intent, Summary, Risks, NextStep string
}

// BriefFor is pull request number's canned brief.
func BriefFor(number int) (Brief, bool) {
	pr, ok := prByNumber(number)
	if !ok {
		return Brief{}, false
	}
	intent, _, _ := strings.Cut(strings.TrimPrefix(pr.Body, "## Why\n"), ". ")
	risks := "none beyond the diff itself"
	if len(pr.Threads) > 0 && !pr.Threads[0].Resolved {
		risks = "an unresolved thread on " + pr.Threads[0].Path
	}
	if pr.Checks == "FAILURE" {
		risks = "unit-tests fail: TestBurst expects 429 and the handler still returns 503"
	}
	return Brief{
		Intent:   strings.TrimSuffix(intent, ".") + ".",
		Summary:  fmt.Sprintf("%s: +%d −%d across %d files, focused on %s (synthetic demo data).", pr.Title, pr.Additions, pr.Deletions, len(pr.Files), focus(pr)),
		Risks:    risks,
		NextStep: recommendation(pr),
	}, true
}
