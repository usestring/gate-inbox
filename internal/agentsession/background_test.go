package agentsession

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Lines shaped as Claude Code writes them, cut down to the fields read.
const (
	bashStarted   = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_bash","type":"tool_result","content":"Command running in background with ID: bjudge1."}]},"toolUseResult":{"stdout":"","stderr":"","interrupted":false,"backgroundTaskId":"bjudge1"}}`
	bashStarted2  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_bash2","type":"tool_result","content":"Command running in background with ID: bjudge2."}]},"toolUseResult":{"stdout":"","backgroundTaskId":"bjudge2"}}`
	monitorCalled = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_mon","name":"Monitor","input":{"command":"tail -f x"}}]}}`
	monitorResult = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_mon","type":"tool_result","content":"started"}]},"toolUseResult":{"taskId":"bmon1","timeoutMs":1800000,"persistent":false}}`
	// A taskId on another tool's result is not a launch.
	otherTaskID  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_other","type":"tool_result","content":"x"}]},"toolUseResult":{"taskId":"bnotone"}}`
	agentStarted = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_agent","type":"tool_result","content":[{"type":"text","text":"Async agent launched successfully."}]}]},"toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a1234567890abcdef"}}`
	mcpMoved     = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_mcp","type":"tool_result","content":[{"type":"text","text":"x"}]}]},"toolUseResult":[{"type":"text","text":"MCP tool \"gate-inbox/wait_for_session\" is still running after 120s. It was moved to the background as task kwait1 and keeps running; you'll receive a notification with the result."}]}`
	// Somebody's grep output quoting that same text is not a launch.
	mcpQuoted = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_grep","type":"tool_result","content":"x"}]},"toolUseResult":{"stdout":"log: MCP tool \"a/b\" is still running after 120s. It was moved to the background as task kquoted and keeps running","stderr":""}}`

	bash1Notified = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-02T00:50:00Z","content":"<task-notification>\n<task-id>bjudge1</task-id>\n<status>completed</status>\n</task-notification>"}`
	agentNotified = `{"type":"attachment","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>a1234567890abcdef</task-id>\n<status>completed</status>\n</task-notification>"}}`
	mcpNotified   = `{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>kwait1</task-id>\n<status>completed</status>\n</task-notification>"}}`
	monitorStop   = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_stop","type":"tool_result","content":"stopped"}]},"toolUseResult":{"message":"Successfully stopped task: bmon1 (tail -f x)","task_id":"bmon1","task_type":"local_bash"}}`
	// A notification quoted inside a tool result ends nothing.
	bash2Quoted   = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_cat","type":"tool_result","content":"<task-notification>\n<task-id>bjudge2</task-id>\n<status>completed</status>"}]},"toolUseResult":{"stdout":"<task-notification>\n<task-id>bjudge2</task-id>"}}`
	bash2Notified = `{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bjudge2</task-id>\n<status>killed</status>\n</task-notification>"}}`
)

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func pendingNow(t *testing.T, b *Background, path string) []string {
	t.Helper()
	ids, ok := b.Pending(path)
	if !ok {
		t.Fatalf("Pending(%s) could not read the transcript", path)
	}
	return ids
}

// Each kind of work that outlives a turn stays pending until Claude's own
// notification for it, or the stop that ends it, lands in the transcript --
// followed from where the last read stopped.
func TestBackgroundFollowsTasksUntilTheyEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conv.jsonl")
	b := NewBackground()
	appendLines(t, path, bashStarted, bashStarted2, monitorCalled, monitorResult, otherTaskID, agentStarted, mcpMoved, mcpQuoted)
	want := []string{"a1234567890abcdef", "bjudge1", "bjudge2", "bmon1", "kwait1"}
	if got := pendingNow(t, b, path); !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}
	if !b.AgentPending(path) {
		t.Fatal("the launched agent does not read as pending")
	}
	appendLines(t, path, bash1Notified, agentNotified, mcpNotified, monitorStop, bash2Quoted)
	if b.AgentPending(path) {
		t.Fatal("a shell alone reads as an agent still pending")
	}
	if got := pendingNow(t, b, path); !slices.Equal(got, []string{"bjudge2"}) {
		t.Fatalf("pending = %v, want only the shell whose notification was merely quoted", got)
	}
	appendLines(t, path, bash2Notified)
	if got := pendingNow(t, b, path); len(got) != 0 {
		t.Fatalf("pending = %v, want none once every task ended", got)
	}
}

// A line the writer has not finished is held until it is, rather than read
// as garbage and lost.
func TestBackgroundWaitsOutAHalfWrittenLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conv.jsonl")
	b := NewBackground()
	half := len(bashStarted) / 2
	if err := os.WriteFile(path, []byte(bashStarted[:half]), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := pendingNow(t, b, path); len(got) != 0 {
		t.Fatalf("pending = %v from half a line", got)
	}
	appendLines(t, path, bashStarted[half:])
	if got := pendingNow(t, b, path); !slices.Equal(got, []string{"bjudge1"}) {
		t.Fatalf("pending = %v, want the shell once its line was complete", got)
	}
}

