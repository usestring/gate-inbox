package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// perfBoardSource is the board the gate measures: this module's build plus a
// stand-in for the per-pass board listings an operator's extensions make.
var perfBoardSource = filepath.Join("testdata", "perfboard", "main.go")

// TestPerfGateE2E is the performance regression gate. It holds a scratch
// board over a synthetic board shaped like an operator's, on the paths the
// December 2026 profiles found hot, measures one window, writes summary.json,
// and fails when a budget is exceeded:
//
//   - GATE_INBOX_PERF_PANES live stand-in Claude Code panes (default 50): one
//     busy pane drawing today's working footer ("· esc to interrupt") with a
//     message queued for it, which is what type-ahead delivers into; working
//     spinners, one of them open in the board's focus view; resting panes
//     with a message queued; permission dialogs; and a sixth of them adopted
//     panes on a tmux server of their own, which the board lists by pane id;
//   - dead and archived rows beside them, as an operator's board keeps;
//   - a Claude transcript for every row, for the search index to read;
//   - the perf board's passlister extension listing the whole board
//     GATE_INBOX_PERF_LISTS times per pass (default 6), as an operator's
//     extensions do.
//
// The budgets are generous: they exist to catch a step change such as the
// Nov 30 livelock (#520), where one queued message to a working Claude pane
// ran poll passes back to back at ~45/s. docs/performance/perf-gate.md lists
// every knob, and scripts/perf-gate.sh runs it and compares two builds.
//
//	GATE_INBOX_PERF_GATE=1 go test ./app -run TestPerfGateE2E -count=1 -timeout 15m -v
//
// Only .github/workflows/perf-gate.yml runs it in CI, on pull requests that
// change the poll, tmux and ui code. Removable: if CI cost matters, delete
// that workflow and this stays a local tool. To drop the gate altogether,
// delete this file, testdata/perfboard, scripts/perf-gate.sh, tools/perfgate
// and docs/performance/perf-gate.md, with perfBoardSource's entry in
// boundary_test.go, this test's line in ci-allowed-skips.txt, and the
// paragraphs in AGENTS.md and CONTRIBUTING.md that point to the doc.
func TestPerfGateE2E(t *testing.T) {
	if os.Getenv("GATE_INBOX_PERF_GATE") == "" {
		t.Skip("GATE_INBOX_PERF_GATE unset")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("the board polls a tmux server")
	}
	opts := perfOptionsFromEnv(t)
	out := opts.out
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := opts.bin
	if bin == "" {
		bin = buildPerfBoard(t, opts.tree)
	}
	script, err := filepath.Abs(filepath.Join("testdata", "fleetagent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// Panes start through the launch shell, as a login shell. A scratch HOME
	// and plain bash keep whoever runs this from loading their dotfiles into
	// every stand-in, which would also make the load differ between hosts.
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("the stand-ins are bash scripts")
	}
	t.Setenv("SHELL", bash)
	t.Setenv("HOME", t.TempDir())
	tmpdir := os.Getenv("TMUX_TMPDIR")
	agents := tmuxtest.NewSocket("perfgate")
	adoptSocket := tmuxtest.NewSocket("perfadopt")
	driver, err := tmux.NewWithSocket(agents)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killTestServer(t, tmpdir, agents) })
	t.Cleanup(func() { killTestServer(t, tmpdir, adoptSocket) })

	// Every tool the board might launch for itself -- a revive, a relaunch --
	// is the stand-in, so nothing here ever starts a real agent.
	standIn := "bash " + script + " idle " + t.TempDir()
	claude := strings.Replace(fleetClaude, `command = "claude"`, "command = "+strconv.Quote(standIn), 1)
	config := onlineProbe(t) + "tmux_socket = \"" + agents + "\"\nadopt_sockets = [\"" + adoptSocket + "\"]\n" + claude
	// Left out at zero, so a board built without passlister -- one with an
	// operator's real extensions, through GATE_INBOX_PERF_BIN -- is not
	// handed a section for an extension it does not have.
	if opts.listsPerPass > 0 {
		config += fmt.Sprintf("\n[extensions.passlister]\nlists_per_pass = %d\n", opts.listsPerPass)
	}
	if opts.extraConfig != "" {
		raw, err := os.ReadFile(opts.extraConfig)
		if err != nil {
			t.Fatal(err)
		}
		config += "\n" + string(raw)
	}
	env := fixtureHome(t, config)
	home := envValue(env, "GATE_INBOX_HOME")
	db := filepath.Join(home, "state.db")
	skipWelcome(t, db)
	skipTmuxHint(t, db)
	// The focused pane is found by name: rows sort by name, out of triage,
	// and Home is bound so the cursor can be put on the first of them.
	setSetting(t, db, "triage_mode", "off")
	sortByName(t, db)
	if err := os.WriteFile(filepath.Join(home, "keys.toml"), []byte("[list]\ncursor_top = [\"home\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scratchHome := t.TempDir()
	fleet := seedPerfBoard(t, perfSeed{
		db: db, hooks: filepath.Join(home, "hooks"), claudeHome: filepath.Join(scratchHome, ".claude"),
		script: script, driver: driver, adoptPath: hostSocket(t, tmpdir, adoptSocket), adoptSocket: adoptSocket,
		opts: opts,
	})

	env = boardEnv(env, scratchHome, filepath.Join(scratchHome, ".local", "share"))
	if opts.traces {
		env = append(env, "GATE_INBOX_TRACES=file:"+filepath.Join(out, "trace.jsonl"), "GATE_INBOX_TRACE_SAMPLE=1")
	} else {
		env = append(env, "GATE_INBOX_TRACES=off")
	}
	summary := measurePerfBoard(t, perfRun{
		bin: bin, env: env, tmpdir: tmpdir, agents: agents, adoptSocket: adoptSocket, out: out, home: home, opts: opts, fleet: fleet,
	})
	summary.Behaviour = checkPerfBoard(t, db, fleet, opts.focus, summary.Behaviour.Focused)
	summary.Violations = summary.overBudget(opts.budgets)
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "summary.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("summary (%s):\n%s", filepath.Join(out, "summary.json"), raw)
	for _, problem := range summary.Behaviour.Errors {
		t.Errorf("behaviour: %s", problem)
	}
	if opts.enforce {
		for _, v := range summary.Violations {
			t.Errorf("over budget: %s", v)
		}
	}
}

// perfOptions are the gate's knobs, all from the environment so the script
// and CI can drive one test binary.
type perfOptions struct {
	bin, tree, out, extraConfig string
	label                       string
	panes, deadRows, archived   int
	listsPerPass                int
	transcriptKB                int
	settle, window              time.Duration
	traces, focus, typeAhead    bool
	enforce                     bool
	budgets                     perfBudgets
}

// perfBudgets are the limits the gate enforces. Zero is no limit.
type perfBudgets struct {
	PollPassesPerS    float64 `json:"max_poll_passes_per_s"`
	PollBackToBackPct float64 `json:"max_poll_back_to_back_pct"`
	TmuxExecPerS      float64 `json:"max_tmux_exec_per_s"`
	BoardListPerS     float64 `json:"max_board_list_per_s"`
	BoardCPUPct       float64 `json:"max_board_cpu_pct"`
}

// defaultPerfBudgets leave a healthy board two to three times its measured
// rates, so a slow or shared runner does not trip them. On a box short of
// CPU a livelocked board slows down with everything else and can come in
// under the rate budgets; the back-to-back share catches it there. The rates
// they were set against are in docs/performance/perf-gate.md.
var defaultPerfBudgets = perfBudgets{
	PollPassesPerS:    1,
	PollBackToBackPct: 50,
	TmuxExecPerS:      80,
	BoardListPerS:     8,
}

func perfOptionsFromEnv(t *testing.T) perfOptions {
	t.Helper()
	o := perfOptions{
		bin: os.Getenv("GATE_INBOX_PERF_BIN"), tree: os.Getenv("GATE_INBOX_PERF_TREE"),
		out: os.Getenv("GATE_INBOX_PERF_OUT"), extraConfig: os.Getenv("GATE_INBOX_PERF_CONFIG"),
		label: os.Getenv("GATE_INBOX_PERF_LABEL"),
		panes: 50, deadRows: 150, archived: 300, listsPerPass: 6, transcriptKB: 256,
		settle: 30 * time.Second, window: 60 * time.Second,
		traces: true, focus: true, typeAhead: true, enforce: true,
		budgets: defaultPerfBudgets,
	}
	ints := map[string]*int{
		"GATE_INBOX_PERF_PANES": &o.panes, "GATE_INBOX_PERF_DEAD": &o.deadRows, "GATE_INBOX_PERF_ARCHIVED": &o.archived,
		"GATE_INBOX_PERF_LISTS": &o.listsPerPass, "GATE_INBOX_PERF_TRANSCRIPT_KB": &o.transcriptKB,
	}
	for name, field := range ints {
		if v := os.Getenv(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				t.Fatalf("%s=%q: want a count", name, v)
			}
			*field = n
		}
	}
	if o.panes < 8 {
		t.Fatalf("GATE_INBOX_PERF_PANES=%d: the board needs at least 8 panes to hold every kind", o.panes)
	}
	durations := map[string]*time.Duration{"GATE_INBOX_PERF_SETTLE": &o.settle, "GATE_INBOX_PERF_WINDOW": &o.window}
	for name, field := range durations {
		if v := os.Getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				t.Fatalf("%s=%q: want a duration", name, v)
			}
			*field = d
		}
	}
	flags := map[string]*bool{
		"GATE_INBOX_PERF_TRACES": &o.traces, "GATE_INBOX_PERF_FOCUS": &o.focus, "GATE_INBOX_PERF_TYPEAHEAD": &o.typeAhead,
	}
	for name, field := range flags {
		if v := os.Getenv(name); v != "" {
			on, err := strconv.ParseBool(v)
			if err != nil {
				t.Fatalf("%s=%q: want a boolean", name, v)
			}
			*field = on
		}
	}
	if os.Getenv("GATE_INBOX_PERF_BUDGETS") == "off" {
		o.enforce = false
	}
	budgets := map[string]*float64{
		"GATE_INBOX_PERF_MAX_PASSES": &o.budgets.PollPassesPerS, "GATE_INBOX_PERF_MAX_BACK_TO_BACK": &o.budgets.PollBackToBackPct,
		"GATE_INBOX_PERF_MAX_EXECS": &o.budgets.TmuxExecPerS, "GATE_INBOX_PERF_MAX_LISTS": &o.budgets.BoardListPerS,
		"GATE_INBOX_PERF_MAX_CPU": &o.budgets.BoardCPUPct,
	}
	for name, field := range budgets {
		if v := os.Getenv(name); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f < 0 {
				t.Fatalf("%s=%q: want a rate, 0 for none", name, v)
			}
			*field = f
		}
	}
	return o
}

