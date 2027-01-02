package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/readyagent"
)

type warmerPanes struct{ live map[string]bool }

func (p *warmerPanes) CreateReady(id, cwd, command string, env map[string]string, width, height int) error {
	p.live[id] = true
	return nil
}
func (p *warmerPanes) KillReady(id string) (bool, error) {
	ended := p.live[id]
	delete(p.live, id)
	return ended, nil
}
func (p *warmerPanes) ReadyExists(id string) bool { return p.live[id] }
func (p *warmerPanes) ReadyIDs() ([]string, error) {
	var ids []string
	for id := range p.live {
		ids = append(ids, id)
	}
	return ids, nil
}

type warmerRig struct {
	w           *readyWarmer
	panes       *warmerPanes
	dir         string
	clock       time.Time
	stored      string
	memory      readyagent.Memory
	spare       bool
	starts      int
	failing     error
	sensitivity string
}

func newWarmerRig(t *testing.T) *warmerRig {
	t.Helper()
	// A launch is composed only for an installed CLI, and CI has no Codex.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if runtime.GOOS == "linux" {
		// Nothing here runs the command, so bubblewrap need not be installed.
		t.Cleanup(keyconfine.UseForTests(keyconfine.Bubblewrap, nil))
	}
	r := &warmerRig{
		panes:  &warmerPanes{live: map[string]bool{}},
		dir:    t.TempDir(),
		clock:  time.Now(),
		memory: readyagent.Memory{Percent: 40, OK: true},
		spare:  true,
	}
	cfg := config.Config{Tools: map[string]config.Tool{
		"codex": {Command: "codex", SessionStore: "codex"},
	}}
	r.w = &readyWarmer{
		cfg:      cfg,
		manager:  hooks.NewManager(r.dir),
		panes:    r.panes,
		choice:   func() string { return r.stored },
		overlap:  func() bool { return false },
		settings: func() (map[string]string, error) { return map[string]string{}, nil },
		sensitivity: func() string {
			return hibernateSensitivity(r.w.cfg, func(string) (string, error) { return r.sensitivity, nil })
		},
		paneSize: func() (int, int, error) { return 80, 24, nil },
		memory:   func() readyagent.Memory { return r.memory },
		spare:    func() bool { return r.spare },
		now:      func() time.Time { return r.clock },
		start: func(manager *hooks.Manager, panes readyagent.Panes, plan readyagent.Plan, width, height int) error {
			r.starts++
			if r.failing != nil {
				return r.failing
			}
			if err := panes.CreateReady(plan.Record.ID, plan.Record.Spec.Dir, plan.BaseCommand, nil, width, height); err != nil {
				return err
			}
			return readyagent.Save(manager.ConfigDir(), plan.Record)
		},
		cooldown: map[string]time.Time{},
	}
	return r
}

func (r *warmerRig) demand(t *testing.T, spec readyagent.Spec) {
	t.Helper()
	if err := readyagent.TouchDemand(r.dir, spec); err != nil {
		t.Fatal(err)
	}
}

func (r *warmerRig) ready() (readyagent.Record, bool) {
	return readyagent.Peek(r.dir, readyagent.ToolCodex)
}

func codexSpec(dir string) readyagent.Spec {
	return readyagent.Spec{Kind: readyagent.ToolCodex, Tool: "codex", Dir: dir}
}

func TestWarmerStartsNothingWithoutARecentLaunch(t *testing.T) {
	r := newWarmerRig(t)
	r.w.tick()
	if r.starts != 0 {
		t.Fatalf("started %d ready agents with no launch", r.starts)
	}
}

func TestWarmerKeepsOneWhileEveryGateHolds(t *testing.T) {
	r := newWarmerRig(t)
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	r.w.tick()
	if r.starts != 1 || len(r.panes.live) != 1 {
		t.Fatalf("starts = %d, panes = %d; want one of each", r.starts, len(r.panes.live))
	}
	if _, ok := r.ready(); !ok {
		t.Fatal("no record for the ready agent")
	}
}

func TestWarmerGates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*warmerRig)
	}{
		{"stored off", func(r *warmerRig) { r.stored = "off" }},
		{"config off", func(r *warmerRig) { off := false; r.w.cfg.ReadyAgent.Enabled = &off }},
		{"memory at the limit", func(r *warmerRig) { r.memory.Percent = 65 }},
		{"configured limit", func(r *warmerRig) { r.w.cfg.ReadyAgent.MemoryLimit = 30 }},
		{"memory pressure", func(r *warmerRig) { r.memory.Pressure = true }},
		{"memory unreadable", func(r *warmerRig) { r.memory.OK = false }},
		{"cpu busy", func(r *warmerRig) { r.spare = false }},
		{"high hibernation sensitivity", func(r *warmerRig) { r.w.cfg.HibernateSensitivity = "high"; r.memory.Percent = 56 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newWarmerRig(t)
			r.demand(t, codexSpec(t.TempDir()))
			c.setup(r)
			r.w.tick()
			if r.starts != 0 {
				t.Fatalf("started a ready agent with %s", c.name)
			}
		})
	}
}

