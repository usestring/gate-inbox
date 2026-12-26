package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// seedMigrateSource puts a claude row with a transcript on disk on the
// board, and points the migration at the fixture home holding it.
func seedMigrateSource(t *testing.T, m *Model) (store.Session, string) {
	t.Helper()
	claudeHome := t.TempDir()
	prev := migrateRoots
	migrateRoots = func() migrate.Roots { return migrate.Roots{ClaudeHome: claudeHome, CodexRoot: t.TempDir()} }
	t.Cleanup(func() { migrateRoots = prev })

	dir := t.TempDir()
	source := store.Session{
		ID:             "migrate-source",
		Name:           "source",
		Tool:           "claude",
		Cwd:            dir,
		Group:          "work",
		Status:         status.Idle,
		AgentSessionID: "conv-abc",
	}
	if err := m.store.CreateGroup("work", dir); err != nil {
		t.Fatal(err)
	}
	if err := m.store.CreateSession(source); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(claudeHome, "projects", "any-project", "conv-abc.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	return source, transcript
}

func TestMigrateKeyIncludesSameToolAndFollowsItInTheName(t *testing.T) {
	m := buildModel(t)
	source, transcript := seedMigrateSource(t, m)
	m.cfg.Tools["codex"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}
	m.cfg.Tools["gemini"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}

	bindTestKey(t, m, keymap.Migrate, "M")
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'M', Text: "M", Mod: tea.ModShift})
	m = updated.(*Model)
	if m.mode != modeMigrate || m.migrate.source.ID != source.ID {
		t.Fatalf("mode = %v, source = %q, err = %q", m.mode, m.migrate.source.ID, m.errBar.text)
	}
	if m.migrate.transcript.Path != transcript {
		t.Fatalf("transcript = %+v", m.migrate.transcript)
	}
	if got := m.migrateTool(); got != "claude" || m.migrate.name.Value() != "source-claude" || m.migrateOnAuto() {
		t.Fatalf("without a chooser opened on %q named %q", got, m.migrate.name.Value())
	}
	m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.migrateTool(); got != "codex" || m.migrate.name.Value() != "source-codex" {
		t.Fatalf("after tab: %q named %q", got, m.migrate.name.Value())
	}
	// A name the operator typed is theirs; the tool no longer rewrites it.
	m.migrate.name.SetValue("payments-take-two")
	m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if got := m.migrateTool(); got != "claude" || m.migrate.name.Value() != "payments-take-two" {
		t.Fatalf("after shift+tab: %q named %q", got, m.migrate.name.Value())
	}
	view := m.viewMigrate()
	for _, want := range []string{"Migrate Session", "source", "claude", filepath.Base(transcript)} {
		if !strings.Contains(view, want) {
			t.Fatalf("card lacks %q:\n%s", want, view)
		}
	}
	updated, _ = m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m = updated.(*Model); m.mode != modeList {
		t.Fatalf("esc left mode %v", m.mode)
	}
}

