package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/readyagent"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// readyStandIn is a Codex-kind tool that stands in for Codex: a pane that
// stays up and echoes what is typed into it.
const readyStandIn = "codex-standin"

func withReadyStandIn(t *testing.T, m *Model) {
	t.Helper()
	m.cfg.Tools[readyStandIn] = config.Tool{
		Command:       "sh -c 'cat" + soleWriter + "'",
		SessionStore:  "codex",
		DefaultStatus: status.Idle,
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	m.poller.tools = m.cfg.Tools
}

// warmReady starts a ready agent for dir the way the board's warmer does.
func warmReady(t *testing.T, m *Model, dir string) readyagent.Record {
	t.Helper()
	tool, ok := readyagent.LaunchTool(m.cfg, readyStandIn, false)
	if !ok {
		t.Fatal("stand-in tool missing")
	}
	settings, err := m.store.LaunchSettings()
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	spec := readyagent.Spec{Kind: readyagent.ToolCodex, Tool: readyStandIn, Dir: dir}
	in := readyagent.ContextInputs{Config: m.cfg, ConfigDir: m.hooks.ConfigDir(), Settings: settings, Home: home, Now: time.Now()}
	id := readyagent.NewID()
	plan, err := readyagent.Compose(m.hooks, readyStandIn, tool, spec, readyagent.Contributed(spec, id, ""), in, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := readyagent.Start(m.hooks, m.tmux, plan, 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.tmux.KillReady(plan.Record.ID); _ = m.tmux.Kill(plan.Record.ID) })
	return plan.Record
}

func spawnStandIn(t *testing.T, m *Model, dir, prompt string) string {
	t.Helper()
	id, err := m.spawnSessionWith(readyStandIn, "", "", "worker", dir, "", prompt, false, "", nil, skipPermissions{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(id) })
	return id
}

func assertReadyGone(t *testing.T, m *Model, rec readyagent.Record) {
	t.Helper()
	if m.tmux.ReadyExists(rec.ID) {
		t.Fatal("the ready pane outlived its claim")
	}
	if _, ok := readyagent.Peek(m.hooks.ConfigDir(), readyagent.ToolCodex); ok {
		t.Fatal("the ready agent is still claimable")
	}
	if readyagent.Claiming(m.hooks.ConfigDir(), rec.ID, time.Now()) {
		t.Fatal("the claim was never released")
	}
}

func TestALaunchTakesTheMatchingReadyAgent(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	if rows, _ := m.store.ListSessions(true); len(rows) != 0 {
		t.Fatalf("a ready agent filed %d board rows before any launch", len(rows))
	}

	id := spawnStandIn(t, m, dir, "survey the flaky tests")
	if id != rec.ID {
		t.Fatalf("launch got session %s, want the ready agent's %s", id, rec.ID)
	}
	if !m.tmux.Exists(id) {
		t.Fatal("the claimed pane is not a managed session")
	}
	assertReadyGone(t, m, rec)
	sess, err := m.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Cwd != dir || sess.Tool != readyStandIn {
		t.Fatalf("row = %+v", sess)
	}
	// Codex binds its conversation by the process's start, not the claim's.
	if !sess.LaunchTime().Equal(rec.CreatedAt) {
		t.Fatalf("row launch time = %v, want the ready agent's start %v", sess.LaunchTime(), rec.CreatedAt)
	}
	if !slices.ContainsFunc(sess.PendingInputs, func(input string) bool { return strings.HasSuffix(input, "survey the flaky tests") }) {
		t.Fatalf("the prompt is not queued for the ready agent: %q", sess.PendingInputs)
	}
	if _, ok := readyagent.Demand(m.hooks.ConfigDir(), readyagent.ToolCodex, time.Now()); !ok {
		t.Fatal("the launch recorded no demand for the next ready agent")
	}
}

func TestAMismatchedReadyAgentFallsBackToACleanColdStart(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	rec := warmReady(t, m, t.TempDir())
	other := t.TempDir()

	id := spawnStandIn(t, m, other, "task")
	if id == rec.ID {
		t.Fatal("a launch in another directory took the ready agent")
	}
	assertReadyGone(t, m, rec)
	if !m.tmux.Exists(id) {
		t.Fatal("the cold start opened no session")
	}
	if _, err := m.store.Get(rec.ID); err == nil {
		t.Fatal("the refused ready agent left a board row")
	}
	sess, err := m.store.Get(id)
	if err != nil || sess.Cwd != other {
		t.Fatalf("cold row = %+v, %v", sess, err)
	}
	if rows, _ := m.store.ListSessions(true); len(rows) != 1 {
		t.Fatalf("board holds %d rows after one launch, want 1", len(rows))
	}
}

func TestAReadyAgentWhoseFilesChangedIsNotTaken(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	// Codex reads AGENTS.md as it starts; the ready agent read none.
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := spawnStandIn(t, m, dir, "task")
	if id == rec.ID {
		t.Fatal("a launch took a ready agent that started before AGENTS.md existed")
	}
	assertReadyGone(t, m, rec)
}

func TestAReadyAgentWhoseCLIExitedIsNotTaken(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	// The launch script leaves a shell behind, so the pane outlives the CLI.
	if err := os.WriteFile(m.hooks.ExitFile(rec.ID), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id := spawnStandIn(t, m, dir, "task"); id == rec.ID {
		t.Fatal("a launch took a ready agent whose CLI had exited")
	}
	assertReadyGone(t, m, rec)
}

func TestAStaleReadyAgentIsNotTaken(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	rec.CreatedAt = time.Now().Add(-readyagent.TTL - time.Minute)
	if err := readyagent.Save(m.hooks.ConfigDir(), rec); err != nil {
		t.Fatal(err)
	}
	if id := spawnStandIn(t, m, dir, "task"); id == rec.ID {
		t.Fatal("a launch took a ready agent past its life")
	}
	assertReadyGone(t, m, rec)
}

func TestAStoredOffLeavesReadyAgentsUnclaimed(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	if err := m.store.SetSetting(store.ReadyAgentSetting, "off"); err != nil {
		t.Fatal(err)
	}
	if id := spawnStandIn(t, m, dir, "task"); id == rec.ID {
		t.Fatal("a launch claimed a ready agent with the setting off")
	}
}

func TestAProviderLaunchDoesNotTakeAReadyAgent(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir := t.TempDir()
	rec := warmReady(t, m, dir)
	claimed, ok := m.claimReadyAgent(m.cfg.Tools[readyStandIn])
	if !ok || claimed.ID != rec.ID {
		t.Fatal("claim failed")
	}
	took, err := m.launchReady(claimed, m.cfg.Tools[readyStandIn], readyLaunch{
		toolName: readyStandIn, provider: "other", row: func(launch.Plan) store.Session { return store.Session{} },
	})
	if took || err != nil {
		t.Fatalf("launchReady with a provider = %v, %v; want a silent refusal", took, err)
	}
	assertReadyGone(t, m, rec)
}

func TestTheAdoptScanSkipsReadyPanes(t *testing.T) {
	candidate := adopt.Candidate{Socket: tmux.DefaultSocket, PaneID: "%9", Session: "gi-ready-standin", Command: "codex"}
	if ok, _ := adoptable(candidate, "", map[string]bool{}, map[string]bool{}, nil); ok {
		t.Fatal("the adopt scan offered a ready agent nothing has claimed")
	}
}

// readyAgentSetting is store.ReadyAgentSetting for tests that do not import store.
const readyAgentSetting = store.ReadyAgentSetting

func TestReadyAgentToggleDefaultsOnAndSavingLeavesConfigInCharge(t *testing.T) {
	m := buildModel(t)
	off := false
	m.cfg.ReadyAgent.Enabled = &off
	m.openSettings()
	if m.settings.readyAgent {
		t.Fatal("the toggle reads on with [ready_agent] enabled = false")
	}
	m.persistExperiments()
	if choice := m.store.ReadyAgentChoice(); choice != "" {
		t.Fatalf("saving an untouched card stored %q over the config", choice)
	}
	m.cfg.ReadyAgent.Enabled = nil
	m.openSettings()
	if !m.settings.readyAgent {
		t.Fatal("the toggle reads off by default")
	}
	m.settings.readyAgent = false
	m.settings.touch(readyAgentSetting)
	m.persistExperiments()
	if m.store.ReadyAgentChoice() != "off" {
		t.Fatal("turning the toggle off stored no off")
	}
}

// spawnInstantStandIn launches the stand-in through the New Session card's
// one-key path in a group whose directory is dir, and returns the row it
// landed.
func spawnInstantStandIn(t *testing.T, m *Model, dir string) store.Session {
	t.Helper()
	if err := m.store.CreateGroup("work", dir); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectGroupRow(t, "work")
	updated, spawn := m.spawnInstant(readyStandIn)
	*m = *updated.(*Model)
	m.applyCmd(t, spawn)
	if m.errBar.text != "" {
		t.Fatalf("instant spawn refused: %s", m.errBar.text)
	}
	rows, err := m.store.ListSessions(true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("board holds %d rows after one launch (%v), want 1", len(rows), err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(rows[0].ID) })
	return rows[0]
}

func TestAnInstantLaunchTakesTheMatchingReadyAgent(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	dir, ok := resolveExistingDir("", t.TempDir())
	if !ok {
		t.Fatal("temp dir missing")
	}
	rec := warmReady(t, m, dir)

	sess := spawnInstantStandIn(t, m, dir)
	if sess.ID != rec.ID {
		t.Fatalf("instant launch got session %s, want the ready agent's %s", sess.ID, rec.ID)
	}
	if !m.tmux.Exists(sess.ID) {
		t.Fatal("the claimed pane is not a managed session")
	}
	assertReadyGone(t, m, rec)
	if _, ok := readyagent.Demand(m.hooks.ConfigDir(), readyagent.ToolCodex, time.Now()); !ok {
		t.Fatal("the instant launch recorded no demand for the next ready agent")
	}
}

func TestAnInstantLaunchElsewhereColdStartsAndEndsTheReadyAgent(t *testing.T) {
	m := buildModel(t)
	withReadyStandIn(t, m)
	rec := warmReady(t, m, t.TempDir())
	other, _ := resolveExistingDir("", t.TempDir())

	sess := spawnInstantStandIn(t, m, other)
	if sess.ID == rec.ID {
		t.Fatal("an instant launch in another directory took the ready agent")
	}
	if sess.Cwd != other || !m.tmux.Exists(sess.ID) {
		t.Fatalf("cold row = %+v", sess)
	}
	assertReadyGone(t, m, rec)
}

// The first ready agent the warmer leaves for an operator who never chose
// is announced once, with its cost and where to turn it off.
func TestTheFirstDefaultReadyAgentIsAnnouncedOnce(t *testing.T) {
	m := buildModel(t)
	m.noteReadyAgent()
	if m.errBar.text != "" {
		t.Fatalf("a notice with no ready agent waiting: %q", m.errBar.text)
	}
	rec := readyagent.Record{ID: "standin", Spec: readyagent.Spec{Kind: readyagent.ToolCodex}, CreatedAt: time.Now()}
	if err := readyagent.Save(m.hooks.ConfigDir(), rec); err != nil {
		t.Fatal(err)
	}
	m.noteReadyAgent()
	for _, want := range []string{"300 MB", "Ready agent turns it off"} {
		if !strings.Contains(m.errBar.text, want) {
			t.Fatalf("notice %q lacks %q", m.errBar.text, want)
		}
	}
	m.errBar.text = ""
	m.noteReadyAgent()
	if m.errBar.text != "" {
		t.Fatal("the notice was shown twice")
	}

	chose := buildModel(t)
	if err := chose.store.SetSetting(store.ReadyAgentSetting, "on"); err != nil {
		t.Fatal(err)
	}
	if err := readyagent.Save(chose.hooks.ConfigDir(), rec); err != nil {
		t.Fatal(err)
	}
	chose.noteReadyAgent()
	if chose.errBar.text != "" {
		t.Fatalf("a notice for an operator who turned it on: %q", chose.errBar.text)
	}
}
