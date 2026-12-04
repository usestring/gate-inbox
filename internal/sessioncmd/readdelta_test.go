package sessioncmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/internal/git"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// A cursor carries the conversation it came from, so one taken before a
// revive cannot be read as a position in the conversation that replaced it.
// The offsets would both parse; only the id says they mean different files.
func TestCursorIsRefusedForAnotherConversation(t *testing.T) {
	cursor := encodeCursor("conv-a", 4096)
	if offset, ok := decodeCursor(cursor, "conv-a"); !ok || offset != 4096 {
		t.Fatalf("decodeCursor(own) = %d, %v", offset, ok)
	}
	if _, ok := decodeCursor(cursor, "conv-b"); ok {
		t.Error("a cursor from another conversation was accepted")
	}
	for _, bad := range []string{"", "4096", "conv-a@", "conv-a@-1", "conv-a@many"} {
		if _, ok := decodeCursor(bad, "conv-a"); ok {
			t.Errorf("decodeCursor(%q) accepted", bad)
		}
	}
	if encodeCursor("", 10) != "" {
		t.Error("a session with no conversation must not be handed a cursor")
	}
}

// seedTranscript gives a row a conversation on disk under the harness's own
// claude home, which is what readDelta resolves a transcript through.
func seedTranscript(t *testing.T, h *sessionHarness, tool, body string) store.Session {
	t.Helper()
	sess := seedReadSession(t, h, tool)
	claudeHome := t.TempDir()
	h.sessions.claudeHome = claudeHome
	path := filepath.Join(claudeHome, "projects", "any-project", sess.AgentSessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeReadTranscript(t, path, body)
	return sess
}

func seedReadSession(t *testing.T, h *sessionHarness, tool string) store.Session {
	t.Helper()
	sess := store.Session{
		ID:             uuid.NewString()[:8],
		Name:           "worker",
		Tool:           tool,
		Cwd:            h.caller.Cwd,
		Group:          h.caller.Group,
		Status:         status.Working,
		AgentSessionID: "conv-delta",
	}
	if err := h.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetSnapshot(sess.ID, "the whole pane, every line of it"); err != nil {
		t.Fatal(err)
	}
	return sess
}

func writeReadTranscript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assistantRecord(text string) string {
	return `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
}

// The default has to stay exactly what it was, because every caller that
// exists today passes nothing.
func TestReadWithNoCursorStillReturnsTheWholePane(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("opened the PR"))

	screen, err := h.sessions.Read(h.caller.ID, sess.ID, "")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if screen.Mode != "pane" || screen.Output != "the whole pane, every line of it" {
		t.Fatalf("mode=%q output=%q, want the pane unchanged", screen.Mode, screen.Output)
	}
	// And it comes back with the two things that make the next read cheap.
	if screen.Cursor == "" {
		t.Error("a first read handed back no cursor, so a second read cannot be a delta")
	}
	if screen.Digest.Result != "opened the PR" {
		t.Errorf("digest result = %q, want the session's last words", screen.Digest.Result)
	}
	explicit, err := h.sessions.ReadWithOptions(h.caller.ID, sess.ID, ReadOptions{View: ReadPaneView, Since: screen.Cursor})
	if err != nil || explicit.Mode != ReadPaneView || explicit.Output != screen.Output || explicit.Degraded != "" {
		t.Fatalf("explicit pane read = %+v, %v", explicit, err)
	}
	if _, err := h.sessions.ReadWithOptions(h.caller.ID, sess.ID, ReadOptions{View: ReadDeltaView}); err == nil ||
		!strings.Contains(err.Error(), "requires since") {
		t.Fatalf("delta without a cursor error = %v", err)
	}
	if _, err := h.sessions.ReadWithOptions(h.caller.ID, sess.ID, ReadOptions{View: "other"}); err == nil ||
		!strings.Contains(err.Error(), "unknown read view") {
		t.Fatalf("unknown view error = %v", err)
	}
}

// The unit: a repeat read carries the gap, not the screen.
func TestReadWithACursorReturnsOnlyWhatTheSessionAddedSince(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("starting on the parser"))

	first, err := h.sessions.Read(h.caller.ID, sess.ID, "")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	path := filepath.Join(h.sessions.claudeHome, "projects", "any-project", sess.AgentSessionID+".jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(assistantRecord("parser done, tests green")); err != nil {
		t.Fatal(err)
	}
	file.Close()

	second, err := h.sessions.Read(h.caller.ID, sess.ID, first.Cursor)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if second.Mode != "delta" {
		t.Fatalf("mode = %q, want delta", second.Mode)
	}
	if !strings.Contains(second.Output, "parser done, tests green") {
		t.Fatalf("output = %q, want the new turn", second.Output)
	}
	if strings.Contains(second.Output, "starting on the parser") {
		t.Error("the delta replayed a turn the caller had already read")
	}
	if strings.Contains(second.Output, "the whole pane") {
		t.Error("the delta carried the pane as well")
	}
	if second.Degraded != "" {
		t.Errorf("a readable transcript reported degraded=%q", second.Degraded)
	}
	// The saving this exists for: the gap is smaller than the screen.
	if len(second.Output) >= len(first.Output) {
		t.Errorf("delta (%d bytes) was not cheaper than the pane (%d bytes)", len(second.Output), len(first.Output))
	}
}

func TestReadCodexTranscriptAndResume(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedReadSession(t, h, "codex")
	h.sessions.roots.CodexRoot = t.TempDir()
	path := filepath.Join(h.sessions.roots.CodexRoot, "rollout-2026-11-29T01-00-00-conv-delta.jsonl")
	const meta = `{"type":"session_meta","payload":{"id":"conv-delta"}}` + "\n"
	const firstReply = `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"started"}]}}` + "\n"
	writeReadTranscript(t, path, meta+firstReply)
	first, err := h.sessions.Read(h.caller.ID, sess.ID, "")
	if err != nil || first.Cursor == "" || first.Mode != "pane" || first.Digest.Result != "started" {
		t.Fatalf("first read: %+v, %v", first, err)
	}

	const added = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"check the parser"}]}}
{"type":"event_msg","payload":{"type":"user_message","message":"check the parser"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<hook_prompt fixture>background input</hook_prompt>"}]}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"shell","output":"tool noise"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"parser verified"}]}}
`
	writeReadTranscript(t, path, meta+firstReply+added)
	next, err := h.sessions.Read(h.caller.ID, sess.ID, first.Cursor)
	if err != nil || next.Mode != "delta" || next.Output != "> check the parser\n\nparser verified" ||
		next.Digest.Result != "parser verified" || next.Degraded != "" {
		t.Fatalf("incremental read: %+v, %v", next, err)
	}

	resume := filepath.Join(h.sessions.roots.CodexRoot, "rollout-2026-11-29T02-00-00-conv-delta_resume.jsonl")
	const resumedReply = `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued on the same thread"}]}}` + "\n"
	writeReadTranscript(t, resume, meta+resumedReply+strings.Repeat("{}\n", len(added)))
	resumed, err := h.sessions.Read(h.caller.ID, sess.ID, next.Cursor)
	if err != nil || resumed.Mode != "delta" || resumed.Output != "continued on the same thread" ||
		!strings.Contains(resumed.Degraded, "different Codex rollout") {
		t.Fatalf("resumed read: %+v, %v", resumed, err)
	}
	unchanged, err := h.sessions.Read(h.caller.ID, sess.ID, resumed.Cursor)
	if err != nil || unchanged.Mode != "delta" || unchanged.Output != "" || unchanged.Degraded != "" {
		t.Fatalf("read with no new records: %+v, %v", unchanged, err)
	}
}

