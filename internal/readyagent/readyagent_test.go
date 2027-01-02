package readyagent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/opencode"
)

func testRecord(kind, id string, now time.Time) Record {
	return Record{ID: id, Spec: Spec{Kind: kind, Tool: kind, Dir: "/work"}, Fingerprint: "f", CreatedAt: now}
}

func TestDemandWindowMatchesOpenCodeStandby(t *testing.T) {
	if DemandWindow != opencode.StandbyDemandWindow {
		t.Fatalf("DemandWindow = %v, want OpenCode's %v", DemandWindow, opencode.StandbyDemandWindow)
	}
}

func TestClaimRaceHasOneWinner(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for round := range 20 {
		rec := testRecord(ToolClaude, NewID(), now)
		if err := Save(dir, rec); err != nil {
			t.Fatal(err)
		}
		var wins atomic.Int32
		var winner Record
		var mu sync.Mutex
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 16 {
			wg.Go(func() {
				<-start
				if got, ok := Claim(dir, ToolClaude, now); ok {
					if got.ID != rec.ID {
						t.Errorf("round %d: claimed %s, want %s", round, got.ID, rec.ID)
					}
					wins.Add(1)
					mu.Lock()
					winner = got
					mu.Unlock()
				}
			})
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("round %d: %d launches claimed one ready agent, want exactly 1", round, wins.Load())
		}
		if _, ok := Peek(dir, ToolClaude); ok {
			t.Fatalf("round %d: record still claimable after its claim", round)
		}
		Done(winner)
		if Claiming(dir, rec.ID, now) {
			t.Fatalf("round %d: Done left the winner's claim", round)
		}
	}
}

func TestClaimReturnsTheRecordItRenamed(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	first := testRecord(ToolCodex, "aaaa", now)
	if err := Save(dir, first); err != nil {
		t.Fatal(err)
	}
	// A record replaced between a claim's peek and its rename is the one won,
	// and its claim file is named for it.
	second := testRecord(ToolCodex, "bbbb", now)
	if err := Save(dir, second); err != nil {
		t.Fatal(err)
	}
	got, ok := Claim(dir, ToolCodex, now)
	if !ok || got.ID != "bbbb" {
		t.Fatalf("Claim = %+v, %v; want bbbb", got, ok)
	}
	if !Claiming(dir, "bbbb", now) {
		t.Fatal("claim not visible under the won id")
	}
	Done(got)
	if Claiming(dir, "bbbb", now) {
		t.Fatal("Done left the claim")
	}
}

func TestALateClaimNeverOverwritesAnEarlierOne(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := Save(dir, testRecord(ToolClaude, "aaaa", now)); err != nil {
		t.Fatal(err)
	}
	// Two launches peek aaaa. The first claims it; the warmer saves bbbb in
	// its place before the second renames. The second must win bbbb, and
	// the first's claim on aaaa must survive, or the sweep would end the
	// pane the first launch is taking.
	first, ok := claim(dir, ToolClaude, "aaaa", now)
	if !ok || first.ID != "aaaa" {
		t.Fatalf("first claim = %+v, %v; want aaaa", first, ok)
	}
	if err := Save(dir, testRecord(ToolClaude, "bbbb", now)); err != nil {
		t.Fatal(err)
	}
	second, ok := claim(dir, ToolClaude, "aaaa", now)
	if !ok || second.ID != "bbbb" {
		t.Fatalf("second claim = %+v, %v; want bbbb", second, ok)
	}
	if !Claiming(dir, "aaaa", now) || !Claiming(dir, "bbbb", now) {
		t.Fatal("a later claim removed an earlier one")
	}
	Done(first)
	if Claiming(dir, "aaaa", now) || !Claiming(dir, "bbbb", now) {
		t.Fatal("Done released the wrong claim")
	}
}

