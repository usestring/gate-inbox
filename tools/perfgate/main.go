// Command perfgate reads the summary.json files the perf gate
// (app.TestPerfGateE2E) writes and reduces them: one build's runs to their
// medians and spread, or a base build's runs against a head build's to a
// verdict per metric. scripts/perf-gate.sh runs the gate and then this.
//
//	perfgate summarize DIR...
//	perfgate compare -base DIR -head DIR
//
// A DIR holds the runs of one build, one summary.json in each of its
// subdirectories (DIR/run-1/summary.json, ...).
//
// A single run says little on a shared machine, where another process can
// cost a run several points of CPU. So each metric is reported as the median
// of its runs with their range, and compare calls a metric worse only when
// the head's median moved further than the runs' own spread and every head
// run is worse than every base run. Lower is better for every metric here.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// headline is what the gate judges, in the order the report lists it. The
// rest of a summary's numbers are carried along for reading.
var headline = []string{
	"poll_passes_per_s",
	"tmux_exec_per_s",
	"board_list_per_s",
	"board_cpu_pct",
	"heap_inuse_bytes",
	"allocs_per_s",
	"rss_bytes",
}

// secondary are reported with a verdict but do not fail a compare.
// poll_back_to_back_pct is here, not in headline: a healthy board's share is
// a few percent or zero, where one extra event-driven pass is a large
// relative change. The test's budget is what judges it.
var secondary = []string{
	"poll_back_to_back_pct",
	"children_cpu_pct",
	"tmux_server_cpu_pct",
	"adopt_server_cpu_pct",
	"tmux_control_per_s",
	"tmux_direct_per_s",
	"alloc_bytes_per_s",
	"gc_per_s",
	"poll_pass_p50_ms",
	"board_list_p50_ms",
	"rss_peak_bytes",
	"read_mb_per_s",
	"goroutines",
}

// minNoisePct is the smallest band a metric is given. Three runs that happen
// to agree closely say little about the fourth; without a floor a 1% wobble
// between two quiet runs would count as a regression.
const minNoisePct = 5.0

// run is one summary.json, kept loose so that a metric added to the gate
// later reads as absent from older summaries rather than failing them.
type run struct {
	path    string
	metrics map[string]float64
	verbs   map[string]float64
	errors  []string
	typed   *bool
}

func main() {
	if err := cli(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "perfgate:", err)
		os.Exit(exitCode(err))
	}
}

// errRegressed is a compare that worked and found the head worse.
type errRegressed struct{ metrics []string }

func (e errRegressed) Error() string {
	return fmt.Sprintf("head is worse than base beyond noise on %v", e.metrics)
}

func exitCode(err error) int {
	if _, ok := err.(errRegressed); ok {
		return 1
	}
	return 2
}

func cli(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: perfgate summarize DIR... | perfgate compare -base DIR -head DIR")
	}
	switch args[0] {
	case "summarize":
		if len(args) < 2 {
			return fmt.Errorf("summarize: name at least one directory of runs")
		}
		report := map[string]any{}
		for _, dir := range args[1:] {
			runs, err := loadRuns(dir)
			if err != nil {
				return err
			}
			report[dir] = summarize(runs)
		}
		return writeJSON(out, report)
	case "compare":
		fs := flag.NewFlagSet("compare", flag.ContinueOnError)
		base := fs.String("base", "", "directory of the base build's runs")
		head := fs.String("head", "", "directory of the head build's runs")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *base == "" || *head == "" {
			return fmt.Errorf("compare: -base and -head are both required")
		}
		baseRuns, err := loadRuns(*base)
		if err != nil {
			return err
		}
		headRuns, err := loadRuns(*head)
		if err != nil {
			return err
		}
		report := compare(baseRuns, headRuns)
		if err := writeJSON(out, report); err != nil {
			return err
		}
		if len(report.Regressions) > 0 {
			return errRegressed{report.Regressions}
		}
		return nil
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// loadRuns reads every DIR/*/summary.json, and DIR/summary.json when DIR is
// itself one run.
func loadRuns(dir string) ([]run, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*", "summary.json"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.json")); err == nil {
		paths = append(paths, filepath.Join(dir, "summary.json"))
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: no summary.json in it or its subdirectories", dir)
	}
	var runs []run
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		r := run{path: path, metrics: map[string]float64{}, verbs: map[string]float64{}}
		for key, value := range doc {
			if n, ok := value.(float64); ok {
				r.metrics[key] = n
			}
		}
		if verbs, ok := doc["tmux_exec_by_verb"].(map[string]any); ok {
			for verb, value := range verbs {
				if n, ok := value.(float64); ok {
					r.verbs[verb] = n
				}
			}
		}
		if behaviour, ok := doc["behaviour"].(map[string]any); ok {
			if errs, ok := behaviour["errors"].([]any); ok {
				for _, e := range errs {
					r.errors = append(r.errors, fmt.Sprint(e))
				}
			}
			if typed, ok := behaviour["type_ahead_delivered"].(bool); ok {
				r.typed = &typed
			}
		}
		runs = append(runs, r)
	}
	return runs, nil
}

// stat is one metric over one build's runs.
type stat struct {
	Median float64   `json:"median"`
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Runs   []float64 `json:"runs"`
	// SpreadPct is half the range, as a percentage of the median: the
	// run-to-run noise this build showed on this metric.
	SpreadPct float64 `json:"spread_pct"`
}

