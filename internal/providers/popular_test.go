package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
)

// rankingServer is an endpoint serving body at /v1/models/popular, counting
// the requests it gets and recording the last one.
func rankingServer(t *testing.T, body string, delay time.Duration) (*httptest.Server, *atomic.Int32, *http.Request) {
	t.Helper()
	var hits atomic.Int32
	last := &http.Request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		*last = *r.Clone(context.Background())
		if r.URL.Path != "/v1/models/popular" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(delay)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(ForgetRankings)
	return srv, &hits, last
}

func rankingConfig(t *testing.T, baseURL string) config.Config {
	t.Helper()
	t.Setenv("RANK_TEST_KEY", "k-1")
	cfg := testConfig(t)
	cfg.Providers["my-proxy"] = config.Provider{Wire: "anthropic", BaseURL: baseURL, KeyEnv: "RANK_TEST_KEY", PopularModels: true,
		Models: []string{"claude-opus-5-5", "claude-sonnet-5-5", "glm-5"}, Headers: map[string]string{"X-Team": "core"}}
	return cfg
}

// The ranking keeps the endpoint's order, and drops a model the provider
// does not list and one it repeats.
func TestFetchRankingKeepsTheOrderOfListedModels(t *testing.T) {
	srv, _, last := rankingServer(t, `{"window":"7d","source":"tenant","data":[
		{"id":"glm-5","effort":null,"share":0.5},
		{"id":"not-listed","effort":"high","share":0.3},
		{"id":"claude-sonnet-5-5","effort":"turbo","share":0.1},
		{"id":"glm-5","effort":"low","share":0.1}]}`, 0)
	cfg := rankingConfig(t, srv.URL)
	ranking, err := FetchRanking(context.Background(), cfg, "my-proxy", HarnessClaude)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range ranking.Data {
		ids = append(ids, r.ID+"/"+r.Effort)
	}
	if got := strings.Join(ids, ","); got != "glm-5/,claude-sonnet-5-5/turbo" {
		t.Fatalf("ranking = %s", got)
	}
	if ranking.Source != "tenant" || ranking.Window != "7d" {
		t.Errorf("source %q window %q", ranking.Source, ranking.Window)
	}
	if last.URL.Query().Get("harness") != "claude" || last.Header.Get("Authorization") != "Bearer k-1" || last.Header.Get("X-Team") != "core" {
		t.Errorf("request = %s, headers %v", last.URL, last.Header)
	}
}

// A slow, failing or absent endpoint is no ranking, cached so the card's
// next move does not ask again, and the fetch never runs past its budget.
func TestARankingThatCannotBeHadIsEmptyAndCached(t *testing.T) {
	defer func(d time.Duration) { popularTimeout = d }(popularTimeout)
	popularTimeout = 100 * time.Millisecond
	slow, slowHits, _ := rankingServer(t, `{"data":[{"id":"glm-5"}]}`, time.Second)
	cfg := rankingConfig(t, slow.URL)
	started := time.Now()
	ranking, err := FetchRanking(context.Background(), cfg, "my-proxy", HarnessClaude)
	if err == nil || len(ranking.Data) != 0 {
		t.Fatalf("a slow endpoint gave %v, %v", ranking, err)
	}
	if took := time.Since(started); took > 500*time.Millisecond {
		t.Fatalf("the fetch waited %s on a slow endpoint", took)
	}
	if cached, ok := CachedRanking("my-proxy", HarnessClaude); !ok || len(cached.Data) != 0 {
		t.Fatalf("the failure was not cached: %v %v", cached, ok)
	}
	if slowHits.Load() != 1 {
		t.Errorf("hits = %d", slowHits.Load())
	}

	for label, body := range map[string]string{"not json": "nope", "no data": `{"source":"none","data":[]}`} {
		srv, _, _ := rankingServer(t, body, 0)
		cfg := rankingConfig(t, srv.URL)
		ForgetRankings()
		if ranking, _ := FetchRanking(context.Background(), cfg, "my-proxy", HarnessClaude); len(ranking.Data) != 0 {
			t.Errorf("%s: ranking %v", label, ranking)
		}
	}
	missing := httptest.NewServer(http.NotFoundHandler())
	defer missing.Close()
	ForgetRankings()
	if _, err := FetchRanking(context.Background(), rankingConfig(t, missing.URL), "my-proxy", HarnessClaude); err == nil {
		t.Error("a 404 read as a ranking")
	}
	cfg.Providers["plain"] = config.Provider{Wire: "anthropic", BaseURL: slow.URL}
	if RanksModels(cfg, "plain") || !RanksModels(cfg, "my-proxy") {
		t.Error("RanksModels ignores popular_models")
	}
}

