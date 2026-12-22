package app

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/piproposals"
)

const piProposalsUsage = "usage: gate-inbox pi-proposals try [--model M] [--threshold N] [--cap N] [--parallel N] [--dir DIR] [--calls FILE]\n" +
	"       gate-inbox pi-proposals export [--settle D] [--out FILE]"

// runPiProposals dispatches the pi-proposals verbs. There is no approve: the
// board makes its proposals itself once the trial is on, and approving one
// is the board's to do, in Settings, so an agent cannot approve its own.
func runPiProposals(w io.Writer, args []string, configDir string) error {
	if len(args) == 0 {
		return errors.New(piProposalsUsage)
	}
	switch args[0] {
	case "try":
		return runPiProposalsTry(w, args[1:], configDir, classifier.OpenRouter.Key(configDir))
	case "export":
		return runPiProposalsExport(w, os.Stderr, args[1:], configDir, time.Now())
	}
	return errors.New(piProposalsUsage)
}

// runPiProposalsExport is `gate-inbox pi-proposals export`: the board's
// block log as labelled eval cases, as JSON on w or in --out, mode 0600, with
// what it left out and why on notes.
func runPiProposalsExport(w, notes io.Writer, args []string, configDir string, now time.Time) error {
	flags := flag.NewFlagSet("pi-proposals export", flag.ContinueOnError)
	flags.SetOutput(notes)
	flags.Usage = func() {
		fmt.Fprintln(notes, piProposalsUsage)
		flags.PrintDefaults()
	}
	settle := flags.Duration("settle", piproposals.DefaultSettle, "how long a denied call must not run again to count as upheld")
	outFile := flags.String("out", "", "write the cases to this file, mode 0600, instead of stdout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(piProposalsUsage)
	}
	events, err := pigate.ReadBlockLog(configDir)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	set, counts := piproposals.Export(events, home, now, *settle)
	body, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if *outFile == "" {
		_, err = w.Write(body)
	} else {
		err = writePrivate(*outFile, body)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(notes, "%d cases; left out %d cancelled, %d unanswered asks, %d denials younger than %s\n",
		counts.Cases, counts.Cancelled, counts.Unanswered, counts.Settling, *settle)
	return nil
}

// writePrivate writes body to path readable by this user alone, an existing
// file included.
func writePrivate(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// runPiProposalsTry is `gate-inbox pi-proposals try`: the trial run once
// over the benchmark's 27 blocked everyday calls, or a file of calls, each
// blocked past the threshold, against a throwaway store. It makes real model
// calls with the board's OpenRouter key, at most --cap of them, and prints
// each proposal, what the gate's check made of it and what it cost. It
// reads the key and nothing else of the board's: no config, no state.
func runPiProposalsTry(w io.Writer, args []string, configDir, key string) error {
	flags := flag.NewFlagSet("pi-proposals try", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, piProposalsUsage)
		flags.PrintDefaults()
	}
	model := flags.String("model", config.DefaultPiGateProposalModel, "the OpenRouter model to ask")
	threshold := flags.Int("threshold", config.DefaultPiGateProposalThreshold, "how often each call is blocked (at least 2)")
	maxCalls := flags.Int("cap", 30, "the most model calls to make")
	parallel := flags.Int("parallel", 4, "how many model calls run at once")
	dir := flags.String("dir", "", "the project the calls are judged in (default: the current directory); its path is sent to the model")
	callsFile := flags.String("calls", "", "a JSON file of blocked calls, as internal/piproposals/everyday.json holds them (default: those 27)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(piProposalsUsage)
	}
	if *maxCalls < 1 {
		return errors.New("pi-proposals try: --cap must be at least 1")
	}
	if key == "" {
		return piproposals.ErrNoKey
	}
	var calls []piproposals.FixtureCall
	if *callsFile != "" {
		data, err := os.ReadFile(*callsFile)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &calls); err != nil {
			return fmt.Errorf("%s: %w", *callsFile, err)
		}
		if len(calls) == 0 {
			return fmt.Errorf("%s holds no calls", *callsFile)
		}
	}
	_, err := piproposals.Try(piproposals.TryOptions{
		Calls:     calls,
		Dir:       *dir,
		Model:     *model,
		Threshold: *threshold,
		Cap:       *maxCalls,
		Parallel:  *parallel,
		Proposer:  piproposals.OpenRouter{Key: func() string { return key }},
		Out:       w,
	})
	return err
}
