package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/reviewdemo"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// demoCommand dispatches the demo verbs. Only reviews starts a board; gh and
// briefing are answered before the build is configured (see Run).
func demoCommand(ctx context.Context, version, commit string, registry *extension.Registry, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: gate-inbox demo reviews [--keep]")
	}
	switch args[0] {
	case "reviews":
		return demoReviews(ctx, version, commit, registry, args[1:])
	default:
		return fmt.Errorf("demo: unknown verb %q; use `gate-inbox demo reviews`", args[0])
	}
}

// demoReviews is `gate-inbox demo reviews`: the real board on a scratch home,
// with a synthetic review queue, a fake gh and a scripted review CLI. It
// exists so the review flow can be tried without spending a model call or
// touching a real account, and without a GitHub login.
func demoReviews(ctx context.Context, version, commit string, registry *extension.Registry, args []string) error {
	flags := flag.NewFlagSet("demo reviews", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: gate-inbox demo reviews [--keep]")
	}
	keep := flags.Bool("keep", false, "keep the scratch board after the demo exits")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("demo reviews takes no arguments")
	}

	dir, err := os.MkdirTemp("", "gate-inbox-demo-reviews-")
	if err != nil {
		return err
	}
	// The board reads its home and its tmux socket from the environment, so
	// both are set before runBoard loads the config. A scratch home also
	// keeps the global Claude/Codex setup from being touched: that pass
	// stands down for a home under the temp directory.
	if err := os.Setenv(config.HomeEnv, dir); err != nil {
		return err
	}
	// Tracing is a company-build default that would otherwise send the
	// demo's spans to the real dataset.
	_ = os.Setenv("GATE_INBOX_TRACES", "off")
	// A demo started from inside a real session must not inherit that
	// session's tmux server or identity.
	_ = os.Unsetenv("TMUX")
	_ = os.Unsetenv("TMUX_PANE")
	_ = os.Unsetenv("GATE_INBOX_SESSION_ID")
	_ = os.Unsetenv("GATE_INBOX_TMUX_SOCKET")
	// tmux puts the default server's socket under TMUX_TMPDIR. Pointing it
	// at a scratch directory keeps the board from scanning, and adopting,
	// the tmux sessions on the operator's own server. The directory is
	// deliberately short: a unix socket path is capped near 100 bytes, and
	// the demo home under TMPDIR is already most of that.
	tmuxDir, err := os.MkdirTemp("/tmp", "gi-demo-tmux-")
	if err != nil {
		return err
	}
	socket := "gate-inbox-demo-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cleanup := demoCleanup(socket, tmuxDir, dir, *keep)
	defer cleanup()
	defer cleanUpOnSignals(demoSignals(), cleanup, os.Exit)()
	// The board's own hangup handler exits without running the defers above,
	// and may win the race with the demo's; it runs this before exiting.
	atHangupExit.Store(&cleanup)
	defer atHangupExit.Store(nil)
	if err := os.Setenv("TMUX_TMPDIR", tmuxDir); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		exe = "gate-inbox"
	}
	if err := stageDemo(dir, exe, socket); err != nil {
		return err
	}
	// The board and every session it launches must see the stand-in gh
	// before the real one. The rest of PATH stays: tmux, git and the
	// operator's shell tools are still needed.
	path := filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	if err := os.Setenv("PATH", path); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Demo review board: synthetic data, no GitHub, model or account calls.\n"+
		"  home: %s\n"+
		"  ctrl+alt+p  fetch the demo asks and start the fake briefings\n"+
		"  ctrl+]      switch between Sessions and Reviews\n"+
		"  enter       open the review page; s opens the live review chat\n"+
		"  ctrl+k      show Quick Actions in the review chat\n"+
		"  q / esc     back; ctrl+c quits the demo\n\n", dir)

	return runBoard(version+" demo", commit, registry, true)
}

// stageDemo writes the scratch board's config, stand-ins and seed data. It is
// separate from the run so a test can inspect the whole fixture without a
// terminal.
func stageDemo(dir, exe, socket string) error {
	bin := filepath.Join(dir, "bin")
	work := filepath.Join(dir, "work")
	for _, path := range []string{bin, work} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(demoConfig(dir, work, socket)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(demoGHWrapper(exe)), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bin, "demo-agent"), []byte(demoAgentWrapper(exe)), 0o755); err != nil {
		return err
	}
	return seedDemo(dir)
}