// The form's default is the tool block's alone: no ranking or fallback
// picks a model, an effort the CLI lacks is dropped, and a model the
// target does not serve is dropped so it can never stop a launch.
func TestDefaultForIsTheToolBlocksOwn(t *testing.T) {
	cfg := rankingConfig(t, "https://models.example.com")
	claude := cfg.Tools["claude"]
	cfg.Providers["open-proxy"] = config.Provider{Wire: "anthropic", BaseURL: "https://open.example.com"}
	cases := []struct {
		label    string
		toolName string
		tool     config.Tool
		target   string
		want     Default
	}{
		{"nothing configured", "claude", claude, "my-proxy", Default{}},
		{"nothing configured, own login", "claude", claude, "", Default{}},
		{"a listed model and a level", "claude", withDefaults(claude, "glm-5", "high"), "my-proxy", Default{"glm-5", "high"}},
		{"an unlisted model is dropped", "claude", withDefaults(claude, "unlisted-model", "high"), "my-proxy", Default{"", "high"}},
		{"a provider listing none takes it", "claude", withDefaults(claude, "unlisted-model", ""), "open-proxy", Default{"unlisted-model", ""}},
		{"the own login keeps an alias", "claude", withDefaults(claude, "opus", "max"), "", Default{"opus", "max"}},
		{"an effort codex lacks is dropped", "codex", withDefaults(cfg.Tools["codex"], "", "max"), "", Default{}},
		{"opencode takes no effort", "opencode", withDefaults(cfg.Tools["opencode"], "glm-5", "high"), "my-proxy", Default{"glm-5", ""}},
		{"pi's level", "pi", withDefaults(cfg.Tools["pi"], "", "minimal"), "my-proxy", Default{"", "minimal"}},
	}
	for _, tc := range cases {
		if got := DefaultFor(cfg, tc.toolName, tc.tool, tc.target); got != tc.want {
			t.Errorf("%s: DefaultFor = %+v, want %+v", tc.label, got, tc.want)
		}
	}
	// Whatever the default, the launch it makes goes through.
	for _, target := range []string{"", "my-proxy"} {
		d := DefaultFor(cfg, "claude", withDefaults(claude, "unlisted-model", ""), target)
		if _, _, err := ForLaunch(cfg, "claude", claude, target, d.Model, "", extension.ProviderRequest{}, nil); err != nil {
			t.Errorf("a default launch on %q: %v", target, err)
		}
	}
}

func TestWithEffortSpellsEachCLIsLevel(t *testing.T) {
	cases := map[string]string{
		HarnessClaude:   "claude --effort 'medium'",
		HarnessCodex:    `codex -c 'model_reasoning_effort="medium"'`,
		HarnessPi:       "pi --thinking 'medium'",
		HarnessOmp:      "omp --thinking 'medium'",
		HarnessOpencode: "opencode",
	}
	for harness, want := range cases {
		command := strings.SplitN(want, " ", 2)[0]
		if got := WithEffort(harness, command, "medium"); got != want {
			t.Errorf("%s: %q, want %q", harness, got, want)
		}
	}
	if got := WithEffort(HarnessCodex, "codex", "max"); got != "codex" {
		t.Errorf("a level codex lacks: %q", got)
	}
}

func withDefaults(tool config.Tool, model, effort string) config.Tool {
	tool.DefaultModel, tool.DefaultEffort = model, effort
	return tool
}
