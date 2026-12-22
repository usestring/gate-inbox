package piproposals

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

// TryHome is the home a try's calls are judged under. It need not exist,
// and must not be in a temporary directory, where the danger list lets
// deletions through, or under /home, which macOS mounts on demand, so each
// look at it waits on the automounter.
const TryHome = "/Users/example"

// TryOptions are a try's settings.
type TryOptions struct {
	// Calls are the blocked calls; nil is EverydayCalls.
	Calls []FixtureCall
	// Dir is the project the calls are made in; empty is the current
	// directory. It must exist, since the danger list resolves paths in it,
	// and should not be in a temporary directory. Its path is shown to the
	// model.
	Dir   string
	Model string
	// Threshold is how often each call is blocked; the trial's threshold.
	Threshold int
	// Cap bounds the model calls.
	Cap int
	// Parallel is how many model calls run at once.
	Parallel int
	Proposer Proposer
	Out      io.Writer
}

// TryResult is what a try found: each call's shape, and each shape's
// proposal.
type TryResult struct {
	Dir       string
	Shapes    map[string]string
	Proposals map[string]store.PiGateProposal
}

// Try runs the trial on calls, each blocked Threshold times in turn, as the
// hook would report them, against a throwaway store: it never reads or
// writes the board's state or config. It reports each proposal, what the
// gate's check made of it and what it cost.
func Try(o TryOptions) (TryResult, error) {
	res := TryResult{Shapes: map[string]string{}, Proposals: map[string]store.PiGateProposal{}}
	calls := o.Calls
	if calls == nil {
		calls = EverydayCalls()
	}
	model := cmpOr(strings.TrimSpace(o.Model), config.DefaultPiGateProposalModel)
	threshold := max(o.Threshold, 2)
	out := o.Out
	if out == nil {
		out = io.Discard
	}
	project, err := tryDir(o.Dir)
	if err != nil {
		return res, err
	}
	res.Dir = project
	dir, err := os.MkdirTemp("", "gate-inbox-pi-proposals-try-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "state.db")
	st, err := store.Open(path)
	if err != nil {
		return res, err
	}
	st.Close()
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(o.Parallel, 1))
	e := &Engine{
		ConfigDir: dir,
		Config: func() (config.PiGateProposals, error) {
			return config.PiGateProposals{Enabled: true, Threshold: threshold,
				Window: config.Duration{Duration: config.DefaultPiGateProposalWindow}, DailyCap: o.Cap, Model: model}, nil
		},
		Open:     func() (*store.Store, error) { return store.Open(path) },
		Proposer: o.Proposer,
		Home:     TryHome,
		Go: func(f func()) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				f()
			}()
		},
	}
	fmt.Fprintf(out, "Pi gate proposals try: %d blocked calls in %s, each blocked %d times, model %s, at most %d model calls\n\n",
		len(calls), project, threshold, model, o.Cap)
	start := time.Now()
	for range threshold {
		for _, c := range calls {
			if err := e.Record("try", c.Report(project)); err != nil {
				return res, fmt.Errorf("%s: %w", c.ID, err)
			}
		}
		wg.Wait()
	}
	st, err = store.Open(path)
	if err != nil {
		return res, err
	}
	defer st.Close()
	rows, err := st.PiGateProposals()
	if err != nil {
		return res, err
	}
	for _, p := range rows {
		res.Proposals[p.Shape] = p
	}
	var shapes []string
	byShape := map[string][]string{}
	for _, c := range calls {
		shape := shapeOf(c.Report(project), e.Home)
		res.Shapes[c.ID] = shape
		if !slices.Contains(shapes, shape) {
			shapes = append(shapes, shape)
		}
		byShape[shape] = append(byShape[shape], c.ID)
	}
	var usd float64
	var in, outTokens int64
	statuses := map[string]int{}
	for _, shape := range shapes {
		fmt.Fprintf(out, "%s\n  calls: %s\n", shape, strings.Join(byShape[shape], ", "))
		p, ok := res.Proposals[shape]
		if !ok {
			fmt.Fprintf(out, "  no proposal: the cap of %d model calls was reached\n\n", o.Cap)
			statuses["not asked"]++
			continue
		}
		statuses[p.Status]++
		usd, in, outTokens = usd+p.CostUSD, in+p.InputTokens, outTokens+p.OutputTokens
		fmt.Fprintf(out, "  proposal: %s\n", Summary(p))
		if p.Reason != "" {
			fmt.Fprintf(out, "  why: %s\n", p.Reason)
		}
		fmt.Fprintf(out, "  gate: %s: %s\n", p.Status, p.CheckNote)
		fmt.Fprintf(out, "  cost: %d in, %d out tokens, $%.6f (%s), %s\n\n", p.InputTokens, p.OutputTokens, p.CostUSD, p.CostSource, p.Duration.Round(100*time.Millisecond))
	}
	n := len(rows)
	fmt.Fprintf(out, "%d model calls in %s: $%.6f in all", n, time.Since(start).Round(time.Second), usd)
	if n > 0 {
		fmt.Fprintf(out, ", $%.6f and %d in / %d out tokens a call on average", usd/float64(n), in/int64(n), outTokens/int64(n))
	}
	fmt.Fprintln(out)
	var counts []string
	for _, s := range []string{store.PiProposalWaiting, store.PiProposalRefused, store.PiProposalFailed, "not asked"} {
		if statuses[s] > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", statuses[s], s))
		}
	}
	fmt.Fprintf(out, "%d shapes: %s\n", len(shapes), strings.Join(counts, ", "))
	return res, nil
}

// tryDir is dir, or the current directory, made absolute, once it is known
// to be a directory.
func tryDir(dir string) (string, error) {
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = wd
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory: the calls are judged in a real project", abs)
	}
	return abs, nil
}

// Summary is a proposal in one line: its kind and what it would change.
func Summary(p store.PiGateProposal) string {
	switch p.Kind {
	case "":
		return "none"
	case "keep_blocking":
		return "keep blocking"
	}
	s := strings.ReplaceAll(p.Kind, "_", " ") + " " + strings.Join(p.Rules, ", ")
	if p.Danger != "" {
		s += fmt.Sprintf(" (off the danger list: %s)", p.Danger)
	}
	if p.Hint != "" {
		s += fmt.Sprintf(" (hint: %q)", p.Hint)
	}
	return s
}