// perfPane is one stand-in the gate checks after the window.
type perfPane struct {
	id, name, mode, dir string
	adopted             bool
	// queued is the text of the message queued for it, if any.
	queued string
}

type perfFleet struct {
	panes []perfPane
	// focus is the pane opened in the board's focus view; typeAhead is the
	// busy pane with a message queued for it.
	focus, typeAhead perfPane
	adopted          int
	transcriptBytes  int64
}

type perfSeed struct {
	db, hooks, claudeHome string
	script                string
	driver                *tmux.Driver
	adoptPath             string
	adoptSocket           string
	opts                  perfOptions
}

// seedPerfBoard starts the stand-ins and files a row for each, plus the dead
// and archived rows, transcripts and hook logs, before the board starts.
func seedPerfBoard(t *testing.T, s perfSeed) perfFleet {
	t.Helper()
	st, err := store.Open(s.db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := os.MkdirAll(s.hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	var fleet perfFleet
	adopted := s.opts.panes / 6
	managed := s.opts.panes - adopted
	start := time.Now().Add(-6 * time.Hour)
	// launch starts one stand-in, on the board's own server or, adopted, on
	// a server the board did not start, the way an operator's hand-started
	// agents sit beside its own.
	launch := func(p *perfPane) {
		cmd := "FLEET_FANOUT=10 bash " + s.script + " " + p.mode + " " + p.dir + "; :"
		if !p.adopted {
			if err := s.driver.Create(p.id, p.dir, cmd, nil, 160, 50); err != nil {
				t.Fatalf("create %s: %v", p.id, err)
			}
			t.Cleanup(func() {
				killPids(filepath.Join(p.dir, "fanout.pids"))
				_ = s.driver.Kill(p.id)
			})
			return
		}
		raw, err := exec.Command("tmux", "-S", s.adoptPath, "new-session", "-d", "-P", "-F", "#{pane_id}",
			"-s", "work-"+p.id, "-x", "160", "-y", "50", "-c", p.dir, cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("start adopted %s: %v\n%s", p.id, err, raw)
		}
		t.Cleanup(func() { killPids(filepath.Join(p.dir, "fanout.pids")) })
		paneID := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(paneID, "%") {
			t.Fatalf("adopted %s: no pane id in %q", p.id, raw)
		}
		p.name = paneID
	}
	file := func(p perfPane, status, paneID, socket string, at time.Time) {
		agentID := perfAgentID(p.id)
		sess := store.Session{ID: p.id, Name: p.name, Tool: "claude", Status: status, Cwd: p.dir, CreatedAt: at,
			AgentSessionID: agentID, TmuxSocket: socket, TmuxPaneID: paneID}
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	hook := func(id, line string) {
		if err := os.WriteFile(filepath.Join(s.hooks, id+".status"), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	kinds := []string{"working", "idle", "idle", "dialog"}
	for i := range s.opts.panes {
		p := perfPane{id: fmt.Sprintf("9ea7%04d", i), dir: t.TempDir()}
		switch {
		case i == 0:
			// Sorted first by name, so Home and one Down land on it.
			p.mode, p.name = "working", "a focused claude"
		case i == 1:
			p.mode, p.name = "busy", "b busy claude with type-ahead"
		case i >= managed:
			p.adopted = true
			p.mode = []string{"idle", "working", "idle"}[i%3]
		default:
			p.mode = kinds[i%4]
			p.name = fmt.Sprintf("fleet %s %04d", p.mode, i)
		}
		launch(&p)
		status := map[string]string{"working": "working", "busy": "working", "dialog": "waiting"}[p.mode]
		if status == "" {
			status = "idle"
		}
		at := start.Add(time.Duration(i) * time.Minute)
		if p.adopted {
			paneID := p.name
			p.name = fmt.Sprintf("adopted %s %04d", p.mode, i)
			file(p, status, paneID, s.adoptSocket, at)
			fleet.adopted++
		} else {
			file(p, status, "", "", at)
		}
		// The hook lines a launched Claude Code writes; an adopted one's
		// global hooks write the same.
		hook(p.id, map[string]string{"working": "working UserPromptSubmit", "busy": "working UserPromptSubmit",
			"dialog": "finished Stop", "idle": "idle Stop"}[p.mode])
		switch {
		case p.mode == "busy" && s.opts.typeAhead:
			p.queued = "perf gate type-ahead for " + p.id
		case p.mode == "idle" && !p.adopted:
			p.queued = "perf gate note for " + p.id
		}
		if p.queued != "" {
			if _, _, err := st.Enqueue(store.InboxMessage{SessionID: p.id, SenderID: "perfgate", SenderName: "perfgate",
				Body: p.queued, Fingerprint: p.queued, SentAt: time.Now()}, store.DefaultInboxLimits); err != nil {
				t.Fatal(err)
			}
		}
		fleet.transcriptBytes += writePerfTranscript(t, s.claudeHome, p.dir, perfAgentID(p.id), s.opts.transcriptKB<<10, uint64(i))
		fleet.panes = append(fleet.panes, p)
		switch i {
		case 0:
			fleet.focus = p
		case 1:
			fleet.typeAhead = p
		}
	}
	// What an operator's board also holds: rows whose agent has exited, and
	// rows filed away. Both are read by every listing and the index.
	for i := range s.opts.deadRows + s.opts.archived {
		p := perfPane{id: fmt.Sprintf("dead%04d", i), name: fmt.Sprintf("old work %04d", i), dir: t.TempDir()}
		file(p, "dead", "", "", start.Add(-time.Duration(i+1)*time.Minute))
		kb := s.opts.transcriptKB / 4
		if i >= s.opts.deadRows {
			if err := st.SetArchived(p.id, true); err != nil {
				t.Fatal(err)
			}
			kb = s.opts.transcriptKB / 16
		}
		fleet.transcriptBytes += writePerfTranscript(t, s.claudeHome, p.dir, perfAgentID(p.id), kb<<10, uint64(1000+i))
	}
	return fleet
}

// perfAgentID is a row's Claude conversation id, a UUID made from its id so
// a run is the same every time.
func perfAgentID(id string) string {
	sum := fmt.Sprintf("%032x", []byte(id+"perfgate-session"))[:32]
	return sum[:8] + "-" + sum[8:12] + "-" + sum[12:16] + "-" + sum[16:20] + "-" + sum[20:32]
}

// perfWords is the vocabulary transcripts are written in. Varied enough that
// the index's trigram filters are not one block of repeats.
var perfWords = strings.Fields(`the board pane session tmux capture status working idle waiting dialog
message queue deliver paste hold poll pass listing store sqlite index search transcript claude codex
opencode branch commit test build fails passes retry timeout budget extension ledger supervisor
snapshot refresh render view focus preview cursor scroll footer spinner interrupt prompt composer
review merge deploy config parse regex rule match adopt socket server client control mode fork exec
latency throughput heap alloc garbage collector profile trace span metric counter gauge histogram
function method struct interface package module import vendor goroutine channel mutex atomic`)

// writePerfTranscript writes a Claude Code transcript of about size bytes
// where the locator looks for it.
func writePerfTranscript(t *testing.T, claudeHome, cwd, agentID string, size int, seed uint64) int64 {
	t.Helper()
	dir := filepath.Join(claudeHome, "projects", perfProjectDir(cwd))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, agentID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	rng := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	sentence := func(n int) string {
		words := make([]string, n)
		for i := range words {
			words[i] = perfWords[rng.IntN(len(perfWords))]
		}
		return strings.Join(words, " ")
	}
	written := 0
	for turn := 0; written < size; turn++ {
		tool := fmt.Sprintf("toolu_%s_%d", agentID[:8], turn)
		lines := []any{
			map[string]any{"type": "user", "sessionId": agentID, "cwd": cwd,
				"message": map[string]any{"role": "user", "content": sentence(12 + rng.IntN(30))}},
			map[string]any{"type": "assistant", "sessionId": agentID, "cwd": cwd,
				"message": map[string]any{"role": "assistant", "content": []any{
					map[string]any{"type": "text", "text": sentence(40 + rng.IntN(120))},
					map[string]any{"type": "tool_use", "id": tool, "name": "Bash",
						"input": map[string]any{"command": "go test ./internal/" + perfWords[rng.IntN(len(perfWords))] + "/..."}},
				}}},
			map[string]any{"type": "user", "sessionId": agentID, "cwd": cwd,
				"message": map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": tool, "content": sentence(60 + rng.IntN(200))},
				}}},
		}
		for _, line := range lines {
			raw, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			n, _ := w.Write(append(raw, '\n'))
			written += n
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return int64(written)
}

// perfProjectDir is Claude Code's directory name for a working directory:
// every character outside [A-Za-z0-9] becomes a dash.
func perfProjectDir(cwd string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '-'
	}, cwd)
}

type perfRun struct {
	bin, tmpdir, agents, adoptSocket, out string
	home                                  string
	env                                   []string
	opts                                  perfOptions
	fleet                                 perfFleet
}

// perfSummary is what one run of the gate reports, as summary.json. Rates
// are per second over the window; CPU is percent of one core.
type perfSummary struct {
	Label  string `json:"label,omitempty"`
	Binary string `json:"binary"`
	Load   struct {
		Panes           int   `json:"panes"`
		Adopted         int   `json:"adopted"`
		DeadRows        int   `json:"dead_rows"`
		ArchivedRows    int   `json:"archived_rows"`
		ListsPerPass    int   `json:"lists_per_pass"`
		TranscriptBytes int64 `json:"transcript_bytes"`
		Focus           bool  `json:"focus"`
		TypeAhead       bool  `json:"type_ahead"`
		Traces          bool  `json:"traces"`
	} `json:"load"`
	SettleS float64 `json:"settle_s"`
	WindowS float64 `json:"window_s"`

	// Nil when the run was not traced.
	PollPassesPerS    *float64 `json:"poll_passes_per_s"`
	PollPassP50Ms     *float64 `json:"poll_pass_p50_ms"`
	PollBackToBackPct *float64 `json:"poll_back_to_back_pct"`
	BoardListPerS     *float64 `json:"board_list_per_s"`
	BoardListP50Ms    *float64 `json:"board_list_p50_ms"`

	TmuxExecPerS      float64            `json:"tmux_exec_per_s"`
	TmuxExecByVerb    map[string]float64 `json:"tmux_exec_by_verb"`
	TmuxControlPerS   float64            `json:"tmux_control_per_s"`
	TmuxControlByVerb map[string]float64 `json:"tmux_control_by_verb"`
	TmuxDirectPerS    float64            `json:"tmux_direct_per_s"`
	TmuxDirectByVerb  map[string]float64 `json:"tmux_direct_by_verb"`

	BoardCPUPct       float64 `json:"board_cpu_pct"`
	ChildrenCPUPct    float64 `json:"children_cpu_pct"`
	TmuxServerCPUPct  float64 `json:"tmux_server_cpu_pct"`
	AdoptServerCPUPct float64 `json:"adopt_server_cpu_pct"`
	ReadMBPerS        float64 `json:"read_mb_per_s"`

	HeapInuseBytes int64   `json:"heap_inuse_bytes"`
	HeapAllocBytes int64   `json:"heap_alloc_bytes"`
	AllocsPerS     float64 `json:"allocs_per_s"`
	AllocBytesPerS float64 `json:"alloc_bytes_per_s"`
	GCPerS         float64 `json:"gc_per_s"`
	RSSBytes       int64   `json:"rss_bytes"`
	RSSPeakBytes   int64   `json:"rss_peak_bytes"`
	Goroutines     int     `json:"goroutines"`

	Behaviour  perfBehaviour `json:"behaviour"`
	Budgets    perfBudgets   `json:"budgets"`
	Violations []string      `json:"violations"`
}

// perfBehaviour is what the board made of the stand-ins.
type perfBehaviour struct {
	Focused            bool     `json:"focused"`
	TypeAheadDelivered bool     `json:"type_ahead_delivered"`
	TypeAheadQueued    int      `json:"type_ahead_queued"`
	Delivered          int      `json:"idle_messages_delivered"`
	Queued             int      `json:"idle_messages_queued"`
	Errors             []string `json:"errors"`
}

func (s *perfSummary) overBudget(b perfBudgets) []string {
	s.Budgets = b
	var over []string
	check := func(what string, got *float64, limit float64) {
		if limit > 0 && got != nil && *got > limit {
			over = append(over, fmt.Sprintf("%s %.2f > %.2f", what, *got, limit))
		}
	}
	check("poll passes/s", s.PollPassesPerS, b.PollPassesPerS)
	check("back-to-back poll passes %", s.PollBackToBackPct, b.PollBackToBackPct)
	check("tmux execs/s", &s.TmuxExecPerS, b.TmuxExecPerS)
	check("board.list/s", s.BoardListPerS, b.BoardListPerS)
	check("board CPU %", &s.BoardCPUPct, b.BoardCPUPct)
	if over == nil {
		over = []string{}
	}
	return over
}

// measurePerfBoard starts the board in a host tmux server of its own, lets
// it settle, opens the focus view, and measures one window.
func measurePerfBoard(t *testing.T, r perfRun) perfSummary {
	t.Helper()
	port := freePort(t)
	host := tmuxtest.NewSocket("perfgatehost")
	hostPath := hostSocket(t, r.tmpdir, host)
	cmd := exec.Command("tmux", "-S", hostPath, "new-session", "-d", "-s", "board", "-x", "200", "-y", "50", r.bin)
	cmd.Env = append(r.env, "GATE_INBOX_PPROF=127.0.0.1:"+port)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start the board: %v\n%s", err, msg)
	}
	t.Cleanup(func() { killTestServer(t, r.tmpdir, host) })
	// What the board and the busy pane looked like at the end, and the
	// board's log, for reading a surprising run back. A cleanup, so a run
	// that failed part way leaves them too; it runs before the servers go.
	t.Cleanup(func() {
		if shot, err := exec.Command("tmux", "-S", hostPath, "capture-pane", "-p", "-t", "board").Output(); err == nil {
			_ = os.WriteFile(filepath.Join(r.out, "board-screen.txt"), shot, 0o644)
		}
		agentsPath := filepath.Join(r.tmpdir, "tmux-"+strconv.Itoa(os.Getuid()), r.agents)
		if shot, err := exec.Command("tmux", "-S", agentsPath, "capture-pane", "-p", "-e", "-t", tmux.SessionName(r.fleet.typeAhead.id)).Output(); err == nil {
			_ = os.WriteFile(filepath.Join(r.out, "busy-pane.txt"), shot, 0o644)
		}
		if raw, err := os.ReadFile(filepath.Join(r.home, "logs", "gate-inbox.log")); err == nil {
			_ = os.WriteFile(filepath.Join(r.out, "board.log"), raw, 0o644)
		}
	})
	pid := boardPID(t, hostPath, r.bin)
	serverPID := tmuxServerPID(t, filepath.Join(r.tmpdir, "tmux-"+strconv.Itoa(os.Getuid()), r.agents))
	adoptPID := tmuxServerPID(t, filepath.Join(r.tmpdir, "tmux-"+strconv.Itoa(os.Getuid()), r.adoptSocket))
	base := "http://127.0.0.1:" + port

	var summary perfSummary
	summary.Label, summary.Binary = r.opts.label, r.bin
	summary.Load.Panes, summary.Load.Adopted = r.opts.panes, r.fleet.adopted
	summary.Load.DeadRows, summary.Load.ArchivedRows = r.opts.deadRows, r.opts.archived
	summary.Load.ListsPerPass, summary.Load.TranscriptBytes = r.opts.listsPerPass, r.fleet.transcriptBytes
	summary.Load.Focus, summary.Load.TypeAhead, summary.Load.Traces = r.opts.focus, r.opts.typeAhead, r.opts.traces
	summary.SettleS = r.opts.settle.Seconds()

	// Half the settle lets the board list and index the fleet; the focus
	// view opens then, so the rest of it settles with the view open.
	time.Sleep(r.opts.settle / 2)
	if r.opts.focus {
		summary.Behaviour.Focused = focusFirstRow(t, hostPath, r.fleet.focus.name, r.out)
	}
	time.Sleep(r.opts.settle - r.opts.settle/2)

	countsBefore := fetchCounts(t, base)
	memBefore := fetchMemStats(t, base)
	before, serverBefore, adoptBefore := cpuSeconds(t, pid), cpuSeconds(t, serverPID), cpuSeconds(t, adoptPID)
	readBefore := readBytes(pid)
	windowStart := time.Now()
	// The CPU profile and the allocations of the window, both read over the
	// window itself. The allocs profile is a delta, so the fleet's indexing
	// during the settle does not swamp what the window allocates.
	secs := strconv.Itoa(int(r.opts.window.Seconds()))
	cpuProfile := fetchProfile(base + "/debug/pprof/profile?seconds=" + secs)
	allocsProfile := fetchProfile(base + "/debug/pprof/allocs?seconds=" + secs)
	time.Sleep(r.opts.window)
	after, serverAfter, adoptAfter := cpuSeconds(t, pid), cpuSeconds(t, serverPID), cpuSeconds(t, adoptPID)
	readAfter := readBytes(pid)
	windowEnd := time.Now()
	countsAfter := fetchCounts(t, base)
	memAfter := fetchMemStats(t, base)
	elapsed := windowEnd.Sub(windowStart).Seconds()
	summary.WindowS = elapsed

	summary.BoardCPUPct = (after[0] - before[0]) / elapsed * 100
	summary.ChildrenCPUPct = (after[1] - before[1]) / elapsed * 100
	summary.TmuxServerCPUPct = (serverAfter[0] - serverBefore[0]) / elapsed * 100
	summary.AdoptServerCPUPct = (adoptAfter[0] - adoptBefore[0]) / elapsed * 100
	summary.ReadMBPerS = float64(readAfter-readBefore) / elapsed / 1e6
	summary.TmuxExecPerS, summary.TmuxExecByVerb = countRates(countsBefore, countsAfter, "exec", elapsed)
	summary.TmuxControlPerS, summary.TmuxControlByVerb = countRates(countsBefore, countsAfter, "control", elapsed)
	summary.TmuxDirectPerS, summary.TmuxDirectByVerb = countRates(countsBefore, countsAfter, "direct", elapsed)
	summary.HeapInuseBytes, summary.HeapAllocBytes = memAfter["HeapInuse"], memAfter["HeapAlloc"]
	summary.AllocsPerS = float64(memAfter["Mallocs"]-memBefore["Mallocs"]) / elapsed
	summary.AllocBytesPerS = float64(memAfter["TotalAlloc"]-memBefore["TotalAlloc"]) / elapsed
	summary.GCPerS = float64(memAfter["NumGC"]-memBefore["NumGC"]) / elapsed
	summary.RSSBytes, summary.RSSPeakBytes = procStatusBytes(pid, "VmRSS"), procStatusBytes(pid, "VmHWM")
	summary.Goroutines = fetchGoroutines(base)
	saveProfile(r.out, "board.pprof", <-cpuProfile)
	saveProfile(r.out, "board-allocs.pprof", <-allocsProfile)
	// What the heap holds at the end of the window. The collection first
	// leaves only live objects in it, and every metric is read by now.
	saveProfile(r.out, "board-heap.pprof", <-fetchProfile(base+"/debug/pprof/heap?gc=1"))
	if raw, err := json.MarshalIndent(countsAfter, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.out, "tmux-counts.json"), raw, 0o644)
	}
	if r.opts.traces {
		// The exporter flushes every two seconds; wait out one flush so
		// every span that began in the window is on disk.
		time.Sleep(5 * time.Second)
		spans := readSpans(t, filepath.Join(r.out, "trace.jsonl"))
		lo, hi := windowStart.UnixNano(), windowEnd.UnixNano()
		rate := func(name string) (*float64, *float64) {
			var d []float64
			for _, sp := range spans[name] {
				if sp.start >= lo && sp.start < hi {
					d = append(d, float64(sp.end-sp.start)/1e6)
				}
			}
			n := float64(len(d)) / elapsed
			p50 := 0.0
			if len(d) > 0 {
				sort.Float64s(d)
				p50 = d[len(d)/2]
			}
			return &n, &p50
		}
		summary.PollPassesPerS, summary.PollPassP50Ms = rate("poll.pass")
		summary.BoardListPerS, summary.BoardListP50Ms = rate("sessioncmd.board.list")
		b2b := backToBackPct(spans["poll.pass"], lo, hi)
		summary.PollBackToBackPct = &b2b
	}
	return summary
}

