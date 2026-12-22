package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

	_ "modernc.org/sqlite"
)

// fleetClaude is the claude tool as an operator's config writes it: the
// rules every capture is read against are what the board's per-pane cost
// is mostly made of, so a toy rule set would measure a cheaper board.
const fleetClaude = `
[tools.claude]
command = "claude"
session_id_flag = "--session-id"
status_source = "claude-hooks"
default_status = "idle"
activity_cutoff = "(?m)^❯"
turn_end = "^[✻✳✶✽✢·✦✧+*] \\S+ for \\d.*$"
chrome_line = "^\\s*[─q]{4,}.*$|^[\\s─q]*$|^\\s*✔ Update installed\\b.*$"
blocked_line = "Interrupted ·"
trailing_note = "^※"
busy_line = "^[✻✳✶✽✢·✦✧+*] (?:Waiting for \\d+ background agents? to finish|.*· \\d+ shells? still running)"
limit_line = "(?m)You've hit your .+limit"
rules = [
  { state = "waiting", pattern = "Enter to confirm" },
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*❯[ \\x{A0}]+\\d+\\." },
  { state = "working", pattern = "(?m)^[✻✳✶✽✢·✦✧+*] \\S+… \\(" },
  { state = "working", pattern = "esc to interrupt" },
  { state = "errored", pattern = "(?im)^\\s*error:" },
]
`

