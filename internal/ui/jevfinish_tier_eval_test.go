package ui

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/search"
)

// TestJevCloseoutTierEval scores the close-out questions against a labelled
// set of idle points, built outside the repository from the machine's own
// transcripts. Each case is a session at rest, labelled by what happened next:
// complete (the operator's nudge closed it with no further work), medium (a
// nudge got the agent to do more on its own), or leave (the operator was
// needed: a new instruction, an approval or a merge call). It calls the live
// classifier, so it runs only when asked:
//
//	JEV_TIER_EVAL=<cases.jsonl> JEV_TIER_OUT=<scores.jsonl> go test ./internal/ui -run TestJevCloseoutTierEval -v
//
// JEV_EVAL_CONFIG names the gate-inbox config directory that holds the key.
// Thresholds are chosen offline from the scores file, since they cost no calls.
func TestJevCloseoutTierEval(t *testing.T) {
	path := os.Getenv("JEV_TIER_EVAL")
	if path == "" {
		t.Skip("set JEV_TIER_EVAL to a cases file to run against the live classifier")
	}
	key := classifier.JEV.Key(os.Getenv("JEV_EVAL_CONFIG"))
	if key == "" {
		t.Skip("no TypeSafe key")
	}
	type tierCase struct {
		ID      int                  `json:"id"`
		Tier    string               `json:"tier"`
		Opening string               `json:"opening"`
		Msgs    []suggestMessage     `json:"msgs"`
		Report  *search.StatusReport `json:"report"`
	}
	type tierScore struct {
		ID        int                `json:"id"`
		Tier      string             `json:"tier"`
		Skipped   bool               `json:"skipped,omitempty"`
		OK        bool               `json:"ok"`
		Scores    map[string]float64 `json:"scores"`
		Predicted string             `json:"predicted,omitempty"`
		Millis    int64              `json:"ms"`
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []tierCase
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		var c tierCase
		if err := json.Unmarshal(scanner.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, c)
	}
	f.Close()

	jobs := make(chan tierCase)
	var mu sync.Mutex
	var scores []tierScore
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				msgs := make([]search.Message, 0, len(c.Msgs))
				for _, m := range c.Msgs {
					msgs = append(msgs, search.Message{Role: m.Role, Text: m.Text})
				}
				input := closeoutEvidence(c.Opening, msgs)
				score := tierScore{ID: c.ID, Tier: c.Tier}
				if input.InitialRequest == "" {
					score.Skipped = true
				} else {
					if c.Report != nil {
						report := *c.Report
						report.Note = boundedText(report.Note, jevFinishMessageChars)
						input.StatusReport = &report
					}
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					start := time.Now()
					score.Scores, score.OK = askJevNoul(ctx, classifier.JEV, jevHTTPClient, jevEndpoint, key, input, closeoutQuestions(input))
					verdict := jevFinishVerdict{Finished: score.Scores["finished"], NeedsUser: score.Scores["needs_user"]}
					score.Predicted = verdict.closeoutTier(input).String()
					score.Millis = time.Since(start).Milliseconds()
					cancel()
				}
				mu.Lock()
				scores = append(scores, score)
				mu.Unlock()
			}
		}()
	}
	for _, c := range cases {
		jobs <- c
	}
	close(jobs)
	wg.Wait()

	out := os.Getenv("JEV_TIER_OUT")
	if out == "" {
		out = filepath.Join(filepath.Dir(path), "tier-scores.jsonl")
	}
	jevEvalWriteJSONL(t, out, scores)
	t.Logf("wrote %d scores to %s", len(scores), out)
}
