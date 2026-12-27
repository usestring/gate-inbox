package ui

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// claude-idle-compaction.jsonl is a live 2026-12-27 transcript's tail,
// trimmed and with its text replaced: a keep-alive turn an extension typed in
// and its "ok", then the idle compaction that followed with two background
// watchers carried over. claude-tail-under-compaction.txt is the screen.
var compactedAt = time.Date(2026, 12, 27, 11, 28, 22, 552_000_000, time.UTC)

const (
	compactionID       = "u-27"
	turnAfterCompact   = `{"parentUuid":"u-27","isSidechain":false,"type":"user","message":{"role":"user","content":"carry on"},"uuid":"u-30","timestamp":"2026-12-27T11:30:00.000Z","sessionId":"conv-1"}`
	quotedMarker       = `{"parentUuid":"u-1","isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"The entry reads {\"type\":\"system\",\"subtype\":\"informational\",\"tag\":\"compacted_while_away\",\"uuid\":\"u-99\"}"}]},"uuid":"u-2","timestamp":"2026-12-27T11:29:00.000Z","sessionId":"conv-1"}`
	laterBoundary      = `{"parentUuid":null,"isSidechain":false,"type":"system","subtype":"compact_boundary","content":"Conversation compacted","timestamp":"2026-12-27T12:40:00.000Z","uuid":"u-40","sessionId":"conv-1"}`
	laterTask          = `{"parentUuid":"u-40","isSidechain":false,"type":"attachment","attachment":{"type":"task_status","taskId":"bwatch1","taskType":"local_bash","status":"running"},"uuid":"u-41","timestamp":"2026-12-27T12:40:00.000Z","sessionId":"conv-1"}`
	laterCompaction    = `{"parentUuid":"u-41","isSidechain":false,"type":"system","subtype":"informational","content":"Compacted while idle","timestamp":"2026-12-27T12:40:01.000Z","uuid":"u-42","level":"notice","tag":"compacted_while_away","sessionId":"conv-1"}`
	idleCompactionText = "compacted while you were idle"
)

func compactionFixture(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("testdata/claude-idle-compaction.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// withoutTasks is the fixture as a session that had finished would leave it:
// the same keep-alive turn, the same compaction, nothing carried over.
func withoutTasks(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.Contains(line, `"task_status"`) })
}

func writeTranscriptFile(t *testing.T, lines ...string) string {
	t.Helper()
	path := t.TempDir() + "/conv.jsonl"
	appendTranscript(t, path, lines...)
	return path
}

func TestIdleCompactionReadsTheTasksItCarriedOver(t *testing.T) {
	found, ok := readIdleCompaction(writeTranscriptFile(t, compactionFixture(t)...))
	if !ok || found.ID != compactionID || !found.At.Equal(compactedAt) || found.Resumed {
		t.Fatalf("got %+v %v", found, ok)
	}
	slices.Sort(found.Tasks)
	if !slices.Equal(found.Tasks, []string{"bwatch1", "bwatch2"}) {
		t.Fatalf("tasks %v", found.Tasks)
	}
	// The keep-alive turn before it is not pending work.
	found, ok = readIdleCompaction(writeTranscriptFile(t, withoutTasks(compactionFixture(t))...))
	if !ok || len(found.Tasks) != 0 {
		t.Fatalf("finished session: got %+v %v", found, ok)
	}
}

func TestIdleCompactionFollowedByATurnIsResumed(t *testing.T) {
	found, ok := readIdleCompaction(writeTranscriptFile(t, append(compactionFixture(t), turnAfterCompact)...))
	if !ok || !found.Resumed {
		t.Fatalf("got %+v %v", found, ok)
	}
}

func TestIdleCompactionIsNotReadFromProseQuotingIt(t *testing.T) {
	if found, ok := readIdleCompaction(writeTranscriptFile(t, quotedMarker)); ok {
		t.Fatalf("quoted marker read as a compaction: %+v", found)
	}
	// Quoted after a real one, it is a turn that followed it.
	found, ok := readIdleCompaction(writeTranscriptFile(t, append(compactionFixture(t), quotedMarker)...))
	if !ok || found.ID != compactionID || !found.Resumed {
		t.Fatalf("got %+v %v", found, ok)
	}
}