// focusFirstRow opens the first row by name in the board's focus view, and
// reports whether the view came up on name. It waits for the list to draw
// the row before pressing anything: keys sent to a board still starting are
// lost or land on another row.
func focusFirstRow(t *testing.T, hostPath, name, out string) bool {
	t.Helper()
	screen := func() string {
		shot, _ := exec.Command("tmux", "-S", hostPath, "capture-pane", "-p", "-t", "board").Output()
		return string(shot)
	}
	waitFor := func(text string, limit time.Duration) bool {
		deadline := time.Now().Add(limit)
		for time.Now().Before(deadline) {
			if strings.Contains(screen(), text) {
				return true
			}
			time.Sleep(250 * time.Millisecond)
		}
		return false
	}
	if !waitFor(name, 30*time.Second) {
		return false
	}
	for range 3 {
		// Home is the group's own row; the first session is one below it.
		for _, key := range []string{"Home", "Down", "Enter"} {
			_ = exec.Command("tmux", "-S", hostPath, "send-keys", "-t", "board", key).Run()
			time.Sleep(time.Second)
		}
		if waitFor("focused: "+name, 10*time.Second) {
			return true
		}
		// Back to the list before trying again. ctrl+q leaves a focus view
		// opened on the wrong row, but in the list it quits the board, so
		// it is pressed only from a focus view; Escape closes a card or a
		// menu that took the keys.
		back := "Escape"
		if strings.Contains(screen(), "focused: ") {
			back = "C-q"
		}
		_ = exec.Command("tmux", "-S", hostPath, "send-keys", "-t", "board", back).Run()
		time.Sleep(time.Second)
	}
	_ = os.WriteFile(filepath.Join(out, "focus-failed-screen.txt"), []byte(screen()), 0o644)
	return false
}