// A child that has said nothing costs a few bytes rather than a whole pane,
// and says so rather than looking like an empty screen.
func TestReadWithACursorIsNearlyFreeWhenNothingHappened(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("still working"))

	first, err := h.sessions.Read(h.caller.ID, sess.ID, "")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	second, err := h.sessions.Read(h.caller.ID, sess.ID, first.Cursor)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if second.Mode != "delta" || second.Output != "" {
		t.Fatalf("mode=%q output=%q, want an empty delta", second.Mode, second.Output)
	}
	if !strings.Contains(FormatSessionScreen(second), "nothing new since your last read") {
		t.Errorf("an empty delta read as an empty screen: %q", FormatSessionScreen(second))
	}
	if second.Digest.Status == "" {
		t.Error("an empty delta still has to say what the session is doing")
	}
}

// Transcript saving has been off for child sessions in some configurations,
// which is why a missing transcript degrades rather than fails: a caller
// that asked for a delta must not lose the screen it used to get.
func TestReadDegradesToThePaneWhenThereIsNoTranscript(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("ignored"))
	if err := os.RemoveAll(filepath.Join(h.sessions.claudeHome, "projects")); err != nil {
		t.Fatal(err)
	}

	screen, err := h.sessions.Read(h.caller.ID, sess.ID, "conv-delta@100")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if screen.Mode != "pane" || screen.Output != "the whole pane, every line of it" {
		t.Fatalf("mode=%q output=%q, want the pane back", screen.Mode, screen.Output)
	}
	if !strings.Contains(screen.Degraded, "transcript saving is off") {
		t.Errorf("degraded = %q, want it to name the reason", screen.Degraded)
	}
}

// A tool this cannot read a conversation for keeps the behaviour it had.
func TestReadDegradesToThePaneForAToolWithNoReadableTranscript(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "echoer", assistantRecord("ignored"))

	screen, err := h.sessions.Read(h.caller.ID, sess.ID, "conv-delta@0")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if screen.Mode != "pane" {
		t.Fatalf("mode = %q, want pane", screen.Mode)
	}
	if !strings.Contains(screen.Degraded, "echoer") {
		t.Errorf("degraded = %q, want it to name the tool", screen.Degraded)
	}
	if screen.Cursor != "" {
		t.Errorf("cursor = %q, want none for a session with no readable conversation", screen.Cursor)
	}
}