// With a tool chooser the card opens on auto, which names the CLI and the
// reason the chooser gives and follows the pick in the name; tab still
// reaches every CLI.
func TestMigrateCardOpensOnAutoWithAChooser(t *testing.T) {
	m := buildModel(t)
	seedMigrateSource(t, m)
	m.cfg.Tools["codex"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}
	pick, pickErr := "codex", error(nil)
	useExplainingChooser(t, "codex has the most quota left", func(extension.ToolRequest) (string, error) { return pick, pickErr })

	cmd := m.openMigrate()
	if m.mode != modeMigrate || m.migrate.toolNames[0] != migrateAuto || !m.migrateOnAuto() {
		t.Fatalf("mode = %v, targets = %v, index = %d", m.mode, m.migrate.toolNames, m.migrate.toolIndex)
	}
	if m.migrate.name.Value() != "source-auto" {
		t.Fatalf("name before the chooser answered = %q", m.migrate.name.Value())
	}
	if cmd == nil {
		t.Fatal("the card did not ask the chooser")
	}
	m.update(cmd())
	if got := m.migrateTool(); got != "codex" || m.migrate.name.Value() != "source-codex" {
		t.Fatalf("auto resolved to %q named %q", got, m.migrate.name.Value())
	}
	view := m.viewMigrate()
	for _, want := range []string{"auto", "→ codex", "codex has the most quota left"} {
		if !strings.Contains(view, want) {
			t.Fatalf("card lacks %q:\n%s", want, view)
		}
	}
	m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.migrateTool(); got != "claude" || m.migrate.name.Value() != "source-claude" {
		t.Fatalf("after tab: %q named %q", got, m.migrate.name.Value())
	}

	// Enter on auto asks again, and a chooser that picks nothing leaves the
	// card open for the operator to choose.
	m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	pick, pickErr = "", errNoChoice
	m.migrate.autoActive = map[string]int{"codex": 9}
	_, cmd = m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter on auto did not ask the chooser")
	}
	m.update(cmd())
	if m.mode != modeMigrate || !strings.Contains(m.errBar.text, "no CLI chosen") {
		t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
	}
	if view := m.viewMigrate(); !strings.Contains(view, "no pick") {
		t.Fatalf("card still waits on the chooser:\n%s", view)
	}
}

func TestMigrateLaunchesOnTheTranscript(t *testing.T) {
	for _, target := range []string{"claude", "codex"} {
		t.Run(target, func(t *testing.T) { testMigrateLaunch(t, target) })
	}
}

func testMigrateLaunch(t *testing.T, target string) {
	t.Helper()
	m := buildModel(t)
	source, transcript := seedMigrateSource(t, m)
	child := store.Session{ID: "migrate-child", Name: "helper", Tool: "claude", Cwd: source.Cwd, Status: status.Finished, ParentID: source.ID}
	if err := m.store.CreateSession(child); err != nil {
		t.Fatal(err)
	}
	promptFile := filepath.Join(t.TempDir(), "prompt")
	// The prompt rides the command line as its last argument, so the tool
	// writes what it was handed and then sits, as an agent would.
	m.cfg.Tools[target] = config.Tool{
		Command:       "sh -c 'printf %s \"$1\" > " + tmux.ShellQuote(promptFile) + "; exec cat' sh",
		DefaultStatus: status.Idle,
	}

	m.openMigrate()
	if target == "codex" {
		m.cycleMigrateTool(1)
	}
	if m.mode != modeMigrate {
		t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
	}
	updated, cmd := m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	if m.mode != modeFocus || m.errBar.text != "" {
		t.Fatalf("after migrate: mode=%v err=%q", m.mode, m.errBar.text)
	}
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)

	var moved store.Session
	for _, sess := range m.sessionRows() {
		if sess.Name == "source-"+target {
			moved = sess
		}
	}
	if moved.ID == "" {
		t.Fatal("migrated session not found")
	}
	if moved.Tool != target || moved.Cwd != source.Cwd || moved.Group != source.Group {
		t.Fatalf("moved = %+v, source = %+v", moved, source)
	}
	if moved.ID == source.ID || moved.AgentSessionID == source.AgentSessionID {
		t.Fatalf("migration did not create a fresh session: %+v", moved)
	}
	if moved.NameSource != store.SourceUser {
		t.Fatalf("name source = %q", moved.NameSource)
	}
	// Only an account switch retires the source; the migrate card leaves it
	// on the board with its children.
	kept, err := m.store.Get(source.ID)
	if err != nil || kept.Tool != "claude" || kept.Archived {
		t.Fatalf("source after migrate = %+v, err %v", kept, err)
	}
	if child, err := m.store.Get("migrate-child"); err != nil || child.ParentID != source.ID {
		t.Fatalf("child after migrate = %+v, err %v", child, err)
	}
	if !store.Linked(kept, moved) {
		t.Fatalf("migration sessions are not linked: %+v, %+v", kept, moved)
	}

	deadline := time.Now().Add(3 * time.Second)
	var raw []byte
	for time.Now().Before(deadline) {
		if raw, err = os.ReadFile(promptFile); err == nil && len(raw) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(raw)
	for _, want := range []string{transcript, "ran on claude", `"source" (id migrate-source)`, "continue the work"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("launch prompt lacks %q:\n%s", want, prompt)
		}
	}
	// The source pane is not up on this board, so the new agent is not sent
	// to ask a session that cannot answer.
	if strings.Contains(prompt, "still running") {
		t.Fatalf("a dead source was offered for questions:\n%s", prompt)
	}
}