// fetchProfile reads one pprof endpoint in the background. The channel
// yields the profile, or nil when the read failed.
func fetchProfile(url string) <-chan []byte {
	out := make(chan []byte, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			out <- nil
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			body = nil
		}
		out <- body
	}()
	return out
}

// saveProfile writes a profile into the run's directory, and nothing when
// the read came back empty.
func saveProfile(dir, name string, body []byte) {
	if len(body) > 0 {
		_ = os.WriteFile(filepath.Join(dir, name), body, 0o644)
	}
}

// countRates turns two /debug/tmux readings into per-second rates. A kind a
// build does not report reads as zero: compare measures an older base with
// this test, and a base from before the direct client has no direct counts.
func countRates(before, after map[string]any, kind string, elapsed float64) (float64, map[string]float64) {
	end, _ := after[kind+"_total"].(float64)
	start, _ := before[kind+"_total"].(float64)
	total := (end - start) / elapsed
	rates := map[string]float64{}
	a, _ := after[kind].(map[string]any)
	b, _ := before[kind].(map[string]any)
	for verb, v := range a {
		prev, _ := b[verb].(float64)
		if d := v.(float64) - prev; d > 0 {
			rates[verb] = d / elapsed
		}
	}
	return total, rates
}

// fetchMemStats reads runtime.MemStats from the heap profile's debug text,
// which every build with GATE_INBOX_PPROF serves.
func fetchMemStats(t *testing.T, base string) map[string]int64 {
	t.Helper()
	resp, err := http.Get(base + "/debug/pprof/heap?debug=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	stats := map[string]int64{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "# ")
		if !ok {
			continue
		}
		name, value, ok := strings.Cut(line, " = ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			stats[name] = n
		}
	}
	for _, want := range []string{"HeapInuse", "Mallocs", "TotalAlloc", "NumGC"} {
		if _, ok := stats[want]; !ok {
			t.Fatalf("heap profile has no %s", want)
		}
	}
	return stats
}