// A transcript that cannot be read says nothing either way, and one that
// shrank is a new file, read from its start.
func TestBackgroundOnAMissingOrReplacedTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conv.jsonl")
	b := NewBackground()
	if _, ok := b.Pending(path); ok {
		t.Fatal("a missing transcript read as known")
	}
	appendLines(t, path, bashStarted, bashStarted2, monitorCalled, monitorResult)
	if got := pendingNow(t, b, path); len(got) != 3 {
		t.Fatalf("pending = %v, want three", got)
	}
	if err := os.WriteFile(path, []byte(bashStarted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := pendingNow(t, b, path); !slices.Equal(got, []string{"bjudge1"}) {
		t.Fatalf("pending = %v, want the replacement's one shell", got)
	}
}

// A launch stamped with another conversation is history a fork copied in:
// no process of this one is running it.
func TestBackgroundCountsOnlyItsOwnConversationsLaunches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conv-own.jsonl")
	b := NewBackground()
	copied := strings.Replace(bashStarted, `{"type":"user",`, `{"type":"user","sessionId":"conv-before-fork",`, 1)
	own := strings.Replace(bashStarted2, `{"type":"user",`, `{"type":"user","sessionId":"conv-own",`, 1)
	appendLines(t, path, copied, own)
	if got := pendingNow(t, b, path); !slices.Equal(got, []string{"bjudge2"}) {
		t.Fatalf("pending = %v, want only this conversation's own launch", got)
	}
}

// CronCreate and CronDelete lines as Claude Code writes them, cut down.
const (
	cronOnce      = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c1","type":"tool_result","content":"Scheduled one-shot task 9650a388 (37 21 15 12 *). Session-only (not written to disk, dies when Claude exits)."}]},"toolUseResult":{"id":"9650a388","humanSchedule":"37 21 15 12 *","recurring":false,"durable":false,"nextFireAt":3000000}}`
	cronLater     = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c2","type":"tool_result","content":"Scheduled one-shot task 7fc1f8b9 (17 0 17 12 *)."}]},"toolUseResult":{"id":"7fc1f8b9","humanSchedule":"17 0 17 12 *","recurring":false,"durable":false,"nextFireAt":5000000}}`
	cronEvery     = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c3","type":"tool_result","content":"Scheduled recurring task 1a2b3c4d (7 * * * *)."}]},"toolUseResult":{"id":"1a2b3c4d","humanSchedule":"7 * * * *","recurring":true,"durable":false,"nextFireAt":1000000}}`
	cronDurable   = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_c4","type":"tool_result","content":"Scheduled."}]},"toolUseResult":{"id":"d0d0d0d0","humanSchedule":"7 * * * *","recurring":true,"durable":true,"nextFireAt":1000000}}`
	cronDelCalled = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_del","name":"CronDelete","input":{"id":"7fc1f8b9"}}]}}`
	cronDeleted   = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_del","type":"tool_result","content":"Cancelled job 7fc1f8b9."}]},"toolUseResult":{"id":"7fc1f8b9"}}`
	// Another tool's result naming a bare id cancels nothing.
	otherCancelled = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_x","type":"tool_result","content":"Cancelled job 9650a388."}]},"toolUseResult":{"id":"9650a388"}}`
)

// A session-only timer is armed until a one-shot's time passes or a delete
// cancels it; a durable one outlives the process and is not counted. None of
// them is background work.
func TestBackgroundFollowsArmedTimers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conv.jsonl")
	b := NewBackground()
	before := time.UnixMilli(2000000) // before either one-shot fires
	appendLines(t, path, cronOnce, cronLater, cronEvery, cronDurable, otherCancelled)
	armed := func(now time.Time) []string {
		t.Helper()
		ids, ok := b.Armed(path, now)
		if !ok {
			t.Fatal("Armed could not read the transcript")
		}
		return ids
	}
	if got, want := armed(before), []string{"1a2b3c4d", "7fc1f8b9", "9650a388"}; !slices.Equal(got, want) {
		t.Fatalf("armed = %v, want %v", got, want)
	}
	if got := pendingNow(t, b, path); len(got) != 0 {
		t.Fatalf("timers read as background work: %v", got)
	}
	appendLines(t, path, cronDelCalled, cronDeleted)
	if got, want := armed(before), []string{"1a2b3c4d", "9650a388"}; !slices.Equal(got, want) {
		t.Fatalf("after the delete armed = %v, want %v", got, want)
	}
	// Past the one-shot's time it has fired and gone; the recurring one stays.
	if got, want := armed(time.UnixMilli(3000000+1)), []string{"1a2b3c4d"}; !slices.Equal(got, want) {
		t.Fatalf("after the one-shot fired armed = %v, want %v", got, want)
	}
	// A recurring timer expires on its own after 30 days.
	if got := armed(time.UnixMilli(1000000).Add(31 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("a month on armed = %v, want none", got)
	}
	// A launch whose output quotes a timer's words is still a launch.
	appendLines(t, path, `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_b9","type":"tool_result","content":"Cancelled job x."}]},"toolUseResult":{"stdout":"Cancelled job x.","backgroundTaskId":"bquoted"}}`)
	if got := pendingNow(t, b, path); !slices.Equal(got, []string{"bquoted"}) {
		t.Fatalf("pending = %v, want the launch that quoted a timer", got)
	}
}