// TestFleetCostE2E holds a scratch board over a fleet the size of an
// operator's -- GATE_INBOX_E2E_FLEET_PANES stand-in Claude Code panes
// (default 60): a quarter mid-turn with a spinner repainting ten times a
// second, half resting with a message queued for them, a quarter on a
// permission dialog -- and reports what the board costs: its own CPU, the CPU
// of the tmux server it polls, and the tmux commands it forks and sends down
// its control client per second. It writes a CPU profile of the window and
// the command counts to GATE_INBOX_E2E_FLEET_OUT, then checks the board read
// every pane right and typed every queued message in (behaviour.txt), so a
// change made for cost is shown to keep the board's behaviour too.
// GATE_INBOX_E2E_FLEET_BIN measures a board built elsewhere, and
// GATE_INBOX_E2E_FLEET_CONFIG appends config, such as an extension's table.
//
//	GATE_INBOX_E2E_FLEET=1 [GATE_INBOX_E2E_FLEET_WINDOW=60s] \
//	  [GATE_INBOX_E2E_FLEET_OUT=<dir>] \
//	  go test ./app -run TestFleetCostE2E -timeout 30m -v
func TestFleetCostE2E(t *testing.T) {
	if os.Getenv("GATE_INBOX_E2E_FLEET") == "" {
		t.Skip("GATE_INBOX_E2E_FLEET unset")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("the board polls a tmux server")
	}
	window := time.Minute
	if v := os.Getenv("GATE_INBOX_E2E_FLEET_WINDOW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatal(err)
		}
		window = d
	}
	count := 60
	if v := os.Getenv("GATE_INBOX_E2E_FLEET_PANES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatal(err)
		}
		count = n
	}
	out := os.Getenv("GATE_INBOX_E2E_FLEET_OUT")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("testdata", "fleetagent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	bin := os.Getenv("GATE_INBOX_E2E_FLEET_BIN")
	if bin == "" {
		bin = buildBoard(t)
	}
	agents := tmuxtest.NewSocket("fleetcost")
	driver, err := tmux.NewWithSocket(agents)
	if err != nil {
		t.Fatal(err)
	}
	tmpdir := os.Getenv("TMUX_TMPDIR")
	t.Cleanup(func() { killTestServer(t, tmpdir, agents) })

	extra := ""
	if path := os.Getenv("GATE_INBOX_E2E_FLEET_CONFIG"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		extra = "\n" + string(raw)
	}
	env := fixtureHome(t, onlineProbe(t)+"tmux_socket = \""+agents+"\"\n"+fleetClaude+extra)
	home := envValue(env, "GATE_INBOX_HOME")
	db := filepath.Join(home, "state.db")
	skipWelcome(t, db)
	skipTmuxHint(t, db)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	working := 0
	var fleet []fleetPane
	var enqueue []func()
	for i := range count {
		mode := []string{"working", "idle", "idle", "dialog"}[i%4]
		if mode == "working" {
			working++
		}
		id := fmt.Sprintf("f1ee%04d", i)
		dir := t.TempDir()
		fleet = append(fleet, fleetPane{id: id, mode: mode, dir: dir})
		cmd := "FLEET_FANOUT=10 bash " + script + " " + mode + " " + dir + "; :"
		if err := driver.Create(id, dir, cmd, nil, 160, 50); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		t.Cleanup(func() {
			killPids(filepath.Join(dir, "fanout.pids"))
			_ = driver.Kill(id)
		})
		status := "idle"
		if mode == "working" {
			status = "working"
		}
		if mode == "idle" {
			// A message waiting for a resting pane is the board's
			// delivery path, timed against the same poll pass.
			enqueue = append(enqueue, func() {
				if _, _, err := st.Enqueue(store.InboxMessage{SessionID: id, SenderID: "fleet", SenderName: "fleet",
					Body: "fleet note for " + id, Fingerprint: "fleet note for " + id, SentAt: time.Now()}, store.DefaultInboxLimits); err != nil {
					t.Fatal(err)
				}
			})
		}
		if err := st.CreateSession(store.Session{ID: id, Name: "fleet " + mode + " " + id, Tool: "claude", Status: status, Cwd: dir, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, queue := range enqueue {
		queue()
	}
	st.Close()

	scratchHome := t.TempDir()
	env = boardEnv(env, scratchHome, filepath.Join(scratchHome, ".local", "share"))
	measureFleet(t, bin, env, tmpdir, agents, window, out, fmt.Sprintf("fleet: %d panes (%d working)", count, working))
	checkFleet(t, db, fleet, out)
}

type fleetPane struct{ id, mode, dir string }

// checkFleet is the behaviour half of the fleet run: what the board made of
// each stand-in once the window is over. A working spinner reads working, an
// open permission dialog reads waiting, and a resting pane has its queued
// message typed into it. It is written to behaviour.txt as well, so two
// builds' runs can be compared line for line.
func checkFleet(t *testing.T, db string, fleet []fleetPane, out string) {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var report strings.Builder
	for _, p := range fleet {
		sess, err := st.Get(p.id)
		if err != nil {
			t.Fatal(err)
		}
		queued, _ := st.QueuedCount(p.id)
		typed, _ := os.ReadFile(filepath.Join(p.dir, "typed.log"))
		delivered := strings.Contains(string(typed), "fleet note for "+p.id)
		fmt.Fprintf(&report, "%s %-7s status=%-8s queued=%d typed=%v\n", p.id, p.mode, sess.Status, queued, delivered)
		switch p.mode {
		case "working":
			if sess.Status != "working" {
				t.Errorf("%s: a repainting spinner read %s, want working", p.id, sess.Status)
			}
		case "dialog":
			if sess.Status != "waiting" {
				t.Errorf("%s: an open permission dialog read %s, want waiting", p.id, sess.Status)
			}
		case "idle":
			if sess.Status == "working" || sess.Status == "waiting" {
				t.Errorf("%s: a finished turn read %s", p.id, sess.Status)
			}
			if !delivered || queued != 0 {
				t.Errorf("%s: queued message not delivered (typed=%v, still queued %d)", p.id, delivered, queued)
			}
		}
	}
	_ = os.WriteFile(filepath.Join(out, "behaviour.txt"), []byte(report.String()), 0o644)
	t.Log("\n" + report.String())
}

func tmuxServerPID(t *testing.T, socketPath string) int {
	t.Helper()
	raw, err := exec.Command("tmux", "-S", socketPath, "display-message", "-p", "#{pid}").Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func fetchCounts(t *testing.T, base string) map[string]any {
	t.Helper()
	resp, err := http.Get(base + "/debug/tmux")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	counts := map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&counts); err != nil {
		t.Fatal(err)
	}
	return counts
}

// measureFleet starts bin as a board in a host tmux server of its own,
// lets it settle, and measures one window of it.
func measureFleet(t *testing.T, bin string, env []string, tmpdir, agents string, window time.Duration, out, label string) {
	t.Helper()
	port := freePort(t)
	host := tmuxtest.NewSocket("fleetcosthost")
	hostPath := hostSocket(t, tmpdir, host)
	cmd := exec.Command("tmux", "-S", hostPath, "new-session", "-d", "-s", "board", "-x", "200", "-y", "50", bin)
	cmd.Env = append(env, "GATE_INBOX_PPROF=127.0.0.1:"+port)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start the board: %v\n%s", err, msg)
	}
	t.Cleanup(func() { killTestServer(t, tmpdir, host) })
	pid := boardPID(t, hostPath, bin)
	serverPID := tmuxServerPID(t, filepath.Join(tmpdir, "tmux-"+strconv.Itoa(os.Getuid()), agents))

	settle := 45 * time.Second
	if v := os.Getenv("GATE_INBOX_E2E_FLEET_SETTLE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			settle = d
		}
	}
	time.Sleep(settle)
	base := "http://127.0.0.1:" + port
	countsBefore := fetchCounts(t, base)
	before, serverBefore := cpuSeconds(t, pid), cpuSeconds(t, serverPID)
	readBefore := readBytes(pid)
	start := time.Now()
	profile := make(chan []byte, 1)
	go func() {
		resp, err := http.Get(base + "/debug/pprof/profile?seconds=" + strconv.Itoa(int(window.Seconds())))
		if err != nil {
			profile <- nil
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		profile <- body
	}()
	time.Sleep(window)
	after, serverAfter := cpuSeconds(t, pid), cpuSeconds(t, serverPID)
	readAfter := readBytes(pid)
	elapsed := time.Since(start).Seconds()
	countsAfter := fetchCounts(t, base)
	if raw, err := json.MarshalIndent(countsAfter, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(out, "tmux-counts.json"), raw, 0o644)
	}
	if body := <-profile; len(body) > 0 {
		_ = os.WriteFile(filepath.Join(out, "board.pprof"), body, 0o644)
	}

	own := (after[0] - before[0]) / elapsed * 100
	kids := (after[1] - before[1]) / elapsed * 100
	server := (serverAfter[0] - serverBefore[0]) / elapsed * 100
	var report strings.Builder
	fmt.Fprintf(&report, "%s over %s\n", label, time.Duration(elapsed*float64(time.Second)).Round(time.Second))
	fmt.Fprintf(&report, "board own CPU: %.1f%% of one core; reaped children %.1f%%; agents' tmux server %.1f%%\n", own, kids, server)
	fmt.Fprintf(&report, "board reads: %.1f MB/s\n", float64(readAfter-readBefore)/elapsed/1e6)
	for _, kind := range []string{"exec", "control"} {
		fmt.Fprintf(&report, "%s: %.2f/s total\n", kind, float64(countsAfter[kind+"_total"].(float64)-countsBefore[kind+"_total"].(float64))/elapsed)
		rates := map[string]float64{}
		a, _ := countsAfter[kind].(map[string]any)
		b, _ := countsBefore[kind].(map[string]any)
		for verb, v := range a {
			prev, _ := b[verb].(float64)
			if d := v.(float64) - prev; d > 0 {
				rates[verb] = d / elapsed
			}
		}
		verbs := make([]string, 0, len(rates))
		for verb := range rates {
			verbs = append(verbs, verb)
		}
		sort.Slice(verbs, func(i, j int) bool { return rates[verbs[i]] > rates[verbs[j]] })
		for _, verb := range verbs {
			fmt.Fprintf(&report, "  %-24s %7.2f/s\n", verb, rates[verb])
		}
	}
	_ = os.WriteFile(filepath.Join(out, "report.txt"), []byte(report.String()), 0o644)
	t.Log("\n" + report.String())
}

// TestFleetReplayE2E is TestFleetCostE2E over a copy of an operator's own
// board: GATE_INBOX_E2E_FLEET_FROM names a state.db, which is copied and
// rewritten so that every row lives on a scratch tmux server, where each
// session that is not dead gets a stand-in pane. GATE_INBOX_E2E_FLEET_HOOKS
// copies a hooks directory beside it. Transcripts are read where they are
// (GATE_INBOX_E2E_FLEET_CLAUDE, the projects directory, symlinked into a
// scratch HOME) and GATE_INBOX_E2E_FLEET_OPENCODE names an OpenCode store
// that is copied. Every tool's launch command is the stand-in, so nothing
// the board revives or spawns is a real agent.
//
// Nothing here writes outside the test's own directories.
func TestFleetReplayE2E(t *testing.T) {
	from := os.Getenv("GATE_INBOX_E2E_FLEET_FROM")
	if from == "" {
		t.Skip("GATE_INBOX_E2E_FLEET_FROM unset")
	}
	window := time.Minute
	if v := os.Getenv("GATE_INBOX_E2E_FLEET_WINDOW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatal(err)
		}
		window = d
	}
	out := os.Getenv("GATE_INBOX_E2E_FLEET_OUT")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("testdata", "fleetagent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	bin := os.Getenv("GATE_INBOX_E2E_FLEET_BIN")
	if bin == "" {
		bin = buildBoard(t)
	}
	agents := tmuxtest.NewSocket("fleetreplay")
	driver, err := tmux.NewWithSocket(agents)
	if err != nil {
		t.Fatal(err)
	}
	tmpdir := os.Getenv("TMUX_TMPDIR")
	t.Cleanup(func() { killTestServer(t, tmpdir, agents) })

	stand := func(mode string) string { return "bash " + script + " " + mode + " " + t.TempDir() }
	tools := ""
	for _, name := range []string{"claude", "opencode", "codex", "omp", "pi", "terminal"} {
		tools += fmt.Sprintf("\n[tools.%s]\ncommand = %q\nresume_by_id_command = %q\nrevive_command = %q\n", name, stand("idle"), stand("idle"), stand("idle"))
	}
	env := fixtureHome(t, onlineProbe(t)+"tmux_socket = \""+agents+"\"\nhibernate_after = \"72h\"\n")
	home := envValue(env, "GATE_INBOX_HOME")
	// The claude rules belong in the same table as its stand-in command.
	raw, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	claudeRules := strings.TrimPrefix(strings.TrimSpace(fleetClaude), "[tools.claude]\ncommand = \"claude\"\n")
	tools = strings.Replace(tools, "[tools.claude]\n", "[tools.claude]\n"+claudeRules+"\n", 1)
	if extra := os.Getenv("GATE_INBOX_E2E_FLEET_CONFIG"); extra != "" {
		more, err := os.ReadFile(extra)
		if err != nil {
			t.Fatal(err)
		}
		tools += "\n" + string(more)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), append(raw, tools...), 0o644); err != nil {
		t.Fatal(err)
	}

	db := filepath.Join(home, "state.db")
	src, err := sql.Open("sqlite", "file:"+from+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`VACUUM INTO ?`, db); err != nil {
		t.Fatal(err)
	}
	src.Close()
	dst, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Exec(`UPDATE sessions SET tmux_socket = '', tmux_pane_id = ''`); err != nil {
		t.Fatal(err)
	}
	rows, err := dst.Query(`SELECT id, status FROM sessions WHERE archived = 0 AND status != 'dead'`)
	if err != nil {
		t.Fatal(err)
	}
	type live struct{ id, status string }
	var lives []live
	for rows.Next() {
		var l live
		if err := rows.Scan(&l.id, &l.status); err != nil {
			t.Fatal(err)
		}
		lives = append(lives, l)
	}
	rows.Close()
	dst.Close()
	skipWelcome(t, db)
	skipTmuxHint(t, db)

	working := 0
	for _, l := range lives {
		mode := "idle"
		if l.status == "working" || l.status == "background" {
			mode = "working"
			working++
		}
		dir := t.TempDir()
		cmd := "FLEET_FANOUT=10 bash " + script + " " + mode + " " + dir + "; :"
		if err := driver.Create(l.id, dir, cmd, nil, 160, 50); err != nil {
			t.Fatalf("create %s: %v", l.id, err)
		}
		t.Cleanup(func() {
			killPids(filepath.Join(dir, "fanout.pids"))
			_ = driver.Kill(l.id)
		})
	}

	if hooks := os.Getenv("GATE_INBOX_E2E_FLEET_HOOKS"); hooks != "" {
		if msg, err := exec.Command("cp", "-a", hooks, filepath.Join(home, "hooks")).CombinedOutput(); err != nil {
			t.Fatalf("copy hooks: %v\n%s", err, msg)
		}
	}
	scratchHome := t.TempDir()
	if projects := os.Getenv("GATE_INBOX_E2E_FLEET_CLAUDE"); projects != "" {
		if err := os.MkdirAll(filepath.Join(scratchHome, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(projects, filepath.Join(scratchHome, ".claude", "projects")); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(scratchHome, ".local", "share")
	if store := os.Getenv("GATE_INBOX_E2E_FLEET_OPENCODE"); store != "" {
		if err := os.MkdirAll(filepath.Join(data, "opencode"), 0o755); err != nil {
			t.Fatal(err)
		}
		if msg, err := exec.Command("cp", "--reflink=auto", store, filepath.Join(data, "opencode", "opencode.db")).CombinedOutput(); err != nil {
			t.Fatalf("copy opencode store: %v\n%s", err, msg)
		}
	}
	env = boardEnv(env, scratchHome, data)
	measureFleet(t, bin, env, tmpdir, agents, window, out, fmt.Sprintf("replay of %s: %d live panes (%d working)", from, len(lives), working))
}

// readBytes is everything the process has read through read(2) and pread(2),
// page cache included: /proc/<pid>/io's rchar.
func readBytes(pid int) int64 {
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "rchar: "); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return 0
}

// boardEnv is the environment a measured board runs in. The operator's shell
// holds their tokens: the board under test gets none of them, a scratch
// HOME, and an HTTP proxy that refuses every connection, so nothing it or an
// extension does (a Linear ticket, a pull request, a telemetry push) leaves
// the box.
func boardEnv(env []string, home, data string) []string {
	var kept []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "PATH", name == "TERM", name == "LANG", name == "USER", name == "SHELL",
			strings.HasPrefix(name, "LC_"), strings.HasPrefix(name, "TMUX_"), strings.HasPrefix(name, "GATE_INBOX_"):
			if !strings.Contains(name, "SECRET") && !strings.Contains(name, "KEY") && !strings.Contains(name, "TOKEN") {
				kept = append(kept, kv)
			}
		}
	}
	return append(kept, "HOME="+home, "XDG_DATA_HOME="+data, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9",
		"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "NO_PROXY=", "GH_TOKEN=", "GITHUB_TOKEN=")
}

// onlineProbe is the top-level config line that keeps a measured board
// online. boardEnv sends the board's HTTP through a proxy that refuses every
// connection, so its network probe fails, the board calls itself offline
// within a minute, and every queued message waits in the outbox from then
// on: the delivery paths a measured window exists to load go quiet. A probe
// target on loopback, which no proxy is asked about, keeps it online with
// nothing leaving the machine.
func onlineProbe(t *testing.T) string {
	t.Helper()
	online := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(online.Close)
	return "outbox_probe_targets = [\"" + online.URL + "\"]\n"
}