func fetchGoroutines(base string) int {
	resp, err := http.Get(base + "/debug/pprof/goroutine?debug=1")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	line, _ := bufio.NewReader(resp.Body).ReadString('\n')
	n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "goroutine profile: total ")))
	return n
}

// procStatusBytes is one kB field of /proc/<pid>/status, in bytes.
func procStatusBytes(pid int, field string) int64 {
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, field+":"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// otlpTime is an OTLP/JSON timestamp, which may come as a string or a number.
type otlpTime int64

func (o *otlpTime) UnmarshalJSON(raw []byte) error {
	n, err := strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
	*o = otlpTime(n)
	return err
}

// span is one traced span's start and end, in Unix nanoseconds.
type span struct{ start, end int64 }

// readSpans is every span in the trace file, by name, in start order.
func readSpans(t *testing.T, path string) map[string][]span {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("traces: %v", err)
	}
	defer f.Close()
	type payload struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					Name  string   `json:"name"`
					Start otlpTime `json:"startTimeUnixNano"`
					End   otlpTime `json:"endTimeUnixNano"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	out := map[string][]span{}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var p payload
			if json.Unmarshal(line, &p) == nil {
				for _, rs := range p.ResourceSpans {
					for _, ss := range rs.ScopeSpans {
						for _, sp := range ss.Spans {
							out[sp.Name] = append(out[sp.Name], span{int64(sp.Start), int64(sp.End)})
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	for _, spans := range out {
		sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	}
	return out
}

// backToBack is how soon after the previous pass's end a pass must start to
// count as back to back. A healthy board waits for its next tick, two
// seconds after the last one began, or for an event; the Nov 30 livelock
// started the next pass within a few milliseconds of the last.
const backToBack = 100 * time.Millisecond

// backToBackPct is the share of the poll passes that began in [lo, hi) that
// started within backToBack of the previous pass's end, as a percentage. On a
// box short of CPU a livelocked board's pass rate falls with its passes'
// speed, but its passes still run back to back, so this catches the livelock
// whatever else the machine is doing.
func backToBackPct(passes []span, lo, hi int64) float64 {
	n, tight := 0, 0
	for i, sp := range passes {
		if sp.start < lo || sp.start >= hi {
			continue
		}
		n++
		if i > 0 && sp.start-passes[i-1].end < int64(backToBack) {
			tight++
		}
	}
	if n == 0 {
		return 0
	}
	return 100 * float64(tight) / float64(n)
}

// checkPerfBoard is the behaviour half: what the board made of each
// stand-in once the window is over. A board made cheaper by reading panes
// wrong, or by not delivering, fails here rather than passing the budgets.
func checkPerfBoard(t *testing.T, db string, fleet perfFleet, focus, focused bool) perfBehaviour {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b := perfBehaviour{Focused: focused, Errors: []string{}}
	for _, p := range fleet.panes {
		sess, err := st.Get(p.id)
		if err != nil {
			b.Errors = append(b.Errors, fmt.Sprintf("%s: %v", p.id, err))
			continue
		}
		queued, _ := st.QueuedCount(p.id)
		typed, _ := os.ReadFile(filepath.Join(p.dir, "typed.log"))
		delivered := p.queued != "" && strings.Contains(string(typed), p.queued)
		switch {
		case p.mode == "busy":
			// Whether type-ahead lands while the turn runs is the thing a
			// fix may change on purpose, so it is reported, not judged.
			b.TypeAheadDelivered, b.TypeAheadQueued = delivered, queued
			if sess.Status != "working" {
				b.Errors = append(b.Errors, fmt.Sprintf("%s: a busy Claude pane read %s, want working", p.id, sess.Status))
			}
		case p.mode == "working":
			if sess.Status != "working" {
				b.Errors = append(b.Errors, fmt.Sprintf("%s: a repainting spinner read %s, want working", p.id, sess.Status))
			}
		case p.mode == "dialog":
			if sess.Status != "waiting" {
				b.Errors = append(b.Errors, fmt.Sprintf("%s: an open permission dialog read %s, want waiting", p.id, sess.Status))
			}
		case p.mode == "idle":
			if sess.Status == "working" || sess.Status == "waiting" || sess.Status == "dead" {
				b.Errors = append(b.Errors, fmt.Sprintf("%s: a finished turn read %s", p.id, sess.Status))
			}
			if p.queued != "" {
				if delivered && queued == 0 {
					b.Delivered++
				} else {
					b.Queued++
					b.Errors = append(b.Errors, fmt.Sprintf("%s: queued message not delivered (typed=%v, still queued %d)", p.id, delivered, queued))
				}
			}
		}
		if p.adopted && sess.Status == "dead" {
			b.Errors = append(b.Errors, fmt.Sprintf("%s: a live adopted pane read dead", p.id))
		}
	}
	// A run whose focus view never opened measured a lighter board than
	// the one it reports.
	if focus && !focused {
		b.Errors = append(b.Errors, "the focus view did not open on "+fleet.focus.name)
	}
	return b
}

// buildPerfBoard builds the perf board against the module tree at root, or
// this module when root is empty.
func buildPerfBoard(t *testing.T, root string) string {
	t.Helper()
	if root == "" {
		root = ".."
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := buildModuleAt(perfBoardSource, abs, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// The livelock's shape: each pass starts a millisecond after the last ends.
// A healthy board's passes wait for the next tick, and a pass that began
// before the window counts only as the one before the first.
func TestBackToBackPctCountsPassesThatStartAsTheLastEnds(t *testing.T) {
	ms := int64(time.Millisecond)
	livelock := []span{{0, 400 * ms}, {401 * ms, 800 * ms}, {801 * ms, 1200 * ms}, {1201 * ms, 1600 * ms}}
	if got := backToBackPct(livelock, 100*ms, 2000*ms); got != 100 {
		t.Errorf("livelock = %v%%, want 100", got)
	}
	healthy := []span{{0, 700 * ms}, {2000 * ms, 2600 * ms}, {2650 * ms, 3000 * ms}, {4000 * ms, 4500 * ms}}
	if got := backToBackPct(healthy, 1000*ms, 5000*ms); got != 100.0/3 {
		t.Errorf("healthy = %v%%, want 33.3", got)
	}
	if got := backToBackPct(healthy, 5000*ms, 6000*ms); got != 0 {
		t.Errorf("empty window = %v%%, want 0", got)
	}
}