// A provider session migrated on the card to the same CLI runs on that
// provider and model, its pane pointed at the provider's endpoint.
func TestMigrateCardKeepsTheSourcesProviderAndModel(t *testing.T) {
	m := buildModel(t)
	setForkProxy(t, m, "anthropic")
	source, _ := seedMigrateSource(t, m)
	if err := m.store.SetLaunchTarget(source.ID, "proxy", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	out := filepath.Join(t.TempDir(), "launch")
	m.cfg.Tools["claude"] = config.Tool{
		Command:       `sh -c 'printf "%s\n" "base=$ANTHROPIC_BASE_URL" "$@" > ` + tmux.ShellQuote(out) + `; exec cat' sh`,
		ModelFlag:     "--model",
		DefaultStatus: status.Idle,
	}
	moved := migrateOnCard(t, m, source.ID, "claude")
	if moved.Provider != "proxy" || moved.Model != "glm-5" || moved.Account != "" {
		t.Fatalf("migration on provider %q model %q account %q; want the source's proxy and glm-5", moved.Provider, moved.Model, moved.Account)
	}
	var err error
	deadline := time.Now().Add(5 * time.Second)
	var raw []byte
	for time.Now().Before(deadline) {
		if raw, err = os.ReadFile(out); err == nil && strings.Contains(string(raw), "--model") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 || lines[0] != "base=https://proxy.example" || !strings.Contains(string(raw), "--model\nglm-5\n") {
		t.Fatalf("migrated pane saw %q; want the provider's endpoint and --model glm-5", lines)
	}
}

// migrateOnCard migrates the selected row to toolName on the card and
// returns the new row.
func migrateOnCard(t *testing.T, m *Model, sourceID, toolName string) store.Session {
	t.Helper()
	m.openMigrate()
	for range m.migrate.toolNames {
		if m.migrateTool() == toolName {
			break
		}
		m.cycleMigrateTool(1)
	}
	if m.mode != modeMigrate || m.migrateTool() != toolName {
		t.Fatalf("mode = %v on %q, err = %q", m.mode, m.migrateTool(), m.errBar.text)
	}
	updated, cmd := m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	if m.mode != modeFocus || m.errBar.text != "" {
		t.Fatalf("after migrate: mode=%v err=%q", m.mode, m.errBar.text)
	}
	m.applyCmd(t, cmd)
	m.leaveFocusForFixture(t)
	// The source's own row names itself as its migration's root, so the
	// new row is the other one.
	for _, row := range m.sessionRows() {
		if row.ID != sourceID && row.MigrationID == sourceID {
			stored, err := m.store.Get(row.ID)
			if err != nil {
				t.Fatal(err)
			}
			return stored
		}
	}
	t.Fatal("migrated session not found")
	return store.Session{}
}

// A provider that no longer keeps the source is not carried, and the model
// only it served does not follow the session onto the own login: claude
// would start on its own login asking for glm-5.
func TestMigrateCardLeavingTheProviderDropsItsModel(t *testing.T) {
	m := buildModel(t)
	setForkProxy(t, m, "anthropic")
	t.Cleanup(providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{forkReleasingKeeper{}} }))
	source, _ := seedMigrateSource(t, m)
	if err := m.store.SetLaunchTarget(source.ID, "proxy", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	m.cfg.Tools["claude"] = config.Tool{Command: "cat", ModelFlag: "--model", DefaultStatus: status.Idle}
	moved := migrateOnCard(t, m, source.ID, "claude")
	if moved.Provider != "" || moved.Model != "" {
		t.Fatalf("migration on provider %q model %q; want the own login on its default model", moved.Provider, moved.Model)
	}
}

// A model pinned for one CLI means nothing to another, so the card moves a
// session to another CLI on that CLI's default, as the engine's migration
// does (migrate.CarriedModel).
func TestMigrateCardToAnotherCLIDropsTheModel(t *testing.T) {
	m := buildModel(t)
	source, _ := seedMigrateSource(t, m)
	if err := m.store.SetLaunchTarget(source.ID, "", "", "claude-opus-5-5"); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	m.cfg.Tools["codex"] = config.Tool{Command: "cat", ModelFlag: "--model", DefaultStatus: status.Idle}
	if moved := migrateOnCard(t, m, source.ID, "codex"); moved.Model != "" {
		t.Fatalf("migration to codex on model %q; want codex's default", moved.Model)
	}
}

// The card opens on "<source>-<tool>", which nobody typed. Moved on as
// proposed, a source still on a placeholder keeps one the title pass may
// replace; only a name the operator typed into the card is theirs.
func TestMigrateCardTellsTheProposedNameFromATypedOne(t *testing.T) {
	for _, tc := range []struct {
		name, typed, want string
	}{
		{"proposed", "", store.SourceDerived},
		{"typed", "payments", store.SourceUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			source, _ := seedMigrateSource(t, m)
			if err := m.store.RenameSessionAs(source.ID, source.Name, store.SourceDerived); err != nil {
				t.Fatal(err)
			}
			m.cfg.Tools["claude"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}
			m.openMigrate()
			if m.mode != modeMigrate {
				t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
			}
			if tc.typed != "" {
				m.migrate.name.SetValue(tc.typed)
			}
			updated, cmd := m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = updated.(*Model)
			if m.errBar.text != "" {
				t.Fatalf("after migrate: err=%q", m.errBar.text)
			}
			m.applyCmd(t, cmd)
			m.leaveFocusForFixture(t)
			var moved store.Session
			rows, err := m.store.ListSessions(true)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.MigrationID == source.ID {
					moved = row
				}
			}
			if moved.ID == "" || moved.NameSource != tc.want {
				t.Fatalf("moved = %+v, want name source %q", moved, tc.want)
			}
			if tc.typed == "" && moved.Name != "source-claude" {
				t.Fatalf("proposed name = %q", moved.Name)
			}
		})
	}
}

