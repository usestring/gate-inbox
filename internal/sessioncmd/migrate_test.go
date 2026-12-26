package sessioncmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// claudeSource seeds a claude row with a transcript on disk under the
// harness's own claude home, so a migration has something to point at. The
// locator scans every project directory, so the directory name is free.
//
// The home is short and under /tmp rather than t.TempDir: the launched brief
// prints the transcript path, and under macOS's long $TMPDIR the brief runs
// past the pane's 24 rows, scrolling the head of the path off the screen the
// tests read.
func claudeSource(t *testing.T, h *sessionHarness) (store.Session, string) {
	t.Helper()
	claudeHome, err := os.MkdirTemp("/tmp", "gi-claude-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(claudeHome) })
	h.sessions.roots = migrate.Roots{ClaudeHome: claudeHome, CodexRoot: t.TempDir()}
	source := store.Session{
		ID:             uuid.NewString()[:8],
		Name:           "payments-fix",
		Tool:           "claude",
		Cwd:            h.caller.Cwd,
		Group:          h.caller.Group,
		Status:         status.Idle,
		AgentSessionID: "conv-1234",
	}
	if err := h.store.CreateSession(source); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(claudeHome, "projects", "any-project", source.AgentSessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return source, transcript
}

func waitForUnwrappedOutput(t *testing.T, sessions *Sessions, callerID, targetID, marker string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var screen SessionScreen
	var err error
	for time.Now().Before(deadline) {
		screen, err = sessions.Read(callerID, targetID, "")
		if err == nil && strings.Contains(strings.ReplaceAll(screen.Output, "\n", ""), marker) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("session never showed %q: output=%q err=%v", marker, screen.Output, err)
}

func TestMigrateStartsTheConversationOverOnAnotherToolWithRealTmux(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	source, transcript := claudeSource(t, h)
	child := store.Session{ID: "c0ffee01", Name: "helper", Tool: "claude", Cwd: source.Cwd, Status: status.Finished, ParentID: source.ID}
	if err := h.store.CreateSession(child); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Create(source.ID, source.Cwd, "cat", nil, 80, 24); err != nil {
		t.Fatal(err)
	}

	moved, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "echoer"})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if moved.Tool != "echoer" || moved.Name != "payments-fix-echoer" || !moved.Running {
		t.Fatalf("moved = %+v", moved)
	}
	if moved.Group != source.Group || !sameTerminalPath(moved.Directory, source.Cwd) {
		t.Fatalf("moved target = %+v, source = %+v", moved, source)
	}
	stored, err := h.store.Get(moved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != status.Starting {
		t.Fatalf("stored row = %+v", stored)
	}
	if stored.NameSource != store.SourceUser {
		t.Fatalf("the default name dropped the name source of a source somebody named: %q", stored.NameSource)
	}
	// echo prints the launch prompt, so the pane proves the new agent was
	// pointed at the transcript rather than handed an empty brief. The pane
	// wraps the path at its own width, so the screen is read unwrapped.
	waitForUnwrappedOutput(t, h.sessions, h.caller.ID, moved.ID, transcript)
	// Only an account switch retires the source; a plain migration leaves it
	// running, on the board, with its children.
	kept, err := h.store.Get(source.ID)
	if err != nil || kept.Archived || !h.driver.Exists(source.ID) {
		t.Fatalf("source after migrate = %+v, err %v", kept, err)
	}
	stayed, err := h.store.Get(child.ID)
	if err != nil || stayed.ParentID != source.ID {
		t.Fatalf("child after migrate = %+v, err %v", stayed, err)
	}
}

// A source still on a placeholder name moves to "<source>-<tool>", which
// nobody typed either: recorded as the operator's, the title pass could never
// name the new row, and it would sit as "app-9-claude" for good.
func TestMigrateKeepsADefaultNameReplaceable(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	source, _ := claudeSource(t, h)
	if err := h.store.RenameSessionAs(source.ID, source.Name, store.SourceDerived); err != nil {
		t.Fatal(err)
	}

	moved, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "echoer"})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if moved.Name != "payments-fix-echoer" {
		t.Fatalf("name = %q", moved.Name)
	}
	stored, err := h.store.Get(moved.ID)
	if err != nil || stored.NameSource != store.SourceDerived {
		t.Fatalf("default name from a placeholder source = %+v, %v", stored, err)
	}
	if ok, err := h.store.AutoRenameSession(moved.ID, "fix-payments", store.SourceTitle); err != nil || !ok {
		t.Fatalf("the title pass could not name the moved row: ok=%v err=%v", ok, err)
	}
}