func statOf(values []float64) (stat, bool) {
	if len(values) == 0 {
		return stat{}, false
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	s := stat{Min: sorted[0], Max: sorted[len(sorted)-1], Runs: values}
	if n := len(sorted); n%2 == 1 {
		s.Median = sorted[n/2]
	} else {
		s.Median = (sorted[n/2-1] + sorted[n/2]) / 2
	}
	if s.Median != 0 {
		s.SpreadPct = round(100 * (s.Max - s.Min) / 2 / math.Abs(s.Median))
	}
	return s, true
}

func values(runs []run, metric string) []float64 {
	var out []float64
	for _, r := range runs {
		if v, ok := r.metrics[metric]; ok {
			out = append(out, v)
		}
	}
	return out
}

// buildSummary is one build's runs reduced.
type buildSummary struct {
	Runs            int                 `json:"runs"`
	Metrics         map[string]stat     `json:"metrics"`
	ExecByVerb      map[string]float64  `json:"tmux_exec_by_verb_median"`
	BehaviourErrors map[string][]string `json:"behaviour_errors,omitempty"`
	TypeAhead       []bool              `json:"type_ahead_delivered"`
}

func summarize(runs []run) buildSummary {
	s := buildSummary{Runs: len(runs), Metrics: map[string]stat{}, ExecByVerb: map[string]float64{}}
	for _, metric := range append(append([]string{}, headline...), secondary...) {
		if st, ok := statOf(values(runs, metric)); ok {
			s.Metrics[metric] = st
		}
	}
	verbs := map[string][]float64{}
	for _, r := range runs {
		for verb, v := range r.verbs {
			verbs[verb] = append(verbs[verb], v)
		}
	}
	for verb, vs := range verbs {
		st, _ := statOf(vs)
		s.ExecByVerb[verb] = round(st.Median)
	}
	for _, r := range runs {
		if len(r.errors) > 0 {
			if s.BehaviourErrors == nil {
				s.BehaviourErrors = map[string][]string{}
			}
			s.BehaviourErrors[r.path] = r.errors
		}
		if r.typed != nil {
			s.TypeAhead = append(s.TypeAhead, *r.typed)
		}
	}
	return s
}

// verdict is one metric, base against head.
type verdict struct {
	Base     float64 `json:"base_median"`
	Head     float64 `json:"head_median"`
	DeltaPct float64 `json:"delta_pct"`
	NoisePct float64 `json:"noise_band_pct"`
	// Verdict is worse, better or same.
	Verdict  string `json:"verdict"`
	Headline bool   `json:"headline"`
}

type comparison struct {
	Base        buildSummary       `json:"base"`
	Head        buildSummary       `json:"head"`
	Metrics     map[string]verdict `json:"metrics"`
	Order       []string           `json:"order"`
	Regressions []string           `json:"regressions"`
	Improved    []string           `json:"improved"`
	// BehaviourChanged is set when one build's runs reported behaviour
	// errors and the other's did not: worth reading whatever the numbers.
	BehaviourChanged bool `json:"behaviour_changed"`
}

func compare(base, head []run) comparison {
	c := comparison{
		Base: summarize(base), Head: summarize(head), Metrics: map[string]verdict{},
		Regressions: []string{}, Improved: []string{},
	}
	isHeadline := map[string]bool{}
	for _, m := range headline {
		isHeadline[m] = true
	}
	for _, metric := range append(append([]string{}, headline...), secondary...) {
		b, okB := c.Base.Metrics[metric]
		h, okH := c.Head.Metrics[metric]
		if !okB || !okH {
			continue
		}
		v := judge(b, h)
		v.Headline = isHeadline[metric]
		c.Metrics[metric] = v
		c.Order = append(c.Order, metric)
		switch {
		case v.Verdict == "worse" && v.Headline:
			c.Regressions = append(c.Regressions, metric)
		case v.Verdict == "better" && v.Headline:
			c.Improved = append(c.Improved, metric)
		}
	}
	c.BehaviourChanged = (len(c.Base.BehaviourErrors) == 0) != (len(c.Head.BehaviourErrors) == 0)
	return c
}

// judge calls head worse than base only when its median moved by more than
// the noise band and the two sets of runs do not overlap at all, and better
// on the mirror of both. The band is the larger of the two builds' spreads,
// and never under minNoisePct.
func judge(base, head stat) verdict {
	v := verdict{Base: round(base.Median), Head: round(head.Median)}
	v.NoisePct = math.Max(minNoisePct, math.Max(base.SpreadPct, head.SpreadPct))
	switch {
	case base.Median != 0:
		v.DeltaPct = round(100 * (head.Median - base.Median) / math.Abs(base.Median))
	case head.Median != 0:
		v.DeltaPct = math.Inf(1)
	}
	v.Verdict = "same"
	switch {
	case v.DeltaPct > v.NoisePct && head.Min > base.Max:
		v.Verdict = "worse"
	case v.DeltaPct < -v.NoisePct && head.Max < base.Min:
		v.Verdict = "better"
	}
	if math.IsInf(v.DeltaPct, 0) {
		// JSON has no infinity; a metric that rose from exactly zero is
		// reported as a 100% rise and judged by the overlap alone.
		v.DeltaPct = 100
	}
	return v
}

func round(f float64) float64 {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return f
	}
	return math.Round(f*100) / 100
}