func TestMigrateRequiresTranscriptButAllowsOnlyCurrentTool(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("work", dir); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "fresh", dir, "work")
	m.selectSessionRow(t, "fresh")
	m.openMigrate()
	if m.mode != modeList || !strings.Contains(m.errBar.text, "no captured conversation id") {
		t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
	}

	seedMigrateSource(t, m)
	for name := range m.cfg.Tools {
		if name != "claude" && !m.cfg.Tools[name].Shell {
			delete(m.cfg.Tools, name)
		}
	}
	m.openMigrate()
	if m.mode != modeMigrate || m.migrateTool() != "claude" || len(m.migrate.toolNames) != 1 {
		t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
	}
}

// A source handed to a successor while its card was open is refused at
// submit, before anything launches, and the board names the successor. The
// card used to launch first and only find out when handing children over,
// leaving a second copy running beside the successor.
func TestMigrateRefusesASourceReplacedWhileTheCardWasOpen(t *testing.T) {
	for _, switching := range []bool{false, true} {
		name, verb := "migrate card", "migrate"
		if switching {
			name, verb = "switch-account card", "switch"
		}
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			source, _ := seedMigrateSource(t, m)
			m.openMigrate()
			if m.mode != modeMigrate {
				t.Fatalf("mode = %v, err = %q", m.mode, m.errBar.text)
			}
			if switching {
				account := "ALICE1"
				m.migrate.account = &account
			}
			successor := store.Session{ID: "migrate-successor", Name: "source-claude", Tool: "claude", Cwd: source.Cwd, Group: source.Group, Status: status.Idle}
			if err := m.store.CreateSession(successor); err != nil {
				t.Fatal(err)
			}
			if err := m.store.CompleteMigration(source.ID, successor.ID); err != nil {
				t.Fatal(err)
			}
			before, err := m.store.ListSessions(true)
			if err != nil {
				t.Fatal(err)
			}

			updated, _ := m.handleMigrateKey(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = updated.(*Model)
			want := "already replaced by migrate-successor; " + verb + " migrate-successor instead"
			if !strings.Contains(m.errBar.text, want) {
				t.Fatalf("error bar = %q, want it to contain %q", m.errBar.text, want)
			}
			after, err := m.store.ListSessions(true)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatalf("a refused move left a session behind: %d rows before, %d after", len(before), len(after))
			}
		})
	}
}