// A cursor from the conversation a revive left behind is stale, not broken:
// the caller gets a read and a cursor that fits, and is told why.
func TestReadStartsFreshOnACursorFromAnotherConversation(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("resumed on a new conversation"))

	screen, err := h.sessions.Read(h.caller.ID, sess.ID, encodeCursor("conv-retired", 900))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	// It still answers as a delta -- the caller asked for one and the
	// conversation is readable -- but as a fresh one, and says so.
	if screen.Mode != "delta" {
		t.Fatalf("mode = %q, want a fresh delta", screen.Mode)
	}
	if !strings.Contains(screen.Output, "resumed on a new conversation") {
		t.Errorf("output = %q, want the current conversation read from its end", screen.Output)
	}
	if !strings.Contains(screen.Degraded, "different conversation") {
		t.Errorf("degraded = %q", screen.Degraded)
	}
	if _, ok := decodeCursor(screen.Cursor, sess.AgentSessionID); !ok {
		t.Errorf("cursor = %q, want one the next read can use", screen.Cursor)
	}
}

// A dead session's stored snapshot is the screen it died on. Reading the
// status rules over it would report whatever it was doing at the time --
// "working" for a session that stopped, or a question nobody can answer any
// more -- so the digest takes its status off the row instead.
func TestDigestDoesNotReadStatusOffADeadSessionsSnapshot(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	sess := seedTranscript(t, h, "claude", assistantRecord("finished and stopped"))
	if err := h.store.UpdateStatus(sess.ID, status.Dead); err != nil {
		t.Fatal(err)
	}

	screen, err := h.sessions.Read(h.caller.ID, sess.ID, "")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if screen.Session.Running {
		t.Fatal("the harness left the session running, so this proves nothing")
	}
	if screen.Digest.Status != status.Dead {
		t.Errorf("digest status = %q, want the row's %q rather than a reading of a stale screen", screen.Digest.Status, status.Dead)
	}
	if screen.Digest.Question != "" {
		t.Errorf("digest offered a question on a dead session: %q", screen.Digest.Question)
	}
	// The transcript outlives the pane, so the last thing it said still reads.
	if screen.Digest.Result != "finished and stopped" {
		t.Errorf("digest result = %q, want the last turn from the transcript", screen.Digest.Result)
	}
}

func TestArchivedReadDigestAndEmptyDeltaWithoutSnapshot(t *testing.T) {
	t.Parallel()
	configDir := tmuxtest.ScratchDir(t)
	driver, err := tmux.NewWithSocket(tmuxtest.NewSocket("archivedread"))
	if err != nil {
		t.Skipf("tmux unavailable: %v", err)
	}
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	caller := store.Session{ID: "a1b2c3d4", Name: "caller", Tool: "claude"}
	sess := store.Session{
		ID: "beef1234", Name: "worker", Tool: "claude", Status: status.Dead, AgentSessionID: "example-archive",
	}
	for _, row := range []store.Session{caller, sess} {
		if err := st.CreateSession(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetArchived(sess.ID, true); err != nil {
		t.Fatal(err)
	}
	sessions := newSessions(configDir, MCPVocabulary(), func(string) (*tmux.Driver, error) { return driver, nil }, git.New)
	sessions.claudeHome = t.TempDir()
	const last = "parser verified before stopping"
	(&transcript{lines: []string{strings.TrimSuffix(assistantRecord(last), "\n")}}).
		write(t, sessions.claudeHome, sess.AgentSessionID)

	digest, err := sessions.ReadWithOptions(caller.ID, sess.ID, ReadOptions{View: ReadDigestView})
	if err != nil || digest.Mode != ReadDigestView || digest.Output != "" || digest.Cursor == "" ||
		digest.Digest.Result != last || digest.Digest.Status != status.Dead || !digest.Session.Archived || digest.Degraded != "" {
		t.Fatalf("archived digest = %+v, %v", digest, err)
	}
	text := FormatSessionScreen(digest)
	if !strings.Contains(text, last) || !strings.Contains(text, digest.Cursor) || strings.Contains(text, "screen") {
		t.Fatalf("archived digest text = %q", text)
	}

	delta, err := sessions.ReadWithOptions(caller.ID, sess.ID, ReadOptions{View: ReadDeltaView, Since: digest.Cursor})
	if err != nil || delta.Mode != ReadDeltaView || delta.Output != "" || delta.Cursor != digest.Cursor ||
		!strings.Contains(FormatSessionScreen(delta), "nothing new since your last read") {
		t.Fatalf("archived empty delta = %+v, %v", delta, err)
	}
	repeat, err := sessions.ReadWithOptions(caller.ID, sess.ID, ReadOptions{View: ReadDigestView, Since: delta.Cursor})
	if err != nil || repeat.Digest.Result != last {
		t.Fatalf("repeat digest = %+v, %v", repeat, err)
	}
	if _, err := sessions.Read(caller.ID, sess.ID, ""); err == nil || !strings.Contains(err.Error(), "no captured screen") {
		t.Fatalf("default pane read error = %v", err)
	}
}