func TestClaimNothingAndKindsAreSeparate(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if _, ok := Claim(dir, ToolClaude, now); ok {
		t.Fatal("claimed from an empty directory")
	}
	if err := Save(dir, testRecord(ToolCodex, "cccc", now)); err != nil {
		t.Fatal(err)
	}
	if _, ok := Claim(dir, ToolClaude, now); ok {
		t.Fatal("a Claude launch claimed the Codex agent")
	}
	if _, ok := Claim(dir, ToolCodex, now); !ok {
		t.Fatal("the Codex launch did not claim the Codex agent")
	}
}

func TestClaimIgnoresCorruptRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ready-agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath(dir, ToolClaude), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Claim(dir, ToolClaude, time.Now()); ok {
		t.Fatal("claimed a corrupt record")
	}
}

func TestFresh(t *testing.T) {
	now := time.Now()
	if !testRecord(ToolClaude, "a", now.Add(-TTL+time.Second)).Fresh(now) {
		t.Fatal("record inside TTL is stale")
	}
	if testRecord(ToolClaude, "a", now.Add(-TTL)).Fresh(now) {
		t.Fatal("record at TTL is fresh")
	}
}

func TestForgetOnlyDropsTheNamedRecord(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := Save(dir, testRecord(ToolClaude, "new", now)); err != nil {
		t.Fatal(err)
	}
	Forget(dir, ToolClaude, "old")
	if !Recorded(dir, "new") {
		t.Fatal("Forget of another id dropped the record")
	}
	Forget(dir, ToolClaude, "new")
	if Recorded(dir, "new") {
		t.Fatal("Forget left the record")
	}
}

func TestSweepClaimsAfterGrace(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := Save(dir, testRecord(ToolClaude, "dead", now)); err != nil {
		t.Fatal(err)
	}
	rec, ok := Claim(dir, ToolClaude, now)
	if !ok {
		t.Fatal("claim failed")
	}
	SweepClaims(dir, now.Add(claimGrace-time.Second))
	if !Claiming(dir, "dead", now) {
		t.Fatal("swept a claim inside its grace")
	}
	// Chtimes set the claim's time to now; the sweep compares against it.
	SweepClaims(dir, now.Add(claimGrace))
	if _, err := os.Stat(rec.claim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim left by a dead launch survived the sweep: %v", err)
	}
}

func TestDemandWindow(t *testing.T) {
	dir := t.TempDir()
	spec := Spec{Kind: ToolCodex, Tool: "codex", Dir: "/work", Model: "m"}
	if _, ok := Demand(dir, ToolCodex, time.Now()); ok {
		t.Fatal("demand with no launch")
	}
	if err := TouchDemand(dir, spec); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	got, ok := Demand(dir, ToolCodex, now)
	if !ok || got != spec {
		t.Fatalf("Demand = %+v, %v; want %+v", got, ok, spec)
	}
	if _, ok := Demand(dir, ToolClaude, now); ok {
		t.Fatal("Codex demand counted for Claude")
	}
	if _, ok := Demand(dir, ToolCodex, now.Add(DemandWindow+time.Minute)); ok {
		t.Fatal("demand outlived the window")
	}
}

func TestResetRemovesEverything(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	_ = Save(dir, testRecord(ToolClaude, "a", now))
	_ = Save(dir, testRecord(ToolCodex, "b", now))
	_, _ = Claim(dir, ToolCodex, now)
	_ = TouchDemand(dir, Spec{Kind: ToolClaude})
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	if Recorded(dir, "a") || Claiming(dir, "b", now) {
		t.Fatal("Reset left a record or claim")
	}
	if _, ok := Demand(dir, ToolClaude, now); ok {
		t.Fatal("Reset left demand")
	}
	if err := Reset(dir); err != nil {
		t.Fatalf("Reset of nothing: %v", err)
	}
}