func TestMigrationPairReordersTogetherInNormalAndFilteredViews(t *testing.T) {
	m := buildModel(t)
	for _, sess := range []store.Session{
		{ID: "before", Name: "keep-before", Tool: "claude", Status: status.Idle},
		{ID: "source", Name: "original", Tool: "claude", Status: status.Idle},
		{ID: "after", Name: "keep-after", Tool: "claude", Status: status.Idle},
		{ID: "replacement", Name: "keep-replacement", Tool: "codex", Status: status.Idle, MigrationID: "source"},
	} {
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	loadStoredRows(t, m)
	assertRows := func(want string) {
		t.Helper()
		var ids []string
		for _, sess := range m.sessionRows() {
			ids = append(ids, sess.ID)
		}
		if got := strings.Join(ids, ","); got != want {
			t.Fatalf("rows = %s, want %s", got, want)
		}
	}
	assertRows("before,source,replacement,after")
	m.selectSessionRow(t, "keep-replacement")
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	assertRows("source,replacement,before,after")
	selected, _ := m.selected()
	if selected.ID != "replacement" {
		t.Fatalf("cursor = %s", selected.ID)
	}
	m.search = "keep"
	m.rebuildRows()
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	assertRows("before,replacement,after")
	m.search = ""
	loadStoredRows(t, m)
	assertRows("before,source,replacement,after")
	if !strings.Contains(m.frame(), "⇄") {
		t.Fatal("linked pane indicator missing")
	}
}

func TestMigratedInitialPromptUsesTheOriginalTask(t *testing.T) {
	m := buildModel(t)
	source := store.Session{ID: "original", MigrationID: "original", LaunchPrompt: "Original launch task"}
	moved := store.Session{ID: "replacement", MigrationID: "original", MigrationOpening: []string{"Original launch task"}, LaunchPrompt: "Generated handoff instructions"}
	m.sessions = []store.Session{source, moved}
	m.firstPrompts = map[string][]string{
		"original":    {"Original task from the transcript", "Original follow-up"},
		"replacement": {"Generated handoff instructions", "Continue"},
	}
	opening := m.openingPrompts(moved)
	if strings.Join(opening, "|") != "Original task from the transcript|Original follow-up" {
		t.Fatalf("opening = %q", opening)
	}
	m.sessions = []store.Session{moved}
	if got := m.openingPrompts(moved); len(got) != 1 || got[0] != "Original launch task" {
		t.Fatalf("after source removal = %q", got)
	}
	if moved.LaunchPrompt != "Generated handoff instructions" {
		t.Fatal("display rewrote actual launch prompt")
	}
}
