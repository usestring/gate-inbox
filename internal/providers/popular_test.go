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

// The ranking keeps the endpoint's order, drops a model the provider does
// not list and one it repeats, and an effort the CLI has no level for.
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
	if got := strings.Join(ids, ","); got != "glm-5/,claude-sonnet-5-5/" {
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

// The default's precedence: the tool block, then the most used model, then
// the cold-start fallback (claude only), and nothing for the rest.
func TestDefaultForPrecedence(t *testing.T) {
	cfg := rankingConfig(t, "https://models.example.com")
	ranking := Ranking{Data: []Ranked{{ID: "claude-sonnet-5-5", Effort: "high"}, {ID: "glm-5"}}}
	claude := cfg.Tools["claude"]
	cases := []struct {
		label    string
		tool     config.Tool
		toolName string
		target   string
		ranking  Ranking
		want     Default
	}{
		{"popular", claude, "claude", "my-proxy", ranking, Default{"claude-sonnet-5-5", "popular", "high", "popular"}},
		{"config beats popular", withDefaults(claude, "glm-5", ""), "claude", "my-proxy", ranking, Default{"glm-5", "config", "", ""}},
		{"config effort beats popular", withDefaults(claude, "", "low"), "claude", "my-proxy", ranking, Default{"claude-sonnet-5-5", "popular", "low", "config"}},
		{"no ranking: claude's fallback", claude, "claude", "my-proxy", Ranking{}, Default{"claude-opus-5-5", "fallback", "medium", "fallback"}},
		{"own login: claude's fallback", claude, "claude", "", Ranking{}, Default{"claude-opus-5-5", "fallback", "medium", "fallback"}},
		{"own login keeps a config alias", withDefaults(claude, "opus", "max"), "claude", "", Ranking{}, Default{"opus", "config", "max", "config"}},
		{"codex has no fallback", cfg.Tools["codex"], "codex", "", Ranking{}, Default{}},
		{"an effort codex lacks is dropped", withDefaults(cfg.Tools["codex"], "", "max"), "codex", "", Ranking{}, Default{}},
		{"opencode takes no effort", withDefaults(cfg.Tools["opencode"], "", "high"), "opencode", "my-proxy", ranking, Default{"claude-sonnet-5-5", "popular", "", ""}},
		{"pi's level", withDefaults(cfg.Tools["pi"], "", "minimal"), "pi", "my-proxy", Ranking{}, Default{"", "", "minimal", "config"}},
	}
	for _, tc := range cases {
		if got := DefaultFor(cfg, tc.toolName, tc.tool, tc.target, tc.ranking); got != tc.want {
			t.Errorf("%s: DefaultFor = %+v, want %+v", tc.label, got, tc.want)
		}
	}
}

// A default the target does not serve is passed over, so it can never be
// what stops a launch: a config model the provider does not list falls to
// the ranking, and pi's own login takes no Claude fallback.
func TestADefaultTheTargetDoesNotServeIsPassedOver(t *testing.T) {
	cfg := rankingConfig(t, "https://models.example.com")
	ranking := Ranking{Data: []Ranked{{ID: "glm-5"}}}
	if got := DefaultFor(cfg, "claude", withDefaults(cfg.Tools["claude"], "unlisted-model", ""), "my-proxy", ranking); got.Model != "glm-5" || got.ModelSource != "popular" {
		t.Errorf("an unlisted config model = %+v", got)
	}
	if got := DefaultFor(cfg, "claude", withDefaults(cfg.Tools["claude"], "unlisted-model", ""), "my-proxy", Ranking{}); got.Model != "claude-opus-5-5" {
		t.Errorf("an unlisted config model with no ranking = %+v", got)
	}
	cfg.Providers["glm-only"] = config.Provider{Wire: "anthropic", BaseURL: "https://glm.example.com", Models: []string{"glm-5"}}
	if got := DefaultFor(cfg, "claude", cfg.Tools["claude"], "glm-only", Ranking{}); got.Model != "" {
		t.Errorf("the fallback on a provider that does not list it = %+v", got)
	}
	if got := DefaultFor(cfg, "claude", cfg.Tools["claude"], "proxy", Ranking{}); got.Model != "claude-opus-5-5" {
		t.Errorf("the fallback on a provider that lists it = %+v", got)
	}
	for _, name := range []string{"pi", "omp", "opencode"} {
		if got := DefaultFor(cfg, name, cfg.Tools[name], "", ranking); got.Model != "" {
			t.Errorf("%s on its own login took %+v", name, got)
		}
	}
	// And whatever the default, the launch it makes goes through.
	for _, model := range []string{"glm-5", "claude-opus-5-5"} {
		if _, _, err := ForLaunch(cfg, "claude", cfg.Tools["claude"], "", model, "", extension.ProviderRequest{}, nil); err != nil {
			t.Errorf("a default launch of %s: %v", model, err)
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