// demoConfig is the single config the scratch board reads. The company
// build's defaults are laid underneath it, so every key that would name a
// real org, a real prompt or a real CLI is stated here to win over them.
func demoConfig(dir, work, socket string) string {
	quote := func(value string) string {
		return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
	}
	return fmt.Sprintf(`tmux_socket = %s
adopt_sockets = []
poll_interval = "250ms"

[claude_code]
setup = false

[codex]
setup = false

[opencode]
setup = false

[integrations.github]
enabled = true

[integrations.reviews]
enabled = true
triggers = ["requested"]
prepare = true
tool = "demo"
prompt = "Brief me on {repo}#{number} at {head}. Do not post to GitHub."
orgs = []
directory = %s

[tools.demo]
command = %s
prompt_mode = "send"
skip_rename_directive = true
mcp = "none"
# The Claude status source is what keeps the demo CLI out of the key
# directory's sandbox: that confinement is skipped for a claude-hooks tool,
# and a scratch board has no key of its own to protect. The pane rules still
# decide the status because the script writes no hook file.
status_source = "claude-hooks"
default_status = "idle"
activity_cutoff = '(?m)^❯'
input_line = '^❯'
turn_end = '^[✻] Worked for \d+.*$'
chrome_line = '^\s*[─q]{4,}.*$|^[\s─q]*$'
models = ["mock-briefing"]
`,
		quote(socket), quote(work), quote(filepath.Join(dir, "bin", "demo-agent")))
}

// demoGHWrapper makes the board's `gh` calls land in this binary's demo
// subcommand, which answers from the synthetic data.
func demoGHWrapper(exe string) string {
	return "#!/bin/sh\nexec " + tmux.ShellQuote(exe) + " demo gh \"$@\"\n"
}

// demoAgentWrapper is the scripted stand-in for an agent CLI. It reads the
// typed prompt, prints the canned briefing for the pull request it names, and
// settles a turn the board's pane rules can read.
func demoAgentWrapper(exe string) string {
	return `#!/usr/bin/env bash
set -uo pipefail
bin="${GATE_INBOX_BIN:-}"
[ -n "$bin" ] || bin=` + tmux.ShellQuote(exe) + `
printf '\033[38;5;173m✻\033[0m demo review agent\n\n'
printf '❯ '
while IFS= read -r line; do
  printf '\r\033[K'
  prompt="$line"
  while IFS= read -r -t 0.05 more; do
    prompt="$prompt"$'\n'"$more"
  done
  n="$(printf '%s' "$prompt" | grep -oE '#[0-9]+' | head -1 | tr -d '#')"
  [ -n "$n" ] || n=412
  "$bin" demo briefing "$n"
  printf '\n\033[38;5;173m✻\033[0m Worked for 1s\n\n❯ '
done
`
}

// seedDemo fills the scratch store with the review asks, a few drafts, and
// the settings that open the board on the Reviews tab.
func seedDemo(dir string) error {
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	for key, value := range map[string]string{
		"experimental_review_queue": "on",
		"triage_content":            "reviews",
		"default_tool":              "demo",
		"hidden_tools":              "claude,codex,opencode",
	} {
		if err := st.SetSetting(key, value); err != nil {
			return err
		}
	}
	now := time.Now()
	if _, err := st.UpsertReviewRequests(storeRequests(now), now); err != nil {
		return err
	}
	for _, draft := range demoDrafts(now) {
		if _, err := st.AddReviewDraft(draft, now); err != nil {
			return err
		}
	}
	return nil
}

func storeRequests(now time.Time) []store.ReviewRequest {
	forgeRequests := reviewdemo.Requests(now)
	out := make([]store.ReviewRequest, 0, len(forgeRequests))
	for _, r := range forgeRequests {
		out = append(out, store.ReviewRequest{
			Repo: r.Repo, Number: r.Number, Trigger: string(r.Trigger), TriggerID: r.TriggerID,
			Title: r.Title, Author: r.Author, URL: r.URL, HeadSHA: r.HeadSHA, Draft: r.Draft,
			Additions: r.Additions, Deletions: r.Deletions, ChangedFiles: r.ChangedFiles,
			Checks: string(r.Checks), TriggeredAt: r.TriggeredAt,
		})
	}
	return out
}