func TestWarmerRetires(t *testing.T) {
	cases := []struct {
		name   string
		change func(*testing.T, *warmerRig)
	}{
		{"turned off", func(_ *testing.T, r *warmerRig) { r.stored = "off" }},
		{"memory stops being spare", func(_ *testing.T, r *warmerRig) { r.memory.Percent = 90 }},
		{"memory pressure", func(_ *testing.T, r *warmerRig) { r.memory.Pressure = true }},
		{"no launch in the window", func(_ *testing.T, r *warmerRig) { r.clock = r.clock.Add(readyagent.DemandWindow + time.Minute) }},
		{"past its life", func(t *testing.T, r *warmerRig) {
			r.clock = r.clock.Add(readyagent.TTL + time.Minute)
			r.spare = false // not replaced, so the retirement shows
			r.demand(t, mustReady(t, r).Spec)
		}},
		{"pane gone", func(t *testing.T, r *warmerRig) { r.spare = false; delete(r.panes.live, mustReady(t, r).ID) }},
		{"agent exited", func(t *testing.T, r *warmerRig) {
			r.spare = false
			exit := r.w.manager.ExitFile(mustReady(t, r).ID)
			if err := os.MkdirAll(filepath.Dir(exit), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exit, []byte("0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"an experiment changed", func(_ *testing.T, r *warmerRig) {
			r.spare = false
			r.w.settings = func() (map[string]string, error) {
				return map[string]string{"experimental_launch_overlap": "on"}, nil
			}
		}},
		{"settings unreadable", func(_ *testing.T, r *warmerRig) {
			r.spare = false
			r.w.settings = func() (map[string]string, error) { return nil, errors.New("locked") }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newWarmerRig(t)
			r.demand(t, codexSpec(t.TempDir()))
			r.w.tick()
			first := mustReady(t, r)
			c.change(t, r)
			r.w.tick()
			if r.panes.live[first.ID] {
				t.Fatalf("the ready agent outlived %s", c.name)
			}
			if rec, ok := r.ready(); ok && rec.ID == first.ID {
				t.Fatalf("the record outlived %s", c.name)
			}
		})
	}
}

func TestWarmerCoolsDownAfterItsAgentExits(t *testing.T) {
	r := newWarmerRig(t)
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	first := mustReady(t, r)
	exit := r.w.manager.ExitFile(first.ID)
	if err := os.MkdirAll(filepath.Dir(exit), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exit, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.clock = r.clock.Add(readyTick)
	r.w.tick()
	if _, ok := r.ready(); ok || r.starts != 1 {
		t.Fatalf("a CLI that exited was restarted at once (%d starts)", r.starts)
	}
	r.clock = r.clock.Add(readyCooldown + time.Second)
	r.w.tick()
	if r.starts != 2 {
		t.Fatalf("no new start after the cooldown (%d starts)", r.starts)
	}
}

func TestWarmerFollowsTheStoredHibernationSensitivity(t *testing.T) {
	r := newWarmerRig(t)
	r.memory = readyagent.Memory{Percent: 58, OK: true}
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	first := mustReady(t, r)
	// High trims from 60%, so its limit is 55%: 58% is no longer spare.
	r.sensitivity = "high"
	r.w.tick()
	if r.panes.live[first.ID] {
		t.Fatal("the ready agent outlived a switch to high sensitivity at 58% memory")
	}
}

func TestHibernateSensitivityMatchesTheSweep(t *testing.T) {
	cfg := config.Config{HibernateSensitivity: "low"}
	stored := func(value string, err error) func(string) (string, error) {
		return func(string) (string, error) { return value, err }
	}
	cases := []struct {
		name    string
		setting func(string) (string, error)
		want    string
	}{
		{"stored choice wins", stored("high", nil), "high"},
		{"unset follows the config", stored("", nil), "low"},
		{"unreadable is the strictest", stored("", errors.New("locked")), "high"},
	}
	for _, c := range cases {
		if got := hibernateSensitivity(cfg, c.setting); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWarmerReplacesOneForAnotherSpec(t *testing.T) {
	r := newWarmerRig(t)
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	first := mustReady(t, r)
	next := codexSpec(t.TempDir())
	r.demand(t, next)
	r.w.tick()
	rec := mustReady(t, r)
	if rec.ID == first.ID || rec.Spec != next || r.panes.live[first.ID] || len(r.panes.live) != 1 {
		t.Fatalf("after a launch for another directory: record %+v, panes %v", rec, r.panes.live)
	}
}

func TestWarmerCoolsDownAfterAFailedStart(t *testing.T) {
	r := newWarmerRig(t)
	r.demand(t, codexSpec(t.TempDir()))
	r.failing = errors.New("no")
	r.w.tick()
	r.w.tick()
	if r.starts != 1 {
		t.Fatalf("retried a failed start %d times inside the cooldown", r.starts-1)
	}
	r.failing = nil
	r.clock = r.clock.Add(readyCooldown)
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	if r.starts != 2 {
		t.Fatalf("starts after the cooldown = %d, want 2", r.starts)
	}
}

func TestWarmerSkipsAToolOfAnotherKind(t *testing.T) {
	r := newWarmerRig(t)
	// Demand recorded for a tool the config no longer has as Codex.
	r.w.cfg.Tools["codex"] = config.Tool{Command: "codex"}
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	if len(r.panes.live) != 0 {
		t.Fatal("started a ready agent for a tool that is not Codex")
	}
}

func TestWarmerEndsStrayPanes(t *testing.T) {
	r := newWarmerRig(t)
	r.panes.live["abcdef0123456789"] = true
	r.w.tick()
	if len(r.panes.live) != 0 {
		t.Fatal("a ready pane no record names survived a tick")
	}
}

func mustReady(t *testing.T, r *warmerRig) readyagent.Record {
	t.Helper()
	rec, ok := r.ready()
	if !ok {
		t.Fatal("no ready agent")
	}
	return rec
}

func TestWarmerWatchesTheCodexHomeTheAgentStartedWith(t *testing.T) {
	moved := t.TempDir()
	config := filepath.Join(moved, "config.toml")
	if err := os.WriteFile(config, []byte("model = \"a\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", moved)
	r := newWarmerRig(t)
	r.demand(t, codexSpec(t.TempDir()))
	r.w.tick()
	first := mustReady(t, r)
	if first.ConfigEnv["CODEX_HOME"] != moved {
		t.Fatalf("record keeps CODEX_HOME %q, want %q", first.ConfigEnv["CODEX_HOME"], moved)
	}
	// The board's own environment moving does not change what the agent read.
	t.Setenv("CODEX_HOME", t.TempDir())
	r.spare = false
	r.w.tick()
	if rec, ok := r.ready(); !ok || rec.ID != first.ID {
		t.Fatal("the warmer checked the board's CODEX_HOME, not the agent's")
	}
	if err := os.WriteFile(config, []byte("model = \"bb\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.w.tick()
	if r.panes.live[first.ID] {
		t.Fatal("an edit to the agent's moved config.toml kept it")
	}
}

func TestWarmerReadsTheCLIInsideTheKeyConfinement(t *testing.T) {
	r := newWarmerRig(t)
	moved := t.TempDir()
	config := filepath.Join(moved, "config.toml")
	if err := os.WriteFile(config, []byte("model = \"a\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := r.w.cfg.Tools["codex"]
	tool.Command = "env CODEX_HOME=" + moved + " codex"
	r.w.cfg.Tools["codex"] = tool
	spec := codexSpec(t.TempDir())
	composed, err := readyagent.Preview(r.w.manager, "codex", tool, tool.Command, spec, "e5e5e5e5", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(strings.TrimPrefix(composed.Command, "exec "), "env ") {
		t.Fatalf("the launch was not confined, so this test proves nothing: %s", composed.Command)
	}
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	r.demand(t, spec)
	r.w.tick()
	first := mustReady(t, r)
	if resolved, _ := filepath.EvalSymlinks(codex); first.CLI != resolved {
		t.Fatalf("record stamps CLI %q, want the Codex binary %q", first.CLI, resolved)
	}
	if first.ConfigEnv["CODEX_HOME"] != moved {
		t.Fatalf("record keeps CODEX_HOME %q, want the one inside the command, %q", first.ConfigEnv["CODEX_HOME"], moved)
	}
	r.spare = false
	r.w.tick()
	if rec, ok := r.ready(); !ok || rec.ID != first.ID {
		t.Fatal("an unchanged agent was retired")
	}
	if err := os.WriteFile(config, []byte("model = \"bb\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.w.tick()
	if r.panes.live[first.ID] {
		t.Fatal("an edit to the inner CODEX_HOME's config.toml kept the agent")
	}

	r.spare = true
	r.clock = r.clock.Add(readyCooldown + time.Second)
	r.w.tick()
	second := mustReady(t, r)
	r.spare = false
	if err := os.WriteFile(codex, []byte("#!/bin/sh\n# upgraded\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.w.tick()
	if r.panes.live[second.ID] {
		t.Fatal("replacing the Codex binary kept the agent")
	}
}