func TestEnabled(t *testing.T) {
	off, on := false, true
	cases := []struct {
		name   string
		cfg    *bool
		stored string
		want   bool
	}{
		{"default on", nil, "", true},
		{"config off", &off, "", false},
		{"config on", &on, "", true},
		{"stored off wins over config on", &on, "off", false},
		{"stored off wins over default", nil, "off", false},
		{"stored on wins over config off", &off, "on", true},
		{"unknown stored value falls to config", &off, "maybe", false},
	}
	for _, c := range cases {
		var cfg config.Config
		cfg.ReadyAgent.Enabled = c.cfg
		if got := Enabled(cfg, c.stored); got != c.want {
			t.Errorf("%s: Enabled = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMemoryLimitStaysUnderTrimStart(t *testing.T) {
	for _, trim := range []float64{60, 70, 80} {
		if got := MemoryLimit(0, trim); got != trim-limitMargin {
			t.Errorf("auto limit at trim %v = %v, want %v", trim, got, trim-limitMargin)
		}
		if got := MemoryLimit(95, trim); got >= trim {
			t.Errorf("configured 95 at trim %v = %v, must stay under trim start", trim, got)
		}
		if got := MemoryLimit(40, trim); got != 40 {
			t.Errorf("configured 40 at trim %v = %v, want 40", trim, got)
		}
		if got := MemoryLimit(-3, trim); got != trim-limitMargin {
			t.Errorf("negative limit at trim %v = %v, want auto", trim, got)
		}
	}
}

func TestMemoryAllows(t *testing.T) {
	cases := []struct {
		memory Memory
		want   bool
	}{
		{Memory{Percent: 50, OK: true}, true},
		{Memory{Percent: 65, OK: true}, false},
		{Memory{Percent: 70, OK: true}, false},
		{Memory{Percent: 50, OK: true, Pressure: true}, false},
		{Memory{Percent: 10, OK: false}, false},
	}
	for _, c := range cases {
		if got := MemoryAllows(c.memory, 65); got != c.want {
			t.Errorf("MemoryAllows(%+v, 65) = %v, want %v", c.memory, got, c.want)
		}
	}
}

func TestToolKind(t *testing.T) {
	cases := []struct {
		name string
		tool config.Tool
		want string
	}{
		{"claude with hooks", config.Tool{StatusSource: hooks.StatusSourceClaude, SessionIDFlag: "--session-id"}, ToolClaude},
		{"claude without a session id flag", config.Tool{StatusSource: hooks.StatusSourceClaude}, ""},
		{"codex", config.Tool{SessionStore: "codex"}, ToolCodex},
		{"shell", config.Tool{Shell: true, SessionStore: "codex"}, ""},
		{"other", config.Tool{SessionStore: "opencode"}, ""},
	}
	for _, c := range cases {
		if got := ToolKind(c.tool); got != c.want {
			t.Errorf("%s: ToolKind = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPreparedTypesThePrompt(t *testing.T) {
	if got := Prepared(config.Tool{PromptMode: "arg"}).PromptMode; got != "send" {
		t.Fatalf("PromptMode = %q, want send", got)
	}
}

func TestFingerprintChangesWithEachInput(t *testing.T) {
	tool := config.Tool{Command: "claude"}
	spec := Spec{Kind: ToolClaude, Tool: "claude", Dir: "/work", Model: "m", Effort: "high", Account: "a"}
	env := map[string]string{"A": "1", "TOKEN": "secret"}
	base := Fingerprint("claude", tool, spec, "claude --x", env, "ctx")
	if Fingerprint("claude", tool, spec, "claude --x", map[string]string{"TOKEN": "secret", "A": "1"}, "ctx") != base {
		t.Fatal("env order changed the fingerprint")
	}
	variants := map[string]string{
		"tool name":   Fingerprint("claude2", tool, spec, "claude --x", env, "ctx"),
		"tool config": Fingerprint("claude", config.Tool{Command: "claude --mcp-config x"}, spec, "claude --x", env, "ctx"),
		"command":     Fingerprint("claude", tool, spec, "claude --y", env, "ctx"),
		"env value":   Fingerprint("claude", tool, spec, "claude --x", map[string]string{"A": "1", "TOKEN": "other"}, "ctx"),
		"env key":     Fingerprint("claude", tool, spec, "claude --x", map[string]string{"A": "1"}, "ctx"),
		"context":     Fingerprint("claude", tool, spec, "claude --x", env, "ctx2"),
	}
	for field, change := range []func(*Spec){
		func(s *Spec) { s.Dir = "/other" },
		func(s *Spec) { s.Model = "n" },
		func(s *Spec) { s.Effort = "low" },
		func(s *Spec) { s.Account = "b" },
		func(s *Spec) { s.Skip = true },
	} {
		changed := spec
		change(&changed)
		variants["spec "+string(rune('a'+field))] = Fingerprint("claude", tool, changed, "claude --x", env, "ctx")
	}
	for name, got := range variants {
		if got == base {
			t.Errorf("changing the %s left the fingerprint unchanged", name)
		}
	}
	// The env-only ambiguity check: a value cannot bleed into the next key.
	if Fingerprint("c", tool, spec, "", map[string]string{"A": "1\nenv:B=1:2"}, "") ==
		Fingerprint("c", tool, spec, "", map[string]string{"A": "1", "B": "2"}, "") {
		t.Fatal("fingerprint fields are ambiguous")
	}
}

func TestConfigMarshals(t *testing.T) {
	// Context digests the whole configuration; one that cannot marshal would
	// digest to the same value for every configuration.
	cfg, err := config.LoadDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(cfg); err != nil {
		t.Fatalf("config does not marshal: %v", err)
	}
}

func TestContextChangesWithWhatAnAgentReads(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(home, "repo", "sub")
	gitDir := filepath.Join(home, "repo", ".git")
	for _, d := range []string{work, filepath.Join(gitDir, "refs", "heads"), filepath.Join(home, ".claude")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	write(filepath.Join(gitDir, "refs", "heads", "main"), "aaaa\n")
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.Local)
	spec := Spec{Kind: ToolClaude, Tool: "my-claude", Dir: work}
	in := ContextInputs{ConfigDir: filepath.Join(root, "cfg"), Settings: map[string]string{"experimental_launch_overlap": "off", "pane_size": "80x24"}, Home: home, Now: now, Env: map[string]string{}}
	base := Context(spec, in)
	if Context(spec, in) != base {
		t.Fatal("Context is not stable")
	}
	check := func(name string, mutate func()) {
		t.Helper()
		mutate()
		got := Context(spec, in)
		if got == base {
			t.Errorf("%s left the context unchanged", name)
		}
		base = got
	}
	// Watched by kind, whatever the tool is named.
	check("a CLAUDE.md in the launch directory", func() { write(filepath.Join(work, "CLAUDE.md"), "x") })
	check("a CLAUDE.md above it", func() { write(filepath.Join(home, "repo", "CLAUDE.md"), "y") })
	check("user settings", func() { write(filepath.Join(home, ".claude", "settings.json"), "{}") })
	check("a project .mcp.json", func() { write(filepath.Join(work, ".mcp.json"), "{}") })
	check("the checked-out commit", func() { write(filepath.Join(gitDir, "refs", "heads", "main"), "bbbb\n") })
	check("the index", func() { write(filepath.Join(gitDir, "index"), "i") })
	skill := filepath.Join(work, ".claude", "skills", "deploy", "SKILL.md")
	check("a new project skill", func() {
		_ = os.MkdirAll(filepath.Dir(skill), 0o755)
		write(skill, "one")
	})
	check("an edit inside an existing skill", func() {
		// Same size, so only the file's time tells; the directories above
		// it keep theirs.
		write(skill, "two")
		later := time.Now().Add(time.Hour)
		_ = os.Chtimes(skill, later, later)
	})
	rule := filepath.Join(home, ".claude", "rules", "style.md")
	check("a user rule", func() {
		_ = os.MkdirAll(filepath.Dir(rule), 0o755)
		write(rule, "a")
	})
	check("an edit to a user rule", func() { write(rule, "ab") })
	check("an experiment", func() { in.Settings = map[string]string{"experimental_launch_overlap": "on", "pane_size": "80x24"} })
	check("the account routing", func() {
		in.Settings = map[string]string{"experimental_launch_overlap": "on", "account_routing": "auto", "pane_size": "80x24"}
	})
	check("the date", func() { in.Now = now.Add(24 * time.Hour) })
	check("config.toml", func() {
		_ = os.MkdirAll(in.ConfigDir, 0o755)
		write(filepath.Join(in.ConfigDir, "config.toml"), "a = 1")
	})
	in.Settings = map[string]string{
		"experimental_launch_overlap": "on", "account_routing": "auto",
		"pane_size": "200x50", "poller_heartbeat": "2030-01-02T12:00:10", "sizing_holds": "[]",
	}
	if Context(spec, in) != base {
		t.Error("the board's bookkeeping changed the context")
	}
}

func TestCLIOf(t *testing.T) {
	sh, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Skip(err)
	}
	for _, command := range []string{"/bin/sh -c x", "FOO=1 exec env /bin/sh", `'/bin/sh' --flag`} {
		if got := CLIOf(command); got != sh {
			t.Errorf("CLIOf(%q) = %q, want %q", command, got, sh)
		}
	}
	if got := CLIOf("definitely-not-a-binary-xyz --x"); got != "" {
		t.Errorf("CLIOf(missing) = %q, want empty", got)
	}
}

type fakePanes struct {
	mu      sync.Mutex
	live    map[string]bool
	created []string
	killed  []string
	fail    error
	// stale is ids ReadyIDs still lists after a launch took their pane,
	// as a listing read just before the rename would.
	stale []string
}

func newFakePanes() *fakePanes { return &fakePanes{live: map[string]bool{}} }

func (f *fakePanes) CreateReady(id, cwd, command string, env map[string]string, width, height int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.live[id] = true
	f.created = append(f.created, id)
	return nil
}

func (f *fakePanes) KillReady(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ended := f.live[id]
	delete(f.live, id)
	f.killed = append(f.killed, id)
	return ended, nil
}

func (f *fakePanes) ReadyExists(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live[id]
}

func (f *fakePanes) ReadyIDs() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for id := range f.live {
		ids = append(ids, id)
	}
	ids = append(ids, f.stale...)
	slices.Sort(ids)
	return ids, nil
}

func sessionFiles(t *testing.T, manager *hooks.Manager, id string) {
	t.Helper()
	path := filepath.Join(manager.Dir(), id+".status")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStartFailureLeavesNothing(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	panes.fail = errors.New("tmux refused")
	plan := Plan{Record: testRecord(ToolCodex, "ffff", time.Now()), Tool: config.Tool{Command: "true"}, BaseCommand: "true"}
	plan.Record.Spec.Tool = "plain"
	plan.Record.Spec.Dir = t.TempDir()
	if err := Start(manager, panes, plan, 80, 24); err == nil {
		t.Fatal("Start succeeded with a failing pane")
	}
	if Recorded(manager.ConfigDir(), "ffff") {
		t.Fatal("a failed start left a claimable record")
	}
}

func TestStartRecordsLast(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	plan := Plan{Record: testRecord(ToolCodex, "eeee", time.Now()), Tool: config.Tool{Command: "true"}, BaseCommand: "true"}
	plan.Record.Spec.Tool = "plain"
	plan.Record.Spec.Dir = t.TempDir()
	if err := Start(manager, panes, plan, 80, 24); err != nil {
		t.Fatal(err)
	}
	if !panes.ReadyExists("eeee") || !Recorded(manager.ConfigDir(), "eeee") {
		t.Fatal("Start did not leave a pane and its record")
	}
	Discard(manager, panes, plan.Record)
	if panes.ReadyExists("eeee") || Recorded(manager.ConfigDir(), "eeee") {
		t.Fatal("Discard left the pane or record")
	}
}

func TestCleanupEndsEveryReadyAgent(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	now := time.Now()
	panes.live["a1a1a1a1"], panes.live["b2b2b2b2"] = true, true
	sessionFiles(t, manager, "a1a1a1a1")
	_ = Save(manager.ConfigDir(), testRecord(ToolClaude, "a1a1a1a1", now))
	_ = TouchDemand(manager.ConfigDir(), Spec{Kind: ToolClaude})
	if err := Cleanup(manager, panes, now); err != nil {
		t.Fatal(err)
	}
	if ids, _ := panes.ReadyIDs(); len(ids) != 0 {
		t.Fatalf("panes left after cleanup: %v", ids)
	}
	if Recorded(manager.ConfigDir(), "a1a1a1a1") {
		t.Fatal("record left after cleanup")
	}
	if _, err := os.Stat(filepath.Join(manager.Dir(), "a1a1a1a1.status")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session files left after cleanup: %v", err)
	}
	if _, ok := Demand(manager.ConfigDir(), ToolClaude, now); ok {
		t.Fatal("demand survived a board restart")
	}
}

func TestSweepStrayKeepsRecordedAndClaimed(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	now := time.Now()
	panes.live["kept"], panes.live["claimed"], panes.live["stray"] = true, true, true
	_ = Save(manager.ConfigDir(), testRecord(ToolClaude, "kept", now))
	_ = Save(manager.ConfigDir(), testRecord(ToolCodex, "claimed", now))
	if _, ok := Claim(manager.ConfigDir(), ToolCodex, now); !ok {
		t.Fatal("claim failed")
	}
	SweepStray(manager, panes, now)
	ids, _ := panes.ReadyIDs()
	if !slices.Equal(ids, []string{"claimed", "kept"}) {
		t.Fatalf("after sweep panes = %v, want claimed and kept", ids)
	}
	// A claim whose launch died is swept once its grace runs out.
	SweepStray(manager, panes, now.Add(claimGrace))
	ids, _ = panes.ReadyIDs()
	if !slices.Equal(ids, []string{"kept"}) {
		t.Fatalf("after grace panes = %v, want kept", ids)
	}
}

func TestRetireLeavesAnAgentALaunchClaimedFirst(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	now := time.Now()
	rec := testRecord(ToolCodex, "abcd1234", now)
	panes.live[rec.ID] = true
	if err := Save(manager.ConfigDir(), rec); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(manager.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	hookFile := filepath.Join(manager.Dir(), rec.ID+".status")
	if err := os.WriteFile(hookFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The warmer has read the record and decided to end it; a launch
	// claims it before the warmer acts.
	peeked, _ := Peek(manager.ConfigDir(), ToolCodex)
	claimed, ok := Claim(manager.ConfigDir(), ToolCodex, now)
	if !ok {
		t.Fatal("launch claim failed")
	}
	if Retire(manager, panes, peeked, now) {
		t.Fatal("Retire ended an agent a launch had claimed")
	}
	if !panes.ReadyExists(rec.ID) {
		t.Fatal("Retire killed the claimed pane")
	}
	if _, err := os.Stat(hookFile); err != nil {
		t.Fatalf("Retire removed the claimed session's hook files: %v", err)
	}
	if !Claiming(manager.ConfigDir(), rec.ID, now) {
		t.Fatal("Retire dropped the launch's claim")
	}
	Done(claimed)

	// Unclaimed, Retire ends it and everything it left.
	if err := Save(manager.ConfigDir(), rec); err != nil {
		t.Fatal(err)
	}
	if !Retire(manager, panes, rec, now) {
		t.Fatal("Retire did not end an unclaimed agent")
	}
	if panes.ReadyExists(rec.ID) || Recorded(manager.ConfigDir(), rec.ID) || Claiming(manager.ConfigDir(), rec.ID, now) {
		t.Fatal("Retire left the pane, record or claim")
	}
	if _, err := os.Stat(hookFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Retire left the hook files: %v", err)
	}
}

// A listing read just before a launch claimed, renamed and finished with a
// pane still names it. The sweep and the board's cleanup must leave the
// now-live session's files alone, since the kill by the ready name finds
// nothing.
func TestAStaleListingNeverRemovesATakenSessionsFiles(t *testing.T) {
	for name, end := range map[string]func(*hooks.Manager, *fakePanes, time.Time){
		"sweep":   func(m *hooks.Manager, p *fakePanes, now time.Time) { SweepStray(m, p, now) },
		"cleanup": func(m *hooks.Manager, p *fakePanes, now time.Time) { _ = Cleanup(m, p, now) },
	} {
		t.Run(name, func(t *testing.T) {
			manager := hooks.NewManager(t.TempDir())
			panes := newFakePanes()
			now := time.Now()
			_ = Save(manager.ConfigDir(), testRecord(ToolCodex, "d4d4d4d4", now))
			rec, ok := Claim(manager.ConfigDir(), ToolCodex, now)
			if !ok {
				t.Fatal("claim failed")
			}
			Done(rec)
			panes.stale = []string{"d4d4d4d4"}
			sessionFiles(t, manager, "d4d4d4d4")
			panes.live["c3c3c3c3"] = true
			sessionFiles(t, manager, "c3c3c3c3")
			end(manager, panes, now)
			if _, err := os.Stat(filepath.Join(manager.Dir(), "d4d4d4d4.status")); err != nil {
				t.Fatalf("a taken session's files went: %v", err)
			}
			if _, err := os.Stat(filepath.Join(manager.Dir(), "c3c3c3c3.status")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a stray pane's files stayed: %v", err)
			}
		})
	}
}

// A ready pane whose CLI exited still stands, at the shell its launch
// script drops to; the exit record is what shows the agent is gone.
func TestAliveNeedsTheAgentNotJustItsPane(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	panes.live["up"] = true
	if !Alive(manager, panes, "up") {
		t.Fatal("a running agent read as gone")
	}
	if Alive(manager, panes, "never") {
		t.Fatal("an agent with no pane read as alive")
	}
	if err := os.MkdirAll(manager.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.ExitFile("up"), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Alive(manager, panes, "up") {
		t.Fatal("an agent whose CLI exited read as alive")
	}
}

func TestContextReadsOnlyWhatAStartTakesFromClaudeState(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(home, "repo")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, ".claude.json")
	writeState := func(doc map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(state, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	doc := map[string]any{
		"numStartups": 1,
		"mcpServers":  map[string]any{"a": map[string]any{"command": "a"}},
		"projects":    map[string]any{work: map[string]any{"allowedTools": []string{}, "lastCost": 1}},
	}
	writeState(doc)
	spec := Spec{Kind: ToolClaude, Tool: "claude", Dir: work}
	in := ContextInputs{ConfigDir: filepath.Join(root, "cfg"), Home: home, Now: time.Now(), Env: map[string]string{}}
	base := Context(spec, in)

	doc["numStartups"] = 2
	doc["tipsHistory"] = map[string]any{"x": 3}
	doc["projects"] = map[string]any{work: map[string]any{"allowedTools": []string{}, "lastCost": 2}}
	writeState(doc)
	if Context(spec, in) != base {
		t.Fatal("churn Claude writes on every start changed the context")
	}

	edits := []struct {
		name   string
		mutate func()
	}{
		{"the user's MCP servers", func() { doc["mcpServers"] = map[string]any{"b": map[string]any{"command": "b"}} }},
		{"the project's allowed tools", func() {
			doc["projects"] = map[string]any{work: map[string]any{"allowedTools": []string{"Bash"}}}
		}},
		{"the project's MCP servers", func() {
			doc["projects"] = map[string]any{work: map[string]any{"allowedTools": []string{"Bash"}, "mcpServers": map[string]any{"c": map[string]any{"command": "c"}}}}
		}},
	}
	for _, edit := range edits {
		edit.mutate()
		writeState(doc)
		got := Context(spec, in)
		if got == base {
			t.Errorf("an edit to %s left the context unchanged", edit.name)
		}
		base = got
	}
}

func TestContextWatchesTheConfigFolderTheLaunchSets(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(home, "repo")
	moved := filepath.Join(root, "account")
	for _, d := range []string{work, moved} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		kind, key, file string
	}{
		{ToolClaude, "CLAUDE_CONFIG_DIR", "settings.json"},
		{ToolClaude, "CLAUDE_CONFIG_DIR", ".claude.json"},
		{ToolCodex, "CODEX_HOME", "config.toml"},
	} {
		env := ConfigEnv("", map[string]string{tc.key: moved})
		spec := Spec{Kind: tc.kind, Tool: tc.kind, Dir: work}
		in := ContextInputs{ConfigDir: filepath.Join(root, "cfg"), Home: home, Now: time.Now(), Env: env}
		base := Context(spec, in)
		body := "a = 1\n"
		if filepath.Ext(tc.file) == ".json" {
			body = `{"mcpServers":{"x":{"command":"x"}}}`
		}
		if err := os.WriteFile(filepath.Join(moved, tc.file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if Context(spec, in) == base {
			t.Errorf("%s under a moved %s left the context unchanged", tc.file, tc.key)
		}
	}
}

func TestConfigEnvTakesALeadingAssignmentOverTheEnvironment(t *testing.T) {
	got := ConfigEnv("CODEX_HOME='/b' exec codex --x CLAUDE_CONFIG_DIR=/no", map[string]string{"CODEX_HOME": "/a", "OTHER": "1"})
	if len(got) != 1 || got["CODEX_HOME"] != "/b" {
		t.Fatalf("ConfigEnv = %v, want only CODEX_HOME=/b", got)
	}
}

func TestStartRecordsTheFingerprintAClaimSees(t *testing.T) {
	manager := hooks.NewManager(t.TempDir())
	panes := newFakePanes()
	tool := config.Tool{
		Command: "true", StatusSource: hooks.StatusSourceClaude, SessionIDFlag: "--session-id",
		DefaultCompactWindow: 200000,
	}
	spec := Spec{Kind: ToolClaude, Tool: "compacting", Dir: t.TempDir()}
	home := t.TempDir()
	in := ContextInputs{ConfigDir: manager.ConfigDir(), Home: home, Now: time.Now(), Env: map[string]string{}}
	id, agentSessionID := "f6f6f6f6", "00000000-0000-4000-8000-000000000001"
	contributed := Contributed(spec, id, agentSessionID)
	plan, err := Compose(manager, spec.Tool, tool, spec, contributed, in, id, agentSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := Start(manager, panes, plan, 80, 24); err != nil {
		t.Fatal(err)
	}
	rec, ok := Peek(manager.ConfigDir(), ToolClaude)
	if !ok {
		t.Fatal("no record")
	}
	composed, err := Preview(manager, spec.Tool, tool, plan.BaseCommand, spec, id, contributed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(composed.Command, id) {
		t.Fatalf("the claim's command does not name the session's own settings, so this test proves nothing: %s", composed.Command)
	}
	if got := Fingerprint(spec.Tool, tool, spec, composed.Command, composed.Env, rec.Context); got != rec.Fingerprint {
		t.Fatal("a claim composes a different fingerprint from the one Start recorded")
	}
}
