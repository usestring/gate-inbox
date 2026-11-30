package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

func TestStageDemoWritesAScratchReviewBoard(t *testing.T) {
	dir := t.TempDir()
	if err := stageDemo(dir, "/bin/true", "demo-test-socket"); err != nil {
		t.Fatal(err)
	}

	config, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`tmux_socket = "demo-test-socket"`,
		`[integrations.reviews]`,
		`tool = "demo"`,
		`orgs = []`,
		`[tools.demo]`,
		`prompt_mode = "send"`,
		`status_source = "claude-hooks"`,
	} {
		if !strings.Contains(string(config), want) {
			t.Errorf("config does not contain %q:\n%s", want, config)
		}
	}
	for _, name := range []string{"gh", "demo-agent"} {
		path := filepath.Join(dir, "bin", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable", path)
		}
	}

	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for key, want := range map[string]string{
		"experimental_review_queue": "on",
		"triage_content":            "reviews",
		"default_tool":              "demo",
	} {
		if got, err := st.Setting(key); err != nil || got != want {
			t.Errorf("setting %s = %q, %v; want %q", key, got, err, want)
		}
	}

	asks, err := st.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	if len(asks) != 3 {
		t.Fatalf("asks = %d, want 3", len(asks))
	}
	if asks[0].State != store.ReviewPending || asks[0].SessionID != "" {
		t.Errorf("seeded ask should be waiting on a briefing: %+v", asks[0])
	}

	drafts, err := st.ReviewDrafts("example-org/storefront", 412)
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 2 {
		t.Fatalf("412 drafts = %d, want 2", len(drafts))
	}
	if drafts[0].Author != store.DraftByAgent || drafts[0].State != store.DraftProposed {
		t.Errorf("first draft = %+v, want an agent-proposed draft", drafts[0])
	}
	if drafts[1].Author != store.DraftByOperator || drafts[1].State != store.DraftKept {
		t.Errorf("second draft = %+v, want an operator-kept draft", drafts[1])
	}
	stale, err := st.ReviewDrafts("example-org/storefront", 421)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 || !strings.HasPrefix(stale[0].HeadSHA, "421-old") {
		t.Errorf("421 drafts = %+v, want one stale draft", stale)
	}
}

// The fake gh must answer the two calls the board makes while a review page
// is open, and the fake agent must be able to reach the same canned data.
func TestDemoAnswersTheBoardsGHCalls(t *testing.T) {
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte(demoGHWrapper("/bin/true")), 0o755); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(gh); err != nil || !strings.Contains(string(body), "demo gh") {
		t.Fatalf("gh wrapper = %q, %v", body, err)
	}
	if got := demoAgentWrapper("/bin/true"); !strings.Contains(got, "demo briefing") || !strings.Contains(got, "Worked for 1s") {
		t.Errorf("agent wrapper does not call the briefing or settle a turn:\n%s", got)
	}
}

func TestStagedDemoDoesNotCarryTheCompanyReviewDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := stageDemo(dir, "/bin/true", "socket"); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "review-github-pr") || strings.Contains(string(config), "durable-alpha") {
		t.Fatalf("demo config inherited a real review default:\n%s", config)
	}
	if !strings.Contains(string(config), "Brief me on {repo}#{number}") {
		t.Fatalf("demo config lost its own prompt:\n%s", config)
	}
}

func TestDemoRequestsAreOrderedOldestFirst(t *testing.T) {
	now := time.Now()
	requests := storeRequests(now)
	for i := 1; i < len(requests); i++ {
		if requests[i].TriggeredAt.After(requests[i-1].TriggeredAt) {
			t.Fatalf("requests are not oldest first: %+v", requests)
		}
	}
}