// A compaction's restored skill and tool listings run to hundreds of
// kilobytes, which puts its boundary well before the first window read.
func TestIdleCompactionLooksBackPastLargeAttachmentsForItsBoundary(t *testing.T) {
	lines := compactionFixture(t)
	padding := `{"type":"attachment","attachment":{"type":"skill_listing","content":"` + strings.Repeat("x", 300<<10) + `"}}`
	// Put the padding after the first task, so only a read that reaches the
	// boundary sees both.
	var padded []string
	for _, line := range lines {
		padded = append(padded, line)
		if strings.Contains(line, `"bwatch1"`) {
			padded = append(padded, padding)
		}
	}
	found, ok := readIdleCompaction(writeTranscriptFile(t, padded...))
	slices.Sort(found.Tasks)
	if !ok || !slices.Equal(found.Tasks, []string{"bwatch1", "bwatch2"}) {
		t.Fatalf("got %+v %v", found, ok)
	}
}

// compactedSession is a live pane on a hooked Claude row whose transcript
// holds lines.
func compactedSession(t *testing.T, lines []string) (*Model, store.Session, string) {
	t.Helper()
	m := buildModel(t)
	m.poller.engine = liveEngine(t)
	m.poller.statusSources = map[string]string{"claude": hooks.StatusSourceClaude}
	sess := spawnedSession(t, m, "claude")
	sess.AgentSessionID = "conv-1"
	path := claudeTranscript(t, sess)
	appendTranscript(t, path, lines...)
	return m, sess, path
}

type compactionCall struct {
	sessions  []store.Session
	heads     map[string]store.InboxMessage
	capture   tmux.Capture
	derived   string
	alive     bool
	available bool
	now       time.Time
}

func continueCompaction(t *testing.T, p *poller, sess store.Session, call compactionCall) bool {
	t.Helper()
	if call.capture.Text == "" {
		call.capture = tmux.Capture{Text: compactionPane(t)}
	}
	sent, err := p.maybeContinueIdleCompaction(sess, call.sessions, call.heads, call.capture, ansi.Strip(call.capture.Text), call.derived, call.alive, call.available, call.now)
	if err != nil {
		t.Fatal(err)
	}
	return sent
}