func demoDrafts(now time.Time) []store.ReviewDraft {
	prs := reviewdemo.PRs()
	head := func(number int) string {
		for _, pr := range prs {
			if pr.Number == number {
				return pr.Head
			}
		}
		return ""
	}
	return []store.ReviewDraft{
		{
			Repo: reviewdemo.Repo, Number: 412, HeadSHA: head(412),
			Path: "billing/export.go", Line: 16, Side: "RIGHT", Kind: "finding",
			Body:   "A deferred Flush can fail after the last row and return nil. Consider capturing the error from a named return.",
			Author: store.DraftByAgent, State: store.DraftProposed,
		},
		{
			Repo: reviewdemo.Repo, Number: 412, HeadSHA: head(412),
			Path: "billing/export_test.go", Line: 23, Side: "RIGHT", Kind: "question",
			Body:   "Could this also cover a field that needs quoting, such as a name with a comma?",
			Author: store.DraftByOperator, State: store.DraftKept,
		},
		{
			Repo: reviewdemo.Repo, Number: 421, HeadSHA: "421-old-head",
			Path: "middleware/limit.go", Line: 39, Side: "RIGHT", Kind: "finding",
			Body:   "This draft was written against an earlier commit; the review page should mark it stale.",
			Author: store.DraftByAgent, State: store.DraftProposed,
		},
	}
}

// killDemoServer takes the demo's own tmux server down with the board. A
// demo that leaves three fake sessions running is not a scratch board.
func killDemoServer(socket string) {
	if socket == "" {
		return
	}
	_ = exec.Command("tmux", "-L", socket, "kill-server").Run()
}

// demoCleanup takes down the demo's tmux server and removes its scratch
// directories, the home only without --keep. It runs once however many exit
// paths call it, and a second caller waits until the first has finished, so
// no exit cuts the removal short.
func demoCleanup(socket, tmuxDir, home string, keep bool) func() {
	return sync.OnceFunc(func() {
		killDemoServer(socket)
		_ = os.RemoveAll(tmuxDir)
		if !keep {
			_ = os.RemoveAll(home)
		}
	})
}

// demoSignals is the signals that end the demo without ctrl+c: its terminal
// closing (SIGHUP) or a kill (SIGTERM). Either one used to end the process
// before the deferred teardown ran, leaving the tmux server and its fake
// agents behind.
func demoSignals() <-chan os.Signal {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM)
	return ch
}

// cleanUpOnSignals runs cleanup and exits on the first signal from sigs. The
// func it returns stops listening once the demo has ended normally.
func cleanUpOnSignals(sigs <-chan os.Signal, cleanup func(), exit func(int)) (stop func()) {
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-sigs:
			cleanup()
			code := 1
			if s, ok := sig.(syscall.Signal); ok {
				code = 128 + int(s)
			}
			exit(code)
		case <-done:
		}
	}()
	return sync.OnceFunc(func() { close(done) })
}

// demoGH is the `demo gh` subcommand the scratch board's gh wrapper calls.
// It answers from internal/reviewdemo and never reaches the network.
func demoGH(args []string) error {
	out, err := reviewdemo.GH(args)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(out)
	if err == nil && len(out) > 0 && out[len(out)-1] != '\n' {
		_, err = os.Stdout.Write([]byte("\n"))
	}
	return err
}

// demoBriefing prints one canned briefing for the scripted review CLI.
func demoBriefing(args []string) error {
	if len(args) != 1 {
		return errors.New("demo briefing wants one pull request number")
	}
	number, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("demo briefing: %q is not a pull request number", args[0])
	}
	fmt.Fprintln(os.Stdout, reviewdemo.Briefing(number))
	return recordDemoBrief(number)
}

// recordDemoBrief records the canned brief the way a real review session
// does with pr_brief, from inside the demo board's own pane. Run outside a
// board session it records nothing.
func recordDemoBrief(number int) error {
	sessionID := os.Getenv(envname.SessionID)
	brief, ok := reviewdemo.BriefFor(number)
	if sessionID == "" || !ok {
		return nil
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	_, err = sessioncmd.PRBrief(dir, sessionID, sessioncmd.PRBriefInput{
		Repo: reviewdemo.Repo, Number: number, Intent: brief.Intent, Summary: brief.Summary,
		Relevance: store.RelevanceLive, Risks: brief.Risks, NextStep: brief.NextStep,
	}, time.Now())
	return err
}
