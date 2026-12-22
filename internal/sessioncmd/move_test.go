package sessioncmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/store"
)

// moveBoards is a source board holding a resting claude session with a
// transcript, and a second board, with its own claude home, to move it to:
// two machines as far as a move can tell.
func moveBoards(t *testing.T, targetConfig string) (source, target *sessionHarness, sess store.Session, transcript string) {
	t.Helper()
	source = newSessionHarness(t)
	sess, transcript = claudeSource(t, source)
	// Resting at Claude Code's prompt, which a move waits for.
	if err := source.driver.Create(sess.ID, sess.Cwd, `printf '❯ '; exec cat`, nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	waitPane(t, source, sess.ID, "❯")
	target = newSessionHarnessWithConfig(t, targetConfig)
	targetHome, err := os.MkdirTemp("/tmp", "gi-claude-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(targetHome) })
	target.sessions.roots = migrate.Roots{ClaudeHome: targetHome, CodexRoot: t.TempDir()}
	return source, target, sess, transcript
}

// withContext rewrites transcript so its last turn records context tokens.
func withContext(t *testing.T, transcript string, context int) {
	t.Helper()
	raw := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"claude-fixture","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":1,"cache_read_input_tokens":%d,"cache_creation_input_tokens":0}}}`,
		time.Now().Format(time.RFC3339Nano), context-1)
	if err := os.WriteFile(transcript, []byte(raw+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func importInto(target *sessionHarness, export MoveExport) (Session, error) {
	return target.sessions.ImportMove(MoveImport{Export: export, Directory: target.caller.Cwd})
}

// liveRows counts the rows on a board running conversation.
func liveRows(t *testing.T, h *sessionHarness, conversation string) []store.Session {
	t.Helper()
	sessions, err := h.store.ListSessions(true)
	if err != nil {
		t.Fatal(err)
	}
	var live []store.Session
	for _, sess := range sessions {
		if sess.AgentSessionID == conversation && !sess.Archived {
			live = append(live, sess)
		}
	}
	return live
}

// A move copies the transcript to where Claude Code looks for it under the
// target directory, resumes the same conversation id there, and only then
// ends the source and files it away: across both boards one row is left
// holding the conversation, and it runs.
func TestMoveResumesTheSameConversationOnTheTargetAndLeavesOneRow(t *testing.T) {
	t.Parallel()
	source, target, sess, transcript := moveBoards(t, sessionConfig)

	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatalf("ExportMove: %v", err)
	}
	raw, _ := os.ReadFile(transcript)
	if export.Conversation != sess.AgentSessionID || string(export.Transcript) != string(raw) || export.Digest == "" {
		t.Fatalf("export = %+v", export)
	}
	moved, err := importInto(target, export)
	if err != nil {
		t.Fatalf("ImportMove: %v", err)
	}
	if !moved.Running || moved.Name != sess.Name {
		t.Fatalf("moved = %+v", moved)
	}
	row, err := target.store.Get(moved.ID)
	if err != nil || row.AgentSessionID != sess.AgentSessionID {
		t.Fatalf("target row = %+v, %v; want conversation %s (never a fork)", row, err, sess.AgentSessionID)
	}
	copied := filepath.Join(target.sessions.roots.ClaudeHome, "projects", claudeProjectDir(row.Cwd), sess.AgentSessionID+".jsonl")
	if got, err := os.ReadFile(copied); err != nil || string(got) != string(raw) {
		t.Fatalf("transcript at %s = %q, %v", copied, got, err)
	}
	// Until the source is ended both run; the source must still be there
	// if the target had not come up.
	if !source.driver.Exists(sess.ID) {
		t.Fatal("the source ended before the target was confirmed running")
	}

	filed, err := source.sessions.FinishMove("", sess.ID, export.Digest)
	if err != nil {
		t.Fatalf("FinishMove: %v", err)
	}
	if !filed.Archived || source.driver.Exists(sess.ID) {
		t.Fatalf("source after finish = %+v, pane exists %v", filed, source.driver.Exists(sess.ID))
	}
	if n := len(liveRows(t, source, sess.AgentSessionID)) + len(liveRows(t, target, sess.AgentSessionID)); n != 1 {
		t.Fatalf("%d live rows hold the conversation across both boards; want 1", n)
	}
	waitForUnwrappedOutput(t, target.sessions, target.caller.ID, moved.ID, "resumed "+sess.AgentSessionID)
}

// A source that wrote to its transcript after the export is not ended: the
// target resumed a copy missing that turn. The target is taken back, which
// leaves the source the only row, still running.
func TestMoveTakesTheTargetBackWhenTheSourceDiverged(t *testing.T) {
	t.Parallel()
	source, target, sess, transcript := moveBoards(t, sessionConfig)
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := importInto(target, export)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","message":"one more turn"}` + "\n")
	_ = f.Close()

	if _, err := source.sessions.FinishMove("", sess.ID, export.Digest); !errors.Is(err, ErrMoveDiverged) {
		t.Fatalf("FinishMove on a diverged source = %v; want ErrMoveDiverged", err)
	}
	if err := target.sessions.AbortMove(moved.ID); err != nil {
		t.Fatalf("AbortMove: %v", err)
	}
	if _, err := target.store.Get(moved.ID); err == nil || target.driver.Exists(moved.ID) {
		t.Fatal("the aborted target row or pane is still there")
	}
	kept, err := source.store.Get(sess.ID)
	if err != nil || kept.Archived || !source.driver.Exists(sess.ID) {
		t.Fatalf("source after an aborted move = %+v, %v", kept, err)
	}
	if n := len(liveRows(t, source, sess.AgentSessionID)) + len(liveRows(t, target, sess.AgentSessionID)); n != 1 {
		t.Fatalf("%d live rows hold the conversation; want 1", n)
	}
}