func TestMigrateTakesANameAndRefusesWhatCannotMove(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	source, _ := claudeSource(t, h)

	named, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "flagged", Name: "payments/take-two"})
	if err != nil {
		t.Fatalf("Migrate with a name: %v", err)
	}
	if named.Name != "payments-take-two" {
		t.Fatalf("name = %q", named.Name)
	}
	if stored, err := h.store.Get(named.ID); err != nil || stored.NameSource != store.SourceUser {
		t.Fatalf("a name the caller passed is theirs: %+v, %v", stored, err)
	}

	cases := []struct {
		name string
		opts MigrateOptions
		want string
	}{
		{"no tool", MigrateOptions{}, "tool is empty"},
		{"unknown tool", MigrateOptions{Tool: "nope"}, "not configured"},
		{"a shell", MigrateOptions{Tool: "terminal"}, "opens a shell"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.sessions.Migrate(h.caller.ID, source.ID, tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	// The caller itself runs a tool with no transcript the manager can find.
	if _, err := h.sessions.Migrate(h.caller.ID, h.caller.ID, MigrateOptions{Tool: "claude"}); err == nil || !strings.Contains(err.Error(), "no captured conversation id") {
		t.Fatalf("a source without a conversation should be refused: %v", err)
	}
}

func TestSwitchAccountMigratesLargeContextInsteadOfResuming(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"ALICE1", ""} {
		t.Run("target-"+target, func(t *testing.T) {
			h := newSessionHarness(t)
			source, transcript := claudeSource(t, h)
			if err := h.store.SetAccount(source.ID, "OLD"); err != nil {
				t.Fatal(err)
			}
			if err := h.store.SetSetting(store.DefaultAccountSetting, "OTHER"); err != nil {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"claude-fixture","content":[{"type":"text","text":"continue this work"}],"usage":{"input_tokens":1001,"cache_read_input_tokens":198000,"cache_creation_input_tokens":1000}}}`, time.Now().Format(time.RFC3339Nano))
			if err := os.WriteFile(transcript, []byte(raw+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := h.driver.Create(source.ID, source.Cwd, "cat", nil, 80, 24); err != nil {
				t.Fatal(err)
			}
			moved, err := h.sessions.SwitchAccount(h.caller.ID, source.ID, target)
			if err != nil {
				t.Fatal(err)
			}
			row, err := h.store.Get(moved.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.ID == source.ID || row.MigrationID != source.ID || row.AgentSessionID == source.AgentSessionID || row.Account != target {
				t.Fatalf("not migrated to chosen account: %+v", row)
			}
			kept, err := h.store.Get(source.ID)
			if err != nil || kept.Account != "OLD" || !kept.Archived || h.driver.Exists(source.ID) {
				t.Fatalf("source not retired on its own account: %+v %v", kept, err)
			}
			waitForUnwrappedOutput(t, h.sessions, h.caller.ID, moved.ID, "continue the work")
		})
	}
}

// A source that an earlier switch already handed to a successor is refused
// before anything is launched, and the refusal names the successor so the
// caller can move that one instead. Launching first left a second copy of
// the conversation running beside the real successor, because the handover
// that follows the launch is the step that notices the source is taken.
func TestMigrateRefusesASourceThatAlreadyHasAReplacement(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	source, transcript := claudeSource(t, h)
	if err := h.store.SetAccount(source.ID, "OLD"); err != nil {
		t.Fatal(err)
	}
	// Large enough to send switch-account down the migration path, which is
	// the one that launched a duplicate.
	raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"claude-fixture","content":[{"type":"text","text":"continue this work"}],"usage":{"input_tokens":1001,"cache_read_input_tokens":198000,"cache_creation_input_tokens":1000}}}`, time.Now().Format(time.RFC3339Nano))
	if err := os.WriteFile(transcript, []byte(raw+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	successor := store.Session{ID: uuid.NewString()[:8], Name: "payments-fix-claude", Tool: "claude", Cwd: source.Cwd, Group: source.Group, Status: status.Idle, Account: "NEW"}
	if err := h.store.CreateSession(successor); err != nil {
		t.Fatal(err)
	}
	if err := h.store.CompleteMigration(source.ID, successor.ID); err != nil {
		t.Fatal(err)
	}
	before, err := h.store.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}

	attempts := []struct {
		name string
		run  func() (Session, error)
		verb string
	}{
		{"switch-account", func() (Session, error) { return h.sessions.SwitchAccount(h.caller.ID, source.ID, "ALICE1") }, "switch"},
		{"migrate", func() (Session, error) {
			return h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "echoer"})
		}, "migrate"},
		{"board migrate account", func() (Session, error) { return h.sessions.BoardMigrateAccount(source.ID, "alice1") }, "switch"},
	}
	for _, attempt := range attempts {
		moved, err := attempt.run()
		want := fmt.Sprintf("already replaced by %s; %s %s instead", successor.ID, attempt.verb, successor.ID)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error = %v, want it to contain %q", attempt.name, err, want)
		}
		if moved.ID != "" {
			t.Fatalf("%s: a refusal returned a session: %+v", attempt.name, moved)
		}
	}
	after, err := h.store.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("a refused move left a session behind: %d rows before, %d after", len(before), len(after))
	}
	kept, err := h.store.Get(successor.ID)
	if err != nil || kept.Archived || kept.ReplacedBy != "" {
		t.Fatalf("successor after the refusals = %+v %v", kept, err)
	}
}

