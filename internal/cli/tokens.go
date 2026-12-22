package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

const usageTokens = `tokens [--days 7] [--json] [--db <path>]`

const usageTokensRecord = `tokens record --feature <name> [--detail <d>] [--sender <id>] [--receiver <id>] [--surface prose|body|framing|tool] < text`

func tokensSection() section {
	return section{
		title: "Token ledger",
		commands: []command{
			{name: "tokens", usage: usageTokens + "\n  " + program + " " + usageTokensRecord, about: "print the tokens Gate Inbox put into sessions per feature per day, and the idle sessions its deliveries woke with their cache writes and reads; local only, kept 30 days, off with " + tokentelemetry.Env + "=off. `tokens record` adds one event for a hook outside Gate Inbox, with the text on stdin", run: configCommand(runTokens)},
		},
	}
}

// TokensReport is what `gate-inbox tokens --json` prints.
type TokensReport struct {
	Since    time.Time          `json:"since"`
	Days     []store.TokenDay   `json:"days"`
	Wakes    []store.WakeDay    `json:"wakes"`
	Size     store.LedgerSize   `json:"size"`
	Ratios   map[string]float64 `json:"chars_per_token"`
	Estimate string             `json:"estimate"`
}

func runTokens(out io.Writer, args []string, sessionID, configDir string) error {
	if len(args) > 0 && args[0] == "record" {
		return runTokensRecord(os.Stdin, args[1:], sessionID, configDir)
	}
	set := cmdline.NewFlagSet(usageTokens)
	asJSON := cmdline.JSONFlag(set)
	days := set.Int("days", 7, "how many UTC days back to report, today included")
	db := set.String("db", "", "state.db to read instead of the board's own, such as a copy")
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	path := *db
	if path == "" {
		path = filepath.Join(configDir, "state.db")
	}
	st, err := store.Open(path)
	if err != nil {
		return err
	}
	defer st.Close()
	// Wakes whose turn has since been written are settled before reading,
	// so the report shows their cache usage rather than waiting for the
	// board's next delivery to do it.
	tokentelemetry.With(st).Resolve(st, 10_000)
	now := time.Now().UTC()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-max(*days, 1))
	report := TokensReport{Since: since, Estimate: "chars / chars_per_token per surface; not a count_tokens result",
		Ratios: map[string]float64{
			"framing": tokentelemetry.Ratio[tokentelemetry.Framing], "body": tokentelemetry.Ratio[tokentelemetry.Body],
			"prose": tokentelemetry.Ratio[tokentelemetry.Prose], "tool_result": tokentelemetry.Ratio[tokentelemetry.ToolResult],
		}}
	if report.Days, err = st.TokenDays(since); err != nil {
		return err
	}
	if report.Wakes, err = st.WakeDays(since); err != nil {
		return err
	}
	if report.Size, err = st.TokenLedgerSize(); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	return printTokens(out, report)
}

func printTokens(out io.Writer, r TokensReport) error {
	if len(r.Days) == 0 && len(r.Wakes) == 0 {
		_, err := fmt.Fprintf(out, "no token events since %s\n", r.Since.Format(time.DateOnly))
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "day\tfeature\tdetail\tevents\tchars\test. tokens\t")
	totals := map[string]int64{}
	for _, d := range r.Days {
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t\n", d.Day, d.Feature, d.Detail, d.Events, d.Chars, d.Tokens)
		totals[d.Feature] += d.Tokens
	}
	if len(r.Wakes) > 0 {
		fmt.Fprintln(w, "\t\t\t\t\t\t")
		fmt.Fprintln(w, "day\tidle\tfeature\twakes\tcache_creation\tcache_read\t")
		for _, d := range r.Wakes {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t\n", d.Day, d.Bucket, d.Feature, d.Wakes, d.CacheCreation, d.CacheRead)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	features := make([]string, 0, len(totals))
	for f := range totals {
		features = append(features, f)
	}
	sort.Slice(features, func(i, j int) bool { return totals[features[i]] > totals[features[j]] })
	parts := make([]string, 0, len(features))
	for _, f := range features {
		parts = append(parts, fmt.Sprintf("%s %d", f, totals[f]))
	}
	_, err := fmt.Fprintf(out, "\nsince %s, est. tokens: %s\nledger: %d events (~%d KB), %d wakes (~%d KB)\n",
		r.Since.Format(time.DateOnly), strings.Join(parts, ", "),
		r.Size.Events, r.Size.EventBytes>>10, r.Size.Wakes, r.Size.WakeBytes>>10)
	return err
}

// runTokensRecord adds one event, for a hook outside Gate Inbox. It prints
// nothing and fails silently: the hook that calls it is on an agent's turn.
func runTokensRecord(in io.Reader, args []string, sessionID, configDir string) error {
	set := cmdline.NewFlagSet(usageTokensRecord)
	feature := set.String("feature", "", "the feature that injected the text, such as lifecycle")
	detail := set.String("detail", "", "a narrower name inside the feature")
	sender := set.String("sender", "", "the session whose text it is, if another's")
	receiver := set.String("receiver", sessionID, "the session that was given the text; this session by default")
	surface := set.String("surface", "prose", "prose, body, framing or tool")
	if _, err := parseCommand(io.Discard, set, args, 0, 0); err != nil || *feature == "" {
		return nil
	}
	text, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil || len(text) == 0 {
		return nil
	}
	kind, ok := map[string]tokentelemetry.Surface{
		"prose": tokentelemetry.Prose, "body": tokentelemetry.Body,
		"framing": tokentelemetry.Framing, "tool": tokentelemetry.ToolResult,
	}[*surface]
	if !ok {
		kind = tokentelemetry.Prose
	}
	tokentelemetry.RecordNow(configDir, tokentelemetry.Event(*feature, *detail, *sender, *receiver, kind, string(text)))
	return nil
}
