package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Ranking is a provider's models for one CLI, most used first, as its
// endpoint serves them at GET <base_url>/v1/models/popular?harness=<cli>.
type Ranking struct {
	// Window is the span the counts cover ("7d"), and Source whose use they
	// count ("tenant", "global", or "none" for no data yet).
	Window string   `json:"window"`
	Source string   `json:"source"`
	Data   []Ranked `json:"data"`
}

// Ranked is one model in a Ranking: its id, the reasoning effort most of
// its sessions on that CLI ran at ("" where the CLI sends none; the board
// reads it nowhere yet), and its share of the window's use.
type Ranked struct {
	ID     string  `json:"id"`
	Effort string  `json:"effort"`
	Share  float64 `json:"share"`
}

// popularTimeout bounds one ranking request, key included. The form asks
// in the background and never waits on it, so this only bounds how long a
// down endpoint keeps a goroutine; a ranking that misses it is no ranking.
var popularTimeout = 800 * time.Millisecond

// popularTTL is how long a ranking, or the lack of one, is reused for a
// provider and CLI. Use shifts over days, so a few minutes costs nothing,
// and caching a failure keeps a down endpoint from being asked on every
// keystroke that moves the card's target.
var popularTTL = 5 * time.Minute

type rankingKey struct{ provider, harness string }

type cachedRanking struct {
	ranking Ranking
	at      time.Time
}

var (
	rankingsMu sync.Mutex
	rankings   = map[rankingKey]cachedRanking{}
)

// RanksModels reports whether provider name asks its endpoint for a
// ranking at all (popular_models).
func RanksModels(cfg config.Config, name string) bool {
	p, ok := cfg.Providers[name]
	return ok && p.PopularModels
}

// CachedRanking is the ranking last fetched for name on harness while it is
// fresh, and false when there is none to use without asking.
func CachedRanking(name, harness string) (Ranking, bool) {
	rankingsMu.Lock()
	defer rankingsMu.Unlock()
	cached, ok := rankings[rankingKey{name, harness}]
	if !ok || time.Since(cached.at) > popularTTL {
		return Ranking{}, false
	}
	return cached.ranking, true
}

// FetchRanking asks provider name's endpoint for its ranking on harness and
// caches the answer. Any failure (no endpoint, an error, a timeout, a body
// it cannot read) is cached as an empty ranking, which the form reads as
// "no popularity" and keeps the list's own order; the error is returned
// for logging. The ranking keeps only models the provider lists, in the
// endpoint's order.
func FetchRanking(ctx context.Context, cfg config.Config, name, harness string) (Ranking, error) {
	ranking, err := fetchRanking(ctx, cfg, name, harness)
	if err != nil {
		ranking = Ranking{}
	}
	rankingsMu.Lock()
	rankings[rankingKey{name, harness}] = cachedRanking{ranking: ranking, at: time.Now()}
	rankingsMu.Unlock()
	return ranking, err
}

// ForgetRankings empties the cache, for tests.
func ForgetRankings() {
	rankingsMu.Lock()
	clear(rankings)
	rankingsMu.Unlock()
}

func fetchRanking(ctx context.Context, cfg config.Config, name, harness string) (Ranking, error) {
	p, ok := cfg.Providers[name]
	if !ok || !p.PopularModels {
		return Ranking{}, fmt.Errorf("provider %q does not rank its models", name)
	}
	ctx, cancel := context.WithTimeout(ctx, popularTimeout)
	defer cancel()
	// The key can come from a command, which may take far longer than the
	// request is allowed: it is read where the timeout can walk away from it.
	keyed := make(chan struct {
		key string
		err error
	}, 1)
	go func() {
		key, err := Key(name, p, false)
		keyed <- struct {
			key string
			err error
		}{key, err}
	}()
	var key string
	select {
	case <-ctx.Done():
		return Ranking{}, ctx.Err()
	case got := <-keyed:
		if got.err != nil {
			return Ranking{}, got.err
		}
		key = got.key
	}
	endpoint := strings.TrimRight(p.BaseURL, "/") + "/v1/models/popular?harness=" + url.QueryEscape(harness)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Ranking{}, err
	}
	for header, value := range p.Headers {
		req.Header.Set(header, value)
	}
	if key != "" {
		// Both spellings, as the CLIs on the profile's wire send one or the
		// other and the endpoint is the one they talk to.
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Api-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Ranking{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Ranking{}, fmt.Errorf("provider %q: %s answered %s", name, "/v1/models/popular", resp.Status)
	}
	var ranking Ranking
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ranking); err != nil {
		return Ranking{}, fmt.Errorf("provider %q: reading its ranking: %w", name, err)
	}
	kept := ranking.Data[:0]
	for _, ranked := range ranking.Data {
		ranked.ID = strings.TrimSpace(ranked.ID)
		if ranked.ID == "" || (len(p.Models) > 0 && !slices.Contains(p.Models, ranked.ID)) ||
			slices.ContainsFunc(kept, func(k Ranked) bool { return k.ID == ranked.ID }) {
			continue
		}
		kept = append(kept, ranked)
	}
	ranking.Data = kept
	return ranking, nil
}

// effortLevels are the reasoning levels each CLI takes, in the order the
// form steps through them; a CLI not here takes none the board can set.
// opencode is missing on purpose: its effort is a per-model variant
// ("provider/model#high"), named by each model's own config, not a level.
var effortLevels = map[string][]string{
	HarnessClaude: {"low", "medium", "high", "xhigh", "max"},
	HarnessCodex:  {"minimal", "low", "medium", "high", "xhigh"},
	HarnessPi:     {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	HarnessOmp:    {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
}

// EffortLevels are the reasoning levels harness takes, nil when the board
// cannot set one on it.
func EffortLevels(harness string) []string { return effortLevels[harness] }

// WithEffort puts a reasoning level on a harness's command line. A level
// the harness does not take, or none, leaves the command as it was, so an
// effort can never stop a launch.
func WithEffort(harness, command, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" || !slices.Contains(EffortLevels(harness), effort) {
		return command
	}
	switch harness {
	case HarnessClaude:
		return command + " --effort " + tmux.ShellQuote(effort)
	case HarnessCodex:
		return command + " -c " + tmux.ShellQuote(`model_reasoning_effort="`+effort+`"`)
	case HarnessPi, HarnessOmp:
		return command + " --thinking " + tmux.ShellQuote(effort)
	}
	return command
}

// Default is what the new-session form preselects for a CLI: the tool
// block's default_model and default_effort, as far as the session's target
// can take them. An empty Model or Effort leaves that to the CLI. The
// ranking orders the model row's choices (formModelOptions) but never picks
// one: the preselection is the operator's to set.
type Default struct {
	Model, Effort string
}

// DefaultFor is the form's default for toolName on target (a provider's
// name, or "" for the CLI's own login). A default_model the target does
// not serve is dropped, so it can never be what stops a launch: on a
// provider that lists models it must be one of them. On the own login it
// is the operator's word, aliases included, and kept as written. A
// default_effort the CLI has no level for is dropped.
func DefaultFor(cfg config.Config, toolName string, tool config.Tool, target string) Default {
	harness, _ := Harness(toolName, tool)
	var d Default
	if model := strings.TrimSpace(tool.DefaultModel); model != "" {
		models := cfg.Providers[target].Models
		if target == "" || len(models) == 0 || slices.Contains(models, model) {
			d.Model = model
		}
	}
	if effort := strings.TrimSpace(tool.DefaultEffort); slices.Contains(EffortLevels(harness), effort) {
		d.Effort = effort
	}
	return d
}