func compactionPane(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/claude-tail-under-compaction.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// restingCall is the pass that should continue: the row as the board reads
// it today (working, off the turn-end line over a running shell), a minute
// after the compaction.
func restingCall() compactionCall {
	return compactionCall{derived: status.Working, alive: true, available: true, now: compactedAt.Add(time.Minute)}
}

func TestIdleCompactionIsContinuedOnceAcrossABoardRestart(t *testing.T) {
	m, sess, path := compactedSession(t, compactionFixture(t))
	if !continueCompaction(t, m.poller, sess, restingCall()) {
		t.Fatal("did not continue")
	}
	settledPane(t, m, sess.ID, idleCompactionText, "preserve existing approval requirements")
	if claimed, err := m.store.IdleCompactionClaimed(sess.ID); err != nil || claimed != compactionID {
		t.Fatalf("claim %q %v", claimed, err)
	}
	if continueCompaction(t, m.poller, sess, restingCall()) {
		t.Fatal("sent twice on one board")
	}
	restarted := newPoller(m.store, m.tmux, m.poller.engine, m.poller.hooks, nil, m.poller.statusSources, nil, nil, nil, time.Second)
	for _, derived := range []string{status.Working, status.Background, status.Finished, status.Idle} {
		call := restingCall()
		call.derived = derived
		if continueCompaction(t, restarted, sess, call) {
			t.Fatalf("sent again after restart, row %s", derived)
		}
	}
	// A later compaction is its own and gets its own prompt.
	appendTranscript(t, path, laterBoundary, laterTask, laterCompaction)
	call := restingCall()
	call.now = time.Date(2026, 12, 27, 12, 41, 0, 0, time.UTC)
	if !continueCompaction(t, restarted, sess, call) {
		t.Fatal("later compaction not continued")
	}
	if claimed, _ := m.store.IdleCompactionClaimed(sess.ID); claimed != "u-42" {
		t.Fatalf("claim %q", claimed)
	}
}

func TestIdleCompactionWithOnlyLiveChildrenIsContinued(t *testing.T) {
	m, sess, _ := compactedSession(t, withoutTasks(compactionFixture(t)))
	call := restingCall()
	call.derived = status.Finished
	call.sessions = []store.Session{sess, {ID: "kid", ParentID: sess.ID, Status: status.Finished}}
	if continueCompaction(t, m.poller, sess, call) {
		t.Fatal("continued over a child that finished")
	}
	call.sessions = []store.Session{sess, {ID: "kid", SpawnedBy: sess.ID, Status: status.Working}}
	if !continueCompaction(t, m.poller, sess, call) {
		t.Fatal("did not continue a parent waiting on a working child")
	}
}

func TestIdleCompactionHolds(t *testing.T) {
	m, sess, _ := compactedSession(t, compactionFixture(t))
	pane := compactionPane(t)
	draft := strings.Replace(pane, "❯ ", "❯ half a line", 1)
	draftRow := slices.IndexFunc(strings.Split(ansi.Strip(draft), "\n"), func(row string) bool { return strings.HasPrefix(row, "❯ half") })
	off := false
	for _, tc := range []struct {
		name   string
		mutate func(*store.Session, *compactionCall)
	}{
		{"dialog", func(_ *store.Session, c *compactionCall) { c.derived = status.Waiting }},
		{"errored", func(_ *store.Session, c *compactionCall) { c.derived = status.Errored }},
		{"hibernating", func(_ *store.Session, c *compactionCall) { c.derived = status.Hibernating }},
		{"dead", func(_ *store.Session, c *compactionCall) { c.alive = false }},
		{"archived", func(s *store.Session, _ *compactionCall) { s.Archived = true }},
		{"draft in composer", func(_ *store.Session, c *compactionCall) {
			c.capture = tmux.Capture{Text: draft, State: tmux.CaptureState{Read: true, CursorX: ansi.StringWidth("❯ half a line"), CursorY: draftRow}}
		}},
		{"operator at the keys", func(s *store.Session, _ *compactionCall) { m.poller.noteOperatorInput(s.ID) }},
		{"operator turn since", func(s *store.Session, _ *compactionCall) { s.OperatorAt = compactedAt.Add(30 * time.Second) }},
		{"queued message", func(s *store.Session, c *compactionCall) {
			c.heads = map[string]store.InboxMessage{s.ID: {ID: 1}}
		}},
		{"pending launch input", func(s *store.Session, _ *compactionCall) { s.PendingInputs = []string{"start"} }},
		{"budget spent or sent this pass", func(_ *store.Session, c *compactionCall) { c.available = false }},
		{"older than the window", func(_ *store.Session, c *compactionCall) { c.now = compactedAt.Add(idleCompactionWindow + time.Second) }},
		{"switched off", func(_ *store.Session, _ *compactionCall) { m.poller.delivery.IdleCompactions = &off }},
		{"not a hooked claude", func(s *store.Session, _ *compactionCall) { s.Tool = "codex" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate, call := sess, restingCall()
			tc.mutate(&candidate, &call)
			defer func() {
				m.poller.delivery.IdleCompactions = nil
				m.poller.mu.Lock()
				delete(m.poller.operatorInputAt, sess.ID)
				m.poller.mu.Unlock()
			}()
			if continueCompaction(t, m.poller, candidate, call) {
				t.Fatal("continued through a hold")
			}
		})
	}
	if claimed, err := m.store.IdleCompactionClaimed(sess.ID); err != nil || claimed != "" {
		t.Fatalf("a hold left a claim: %q %v", claimed, err)
	}
	// Nothing held is spent: the same compaction goes once it is clear.
	if !continueCompaction(t, m.poller, sess, restingCall()) {
		t.Fatal("not continued once clear")
	}
}

func TestIdleCompactionLeavesFinishedAndResumedSessionsAlone(t *testing.T) {
	for name, lines := range map[string][]string{
		"finished, keep-alive before it": withoutTasks(compactionFixture(t)),
		"a turn since":                   append(compactionFixture(t), turnAfterCompact),
		"no compaction":                  compactionFixture(t)[:3],
	} {
		t.Run(name, func(t *testing.T) {
			m, sess, _ := compactedSession(t, lines)
			if continueCompaction(t, m.poller, sess, restingCall()) {
				t.Fatal("continued")
			}
		})
	}
}