// A migration of a provider session to the same CLI runs on that provider
// and model, wired to its endpoint; one to a CLI that cannot run on it
// takes that CLI's default instead.
func TestMigrateKeepsTheSourcesProviderWhereTheNewCLICanRunOnIt(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	source, _ := claudeSource(t, h)
	if err := h.store.SetLaunchTarget(source.ID, "glm-claude", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	same, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "claude", Name: "same-cli"})
	if err != nil {
		t.Fatalf("Migrate to the same CLI: %v", err)
	}
	row, err := h.store.Get(same.ID)
	if err != nil || row.Provider != "glm-claude" || row.Model != "glm-5" || row.Account != "" {
		t.Fatalf("row on the same CLI = provider %q model %q account %q, %v; want the source's provider and model", row.Provider, row.Model, row.Account, err)
	}
	if env := sessionSettingsEnv(t, h, same.ID); env["ANTHROPIC_BASE_URL"] != "https://glm.example" {
		t.Fatalf("session settings env = %v; want the provider's endpoint", env)
	}

	other, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "echoer", Name: "other-cli"})
	if err != nil {
		t.Fatalf("Migrate to another CLI: %v", err)
	}
	if row, err := h.store.Get(other.ID); err != nil || row.Provider != "" || row.Model != "" {
		t.Fatalf("row on a CLI the provider cannot run = provider %q model %q, %v; want its default", row.Provider, row.Model, err)
	}
}

// A provider that no longer keeps the source is not carried, and a model
// only it served does not follow the session onto the own login, where
// claude would start asking for glm-5.
func TestMigrateLeavingTheProviderDropsItsModel(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	source, _ := claudeSource(t, h)
	if err := h.store.SetLaunchTarget(source.ID, "glm-claude", "", "glm-5"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{droppingKeeper{}} }))
	moved, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "claude", Name: "released"})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if row, err := h.store.Get(moved.ID); err != nil || row.Provider != "" || row.Model != "" {
		t.Fatalf("released row = provider %q model %q, %v; want the own login on its default model", row.Provider, row.Model, err)
	}
}

// A model pinned for one CLI means nothing to another: a codex model handed
// to claude launched claude on an unknown model, routed back to OpenAI and
// hit the very usage limit the move was getting off. A migration to another
// CLI takes that CLI's default; one to the same CLI keeps the pin.
func TestMigrateCarriesTheModelOnlyToTheSameCLI(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	source, _ := claudeSource(t, h)
	if err := h.store.SetLaunchTarget(source.ID, "", "", "claude-opus-5-5"); err != nil {
		t.Fatal(err)
	}

	other, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "echoer"})
	if err != nil {
		t.Fatalf("Migrate to another CLI: %v", err)
	}
	if row, err := h.store.Get(other.ID); err != nil || row.Model != "" {
		t.Fatalf("row on another CLI = %+v, %v; want the CLI's default model", row, err)
	}

	same, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "claude", Name: "same-cli"})
	if err != nil {
		t.Fatalf("Migrate to the same CLI: %v", err)
	}
	if row, err := h.store.Get(same.ID); err != nil || row.Model != "claude-opus-5-5" {
		t.Fatalf("row on the same CLI = %+v, %v; want the source's model kept", row, err)
	}
}
