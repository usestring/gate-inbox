package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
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
// (default 60), a third of them mid-turn with a spinner repainting ten times
// a second -- and reports what the board costs: its own CPU, the CPU of the
// tmux server it polls, and the tmux commands it forks and sends down its
// control client per second. It writes a CPU profile of the window and the
// command counts to GATE_INBOX_E2E_FLEET_OUT.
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

	env := fixtureHome(t, "tmux_socket = \""+agents+"\"\n"+fleetClaude)
	home := envValue(env, "GATE_INBOX_HOME")
	db := filepath.Join(home, "state.db")
	skipWelcome(t, db)
	skipTmuxHint(t, db)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	working := 0
	for i := range count {
		mode := "idle"
		if i%3 == 0 {
			mode = "working"
			working++
		}
		id := fmt.Sprintf("f1ee%04d", i)
		dir := t.TempDir()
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
		if err := st.CreateSession(store.Session{ID: id, Name: "fleet " + mode + " " + id, Tool: "claude", Status: status, Cwd: dir, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	measureFleet(t, bin, env, tmpdir, agents, window, out, fmt.Sprintf("fleet: %d panes (%d working)", count, working))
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
	elapsed := time.Since(start).Seconds()
	countsAfter := fetchCounts(t, base)
	if body := <-profile; len(body) > 0 {
		_ = os.WriteFile(filepath.Join(out, "board.pprof"), body, 0o644)
	}

	own := (after[0] - before[0]) / elapsed * 100
	kids := (after[1] - before[1]) / elapsed * 100
	server := (serverAfter[0] - serverBefore[0]) / elapsed * 100
	var report strings.Builder
	fmt.Fprintf(&report, "%s over %s\n", label, time.Duration(elapsed*float64(time.Second)).Round(time.Second))
	fmt.Fprintf(&report, "board own CPU: %.1f%% of one core; reaped children %.1f%%; agents' tmux server %.1f%%\n", own, kids, server)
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
	env := fixtureHome(t, "tmux_socket = \""+agents+"\"\nhibernate_after = \"72h\"\n")
	home := envValue(env, "GATE_INBOX_HOME")
	// The claude rules belong in the same table as its stand-in command.
	raw, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	claudeRules := strings.TrimPrefix(strings.TrimSpace(fleetClaude), "[tools.claude]\ncommand = \"claude\"\n")
	tools = strings.Replace(tools, "[tools.claude]\n", "[tools.claude]\n"+claudeRules+"\n", 1)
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
	env = append(env, "HOME="+scratchHome, "XDG_DATA_HOME="+data, "XDG_CONFIG_HOME="+filepath.Join(scratchHome, ".config"))
	measureFleet(t, bin, env, tmpdir, agents, window, out, fmt.Sprintf("replay of %s: %d live panes (%d working)", from, len(lives), working))
}
