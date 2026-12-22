package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// writeRuns writes one summary.json per value under dir/run-N, with metric
// set to each value in turn and every other headline metric held at 10.
func writeRuns(t *testing.T, dir, metric string, vals ...float64) {
	t.Helper()
	for i, v := range vals {
		doc := map[string]any{}
		for _, m := range headline {
			doc[m] = 10.0
		}
		doc[metric] = v
		doc["tmux_exec_by_verb"] = map[string]any{"capture-pane": v}
		doc["behaviour"] = map[string]any{"errors": []any{}, "type_ahead_delivered": false}
		raw, _ := json.Marshal(doc)
		run := filepath.Join(dir, fmt.Sprintf("run-%d", i+1))
		if err := os.MkdirAll(run, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(run, "summary.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runCompare(t *testing.T, base, head string) (comparison, error) {
	t.Helper()
	var out bytes.Buffer
	err := cli([]string{"compare", "-base", base, "-head", head}, &out)
	var c comparison
	if jerr := json.Unmarshal(out.Bytes(), &c); jerr != nil {
		t.Fatalf("compare printed no report: %v\n%s", jerr, out.String())
	}
	return c, err
}

// The Nov 30 livelock, as the gate saw it: a pass rate two orders of
// magnitude up is a regression whatever the noise.
func TestALivelockIsARegression(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeRuns(t, base, "poll_passes_per_s", 0.49, 0.51, 0.50)
	writeRuns(t, head, "poll_passes_per_s", 44.9, 45.7, 48.0)
	c, err := runCompare(t, base, head)
	if _, ok := err.(errRegressed); !ok {
		t.Fatalf("compare = %v, want a regression", err)
	}
	if v := c.Metrics["poll_passes_per_s"]; v.Verdict != "worse" || v.Base != 0.5 || v.Head != 45.7 {
		t.Fatalf("verdict = %+v", v)
	}
	if len(c.Regressions) != 1 || c.Regressions[0] != "poll_passes_per_s" {
		t.Fatalf("regressions = %v", c.Regressions)
	}
}

// And the fix, read the other way round, is an improvement and passes.
func TestAFixIsAnImprovement(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeRuns(t, base, "board_cpu_pct", 115.7, 114.9, 122.1)
	writeRuns(t, head, "board_cpu_pct", 5.1, 5.0, 5.4)
	c, err := runCompare(t, base, head)
	if err != nil {
		t.Fatalf("compare = %v", err)
	}
	if v := c.Metrics["board_cpu_pct"]; v.Verdict != "better" {
		t.Fatalf("verdict = %+v", v)
	}
	if len(c.Improved) != 1 {
		t.Fatalf("improved = %v", c.Improved)
	}
}

// Runs that overlap are noise, however far the medians drift: one slow run
// on a shared box must not fail a change.
func TestOverlappingRunsAreTheSame(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeRuns(t, base, "board_cpu_pct", 5.0, 5.2, 9.0)
	writeRuns(t, head, "board_cpu_pct", 6.0, 8.5, 9.5)
	c, err := runCompare(t, base, head)
	if err != nil {
		t.Fatalf("compare = %v", err)
	}
	if v := c.Metrics["board_cpu_pct"]; v.Verdict != "same" {
		t.Fatalf("verdict = %+v, want same", v)
	}
}

// A shift smaller than the noise floor is the same even when the runs do
// not overlap: three tight runs say little about a fourth.
func TestAShiftUnderTheFloorIsTheSame(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeRuns(t, base, "rss_bytes", 100, 100, 100)
	writeRuns(t, head, "rss_bytes", 103, 103, 103)
	c, err := runCompare(t, base, head)
	if err != nil {
		t.Fatalf("compare = %v", err)
	}
	if v := c.Metrics["rss_bytes"]; v.Verdict != "same" || v.NoisePct != minNoisePct {
		t.Fatalf("verdict = %+v", v)
	}
}

// A secondary metric gets a verdict but does not fail the compare.
func TestASecondaryMetricDoesNotFail(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	writeRuns(t, base, "gc_per_s", 1, 1, 1)
	writeRuns(t, head, "gc_per_s", 3, 3, 3)
	// gc_per_s is not among the headline metrics writeRuns fills, so the
	// value it is given lands only on that metric.
	c, err := runCompare(t, base, head)
	if err != nil {
		t.Fatalf("compare = %v", err)
	}
	if v := c.Metrics["gc_per_s"]; v.Verdict != "worse" || v.Headline {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestSummarizeReportsMedianAndSpread(t *testing.T) {
	dir := t.TempDir()
	writeRuns(t, dir, "tmux_exec_per_s", 30, 34, 32)
	var out bytes.Buffer
	if err := cli([]string{"summarize", dir}, &out); err != nil {
		t.Fatal(err)
	}
	var report map[string]buildSummary
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	s := report[dir].Metrics["tmux_exec_per_s"]
	if s.Median != 32 || s.Min != 30 || s.Max != 34 || s.SpreadPct != 6.25 {
		t.Fatalf("stat = %+v", s)
	}
	if report[dir].ExecByVerb["capture-pane"] != 32 {
		t.Fatalf("by verb = %v", report[dir].ExecByVerb)
	}
}

func TestADirectoryWithNoRunsIsAnError(t *testing.T) {
	var out bytes.Buffer
	if err := cli([]string{"summarize", t.TempDir()}, &out); err == nil {
		t.Fatal("summarize of an empty directory succeeded")
	}
}