// The incident this exists for: the target machine's own
// ~/.claude/settings.json sets ANTHROPIC_BASE_URL to a local proxy, and its
// env beats the process environment, so a resume started by hand sent the
// provider's key there and got 401s. The board's launch writes the
// provider's endpoint into the session's own --settings file, which beats
// the user's settings.json.
func TestMovedProviderSessionCarriesTheProviderEndpointInItsOwnSettings(t *testing.T) {
	t.Parallel()
	source, target, sess, _ := moveBoards(t, providerConfig)
	userSettings := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8787"}}`
	if err := os.WriteFile(filepath.Join(target.sessions.roots.ClaudeHome, "settings.json"), []byte(userSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := source.store.SetLaunchTarget(sess.ID, "claude-only", "", ""); err != nil {
		t.Fatal(err)
	}
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if export.Provider != "claude-only" {
		t.Fatalf("export provider = %q", export.Provider)
	}
	moved, err := importInto(target, export)
	if err != nil {
		t.Fatalf("ImportMove: %v", err)
	}
	if moved.Provider != "claude-only" {
		t.Fatalf("moved onto provider %q; want the source's, claude-only", moved.Provider)
	}
	env := sessionSettingsEnv(t, target, moved.ID)
	if env["ANTHROPIC_BASE_URL"] != "https://proxy.example" {
		t.Fatalf("session settings env = %v; want the provider's base URL over the user's", env)
	}
}

// A board that cannot run the source's provider refuses the move rather
// than resume it on another, which would replay the conversation uncached.
func TestMoveRefusesAProviderTheTargetCannotRun(t *testing.T) {
	t.Parallel()
	source, target, sess, _ := moveBoards(t, sessionConfig)
	if err := source.store.SetLaunchTarget(sess.ID, "claude-only", "", ""); err != nil {
		t.Fatal(err)
	}
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importInto(target, export); err == nil || !strings.Contains(err.Error(), "claude-only") {
		t.Fatalf("ImportMove = %v; want a refusal naming the provider", err)
	}
	if rows := liveRows(t, target, sess.AgentSessionID); len(rows) != 0 {
		t.Fatalf("a refused move left rows: %+v", rows)
	}
}

// The second half of the incident: the target sets
// CLAUDE_CODE_DISABLE_1M_CONTEXT, and a ~530k-token conversation resumed
// there failed every turn with "Prompt is too long". The move resumes it on
// the model's 1M window, switched back on in the session's own settings.
func TestMoveWidensAConversationTooBigForTheTargetsWindow(t *testing.T) {
	t.Parallel()
	source, target, sess, transcript := moveBoards(t, sessionConfig)
	withContext(t, transcript, 530_000)
	if err := source.store.SetLaunchTarget(sess.ID, "", "", "claude-opus-4-5"); err != nil {
		t.Fatal(err)
	}
	userSettings := `{"env":{"CLAUDE_CODE_DISABLE_1M_CONTEXT":"1"}}`
	if err := os.WriteFile(filepath.Join(target.sessions.roots.ClaudeHome, "settings.json"), []byte(userSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if export.Context != 530_000 {
		t.Fatalf("export context = %d", export.Context)
	}
	moved, err := importInto(target, export)
	if err != nil {
		t.Fatalf("ImportMove: %v", err)
	}
	row, err := target.store.Get(moved.ID)
	if err != nil || row.Model != "claude-opus-4-5[1m]" {
		t.Fatalf("target row model = %q, %v; want the 1M variant", row.Model, err)
	}
	if env := sessionSettingsEnv(t, target, moved.ID); env[hooks.OneMillionContextEnv] != "0" {
		t.Fatalf("session settings env = %v; want 1M switched back on for this session", env)
	}
	if !strings.Contains(moved.AccountNote, "1M") {
		t.Errorf("note = %q; want it to say the window changed", moved.AccountNote)
	}
}

// A conversation too big for the window and with no 1M model to move to is
// refused before anything is written on the target.
func TestMoveRefusesAConversationNoWindowThereHolds(t *testing.T) {
	t.Parallel()
	source, target, sess, transcript := moveBoards(t, sessionConfig)
	withContext(t, transcript, 530_000)
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = importInto(target, export)
	if err == nil || !strings.Contains(err.Error(), "530000 tokens") {
		t.Fatalf("ImportMove = %v; want a refusal giving the size", err)
	}
	copied := filepath.Join(target.sessions.roots.ClaudeHome, "projects", claudeProjectDir(target.caller.Cwd), sess.AgentSessionID+".jsonl")
	if _, statErr := os.Stat(copied); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a refused move left its transcript at %s", copied)
	}
	if rows := liveRows(t, target, sess.AgentSessionID); len(rows) != 0 {
		t.Fatalf("a refused move left rows: %+v", rows)
	}
}

func TestMoveRefusesItsOwnCallerAndARunningTurn(t *testing.T) {
	t.Parallel()
	source, _, sess, _ := moveBoards(t, sessionConfig)
	if _, err := source.sessions.ExportMove(sess.ID, sess.ID); err == nil {
		t.Fatal("a session moved itself")
	}
	if err := source.store.UpdateStatus(sess.ID, "working"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.sessions.ExportMove("", sess.ID); err == nil || !strings.Contains(err.Error(), "at rest") {
		t.Fatalf("ExportMove mid-turn = %v; want an at-rest refusal", err)
	}
}

// A board already running the conversation does not take a second copy.
func TestMoveRefusesAConversationTheTargetAlreadyRuns(t *testing.T) {
	t.Parallel()
	source, target, sess, _ := moveBoards(t, sessionConfig)
	export, err := source.sessions.ExportMove("", sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importInto(target, export); err != nil {
		t.Fatal(err)
	}
	if _, err := importInto(target, export); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("second ImportMove = %v; want a refusal", err)
	}
}

func TestFitMoveWindow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		model   string
		context int
		off     bool
		want    moveFit
		refused bool
	}{
		{name: "fits", model: "claude-opus-4-5", context: 150_000, want: moveFit{Model: "claude-opus-4-5"}},
		{name: "unknown size fits", model: "", context: 0, want: moveFit{Model: ""}},
		{name: "1m model already fits", model: "opus[1m]", context: 530_000, want: moveFit{Model: "opus[1m]"}},
		{name: "1m model with 1m off", model: "opus[1m]", context: 530_000, off: true, want: moveFit{Model: "opus[1m]", EnableOneMillion: true}},
		{name: "widened", model: "opus", context: 190_000, want: moveFit{Model: "opus[1m]"}},
		{name: "widened with 1m off", model: "opus", context: 530_000, off: true, want: moveFit{Model: "opus[1m]", EnableOneMillion: true}},
		{name: "no model to widen", model: "", context: 530_000, refused: true},
		{name: "haiku has no 1m", model: "claude-haiku-4-5", context: 530_000, refused: true},
		{name: "past 1m", model: "opus", context: 990_000, refused: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := fitMoveWindow(c.model, c.context, c.off)
			if c.refused {
				if err == nil {
					t.Fatalf("fit = %+v; want a refusal", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got.Note = ""
			if got != c.want {
				t.Fatalf("fit = %+v; want %+v", got, c.want)
			}
		})
	}
}

func TestClaudeWindowSettingsReadsTheUsersSettingsOverTheEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv(hooks.OneMillionContextEnv, "")
	if claudeWindowSettings(home) {
		t.Fatal("1M reported off with nothing setting it")
	}
	t.Setenv(hooks.OneMillionContextEnv, "1")
	if !claudeWindowSettings(home) {
		t.Fatal("the process environment's switch was ignored")
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"env":{"CLAUDE_CODE_DISABLE_1M_CONTEXT":"0"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if claudeWindowSettings(home) {
		t.Fatal("settings.json env must beat the process environment")
	}
}

func TestInsideGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := insideGrant(root, ""); err != nil || !sameTerminalPath(got, root) {
		t.Fatalf("empty = %q, %v", got, err)
	}
	if got, err := insideGrant(root, sub); err != nil || !sameTerminalPath(got, sub) {
		t.Fatalf("sub = %q, %v", got, err)
	}
	if _, err := insideGrant(sub, root); err == nil {
		t.Fatal("a directory outside the grant was let through")
	}
}

func sessionSettingsEnv(t *testing.T, h *sessionHarness, id string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(hooks.NewManager(h.sessions.configDir).SessionSettingsPath(id))
	if err != nil {
		t.Fatalf("session settings: %v", err)
	}
	var settings struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	return settings.Env
}
