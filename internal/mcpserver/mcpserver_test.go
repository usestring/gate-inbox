// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/extension/all"
	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

type fakeTerminalCommands struct {
	listed      []sessioncmd.Terminal
	created     sessioncmd.Terminal
	screen      sessioncmd.TerminalScreen
	createdOpts sessioncmd.CreateTerminalOptions
	sentID      string
	sentCommand string
	sentKeys    []string
	readID      string
	closedID    string
	err         error
}

func (f *fakeTerminalCommands) List(string) ([]sessioncmd.Terminal, error) {
	return f.listed, f.err
}

func (f *fakeTerminalCommands) Create(_ string, opts sessioncmd.CreateTerminalOptions) (sessioncmd.Terminal, error) {
	f.createdOpts = opts
	return f.created, f.err
}

// The fake decides the input kind the way the real layer does, since the
// front is only allowed to report what it was handed.
func (f *fakeTerminalCommands) Send(_ string, id, command string, keys []string) (sessioncmd.TerminalInput, error) {
	f.sentID = id
	f.sentCommand = command
	f.sentKeys = append([]string(nil), keys...)
	sent := "keys"
	if strings.TrimSpace(command) != "" {
		sent = "command"
	}
	return sessioncmd.TerminalInput{TerminalID: id, Sent: sent}, f.err
}

func (f *fakeTerminalCommands) Read(_ string, id string) (sessioncmd.TerminalScreen, error) {
	f.readID = id
	return f.screen, f.err
}

func (f *fakeTerminalCommands) Close(_ string, id string) error {
	f.closedID = id
	return f.err
}

type fakeSessionCommands struct {
	dismissedID    string
	dismissMessage string
	dismissSubject string
	relayQuestion  string
	repliedTo      int64
	waitedReceipt  *int64
	cleanup        sessioncmd.CleanupOptions
	listed         []sessioncmd.Session
	listOpts       sessioncmd.ListOptions
	listCursor     string
	created        sessioncmd.Session
	screen         sessioncmd.SessionScreen
	groups         []sessioncmd.Group
	createdOpts    sessioncmd.CreateSessionOptions
	sentID         string
	sentMessage    string
	sentSubject    string
	sentInterrupt  bool
	readID         string
	readOpts       sessioncmd.ReadOptions
	placedID       string
	placedUnder    string
	groupedIDs     []string
	groupedTo      *string
	statusID       int64
	waitedID       string
	waitedIDs      []string
	waitedChildren bool
	waitedUntil    []string
	waitedTimeout  time.Duration
	waitedDigest   bool
	tasks          []sessioncmd.Task
	taskListOpts   sessioncmd.TaskListOptions
	taskTitle      string
	taskBody       string
	taskDeps       []string
	taskAssignee   string
	claimedTaskID  string
	claimOpts      sessioncmd.ClaimOptions
	settledTaskID  string
	finishNote     string
	deleteForce    bool
	pruneOpts      sessioncmd.TaskPruneOptions
	reservedPaths  []string
	reservedMode   string
	reservedTTL    time.Duration
	releasedPaths  []string
	reservations   []sessioncmd.Reservation
	revivedID      string
	grantedID      string
	grantReq       sessioncmd.GrantRequest
	grantMessage   string
	migratedID     string
	migratedOpts   sessioncmd.MigrateOptions
	killedID       string
	archivedID     string
	archived       bool
	mutedID        string
	snoozedUntil   time.Time
	snoozeOn       bool
	followUpsOn    bool
	followUp       followUpCalls
	muted          bool
	groupPath      string
	groupDir       string
	err            error
	answeredID     string
	answeredWith   string
	answeredAll    []sessioncmd.QuestionAnswer
	answeredKeys   []string
	answeredSubmit bool
	answeredRelay  bool
	answerSelected string

	// What switch_account forwarded. Kept apart from the run above so the
	// longest name here does not re-space every field beside it.
	switchedID      string
	switchedAccount string

	// A create that holds until released, so a test can cancel the call
	// while the launch is still running, and what was withdrawn after it.
	createStarted chan struct{}
	createRelease chan struct{}
	withdrawn     chan string
}

func (f *fakeSessionCommands) List(_ string, opts sessioncmd.ListOptions) (sessioncmd.SessionList, error) {
	f.listOpts = opts
	return sessioncmd.SessionList{Sessions: f.listed, Matched: len(f.listed), Returned: len(f.listed), Truncated: f.listCursor != "", Cursor: f.listCursor}, f.err
}

func (f *fakeSessionCommands) Create(_ string, opts sessioncmd.CreateSessionOptions) (sessioncmd.Session, error) {
	f.createdOpts = opts
	if f.createStarted != nil {
		close(f.createStarted)
		<-f.createRelease
	}
	return f.created, f.err
}

func (f *fakeSessionCommands) Withdraw(_ string, id string) error {
	if f.withdrawn != nil {
		f.withdrawn <- id
	}
	return f.err
}

func (f *fakeSessionCommands) SendAttested(_ string, id, message, subject string, interrupt bool, question string) (sessioncmd.SendResult, error) {
	f.relayQuestion = question
	return f.Send("", id, message, subject, interrupt)
}

func (f *fakeSessionCommands) Send(_ string, id, message, subject string, interrupt bool) (sessioncmd.SendResult, error) {
	f.sentID = id
	f.sentMessage = message
	f.sentSubject = subject
	f.sentInterrupt = interrupt
	return sessioncmd.SendResult{MessageID: 7, QueuePosition: 1, ManagerAwake: true}, f.err
}

func (f *fakeSessionCommands) SendReply(caller, id, message, subject string, interrupt bool, inReplyTo int64) (sessioncmd.SendResult, error) {
	f.repliedTo = inReplyTo
	return f.Send(caller, id, message, subject, interrupt)
}

func (f *fakeSessionCommands) Wait(_ context.Context, _ string, opts sessioncmd.WaitOptions) (sessioncmd.WaitResult, error) {
	f.waitedReceipt = opts.MessageID
	if opts.MessageID != nil {
		return sessioncmd.WaitResult{
			Receipt: &sessioncmd.MessageReceipt{
				MessageID: *opts.MessageID, SessionID: "a1b2c3d4", State: "replied",
				Reply: &sessioncmd.MessageReply{MessageID: 8, Body: "tests passed"},
			},
			Reached: true,
			Outcome: sessioncmd.WaitReached,
		}, f.err
	}
	f.waitedIDs = opts.SessionIDs
	f.waitedChildren = opts.Children
	f.waitedUntil = opts.Until
	f.waitedTimeout = opts.Timeout
	f.waitedDigest = opts.IncludeDigest
	f.waitedID = ""
	if len(opts.SessionIDs) > 0 {
		f.waitedID = opts.SessionIDs[0]
	}
	arrived := sessioncmd.Session{ID: f.waitedID, Name: "payments-retry", Tool: "claude", Status: "finished"}
	result := sessioncmd.WaitResult{
		Session:  arrived,
		Reached:  true,
		Outcome:  sessioncmd.WaitReached,
		Waited:   "3s",
		Standing: []sessioncmd.WaitStanding{{Session: arrived, Outcome: sessioncmd.WaitReached}},
	}
	if opts.IncludeDigest {
		result.Digest, result.Cursor = &f.screen.Digest, f.screen.Cursor
	}
	return result, f.err
}

func (f *fakeSessionCommands) MessageStatus(_ string, messageID int64) (sessioncmd.MessageState, error) {
	f.statusID = messageID
	return sessioncmd.MessageState{MessageID: messageID, SessionID: "a1b2c3d4", State: "delivered"}, f.err
}

func (f *fakeSessionCommands) ReadWithOptions(_ string, id string, opts sessioncmd.ReadOptions) (sessioncmd.SessionScreen, error) {
	f.readID, f.readOpts = id, opts
	return f.screen, f.err
}

func (f *fakeSessionCommands) SendChildrenAbout(_ string, message, subject string) (sessioncmd.ChildSend, error) {
	f.sentMessage, f.sentSubject = message, subject
	return sessioncmd.ChildSend{Queued: 1, Deliveries: []sessioncmd.ChildDelivery{{SessionID: "kid-a", Name: "kid-a", MessageID: 1}}}, f.err
}

func (f *fakeSessionCommands) CleanupChildren(_ string, opts sessioncmd.CleanupOptions) (sessioncmd.ChildCleanup, error) {
	f.cleanup = opts
	return sessioncmd.ChildCleanup{Archived: 1, Children: []sessioncmd.ChildCleaned{{SessionID: "kid-a", Name: "kid-a", Status: "finished", Archived: true}}}, f.err
}

func (f *fakeSessionCommands) AdoptSession(_ string, id string) (sessioncmd.Session, error) {
	f.placedID, f.placedUnder = id, "caller"
	return sessioncmd.Session{ID: id, Name: "child", ParentID: "caller"}, f.err
}

func (f *fakeSessionCommands) ReleaseSession(_ string, id string) (sessioncmd.Session, error) {
	f.placedID, f.placedUnder = id, ""
	return sessioncmd.Session{ID: id, Name: "child"}, f.err
}

// GroupSessions refuses an id starting "nested" the way the engine refuses a
// child, so the tool's reporting of a partial failure can be checked.
func (f *fakeSessionCommands) GroupSessions(_ string, ids []string, group string) (sessioncmd.GroupResult, error) {
	f.groupedIDs, f.groupedTo = ids, &group
	result := sessioncmd.GroupResult{Group: group}
	for _, id := range ids {
		if strings.HasPrefix(id, "nested") {
			result.Sessions = append(result.Sessions, sessioncmd.GroupedSession{Requested: id, Error: "session " + id + " is nested under session lead0001"})
			result.Failed++
			continue
		}
		result.Sessions = append(result.Sessions, sessioncmd.GroupedSession{
			Requested: id, ID: id, Name: "row-" + id, Moved: true,
		})
	}
	return result, f.err
}

func (f *fakeSessionCommands) Answer(_ string, id, reply string, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.answeredID, f.answeredWith, f.answeredRelay = id, reply, relay
	return sessioncmd.AnsweredQuestion{SessionID: id, Name: "child", Answer: reply, Selected: f.answerSelected}, f.err
}

func (f *fakeSessionCommands) AnswerAll(_ string, id string, answers []sessioncmd.QuestionAnswer, submit, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.answeredID, f.answeredAll, f.answeredSubmit, f.answeredRelay = id, answers, submit, relay
	return sessioncmd.AnsweredQuestion{SessionID: id, Name: "child", Submitted: submit}, f.err
}

func (f *fakeSessionCommands) GrantAndSend(_ string, id string, req sessioncmd.GrantRequest, message string) (sessioncmd.GrantResult, error) {
	f.grantedID, f.grantReq, f.grantMessage = id, req, message
	return sessioncmd.GrantResult{Target: f.created, Action: "granted"}, f.err
}

func (f *fakeSessionCommands) AnswerKeys(_ string, id string, keys []string, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.answeredID, f.answeredKeys, f.answeredRelay = id, keys, relay
	return sessioncmd.AnsweredQuestion{SessionID: id, Name: "child", Changed: true}, f.err
}

func (f *fakeSessionCommands) Revive(_ string, id string) (sessioncmd.Session, error) {
	f.revivedID = id
	return f.created, f.err
}

func (f *fakeSessionCommands) SwitchAccount(_ string, id string, account string) (sessioncmd.Session, error) {
	f.switchedID, f.switchedAccount = id, account
	return f.created, f.err
}

func (f *fakeSessionCommands) Migrate(_ string, id string, opts sessioncmd.MigrateOptions) (sessioncmd.Session, error) {
	f.migratedID = id
	f.migratedOpts = opts
	return f.created, f.err
}

func (f *fakeSessionCommands) Kill(_ string, id string, _ extension.KillSource) (sessioncmd.Session, error) {
	f.killedID = id
	return f.created, f.err
}

// The row an archive returns carries the state it landed in, which is what
// the front reads its verb off.
func (f *fakeSessionCommands) Archive(_ string, id string, archived bool) (sessioncmd.Session, error) {
	f.archivedID = id
	f.archived = archived
	updated := f.created
	updated.Archived = archived
	return updated, f.err
}

func (f *fakeSessionCommands) Mute(_ string, id string, muted bool) (sessioncmd.Session, error) {
	f.mutedID = id
	f.muted = muted
	updated := f.created
	updated.Muted = muted
	return updated, f.err
}

func (f *fakeSessionCommands) Snooze(_ string, id string, until time.Time) (sessioncmd.Session, error) {
	f.mutedID, f.muted, f.snoozedUntil = id, true, until
	updated := f.created
	updated.Muted, updated.MutedUntil = true, until.Format(time.RFC3339)
	return updated, f.err
}

func (f *fakeSessionCommands) SnoozeEnabled() bool { return f.snoozeOn }

// followUpCalls is what the follow-up methods were handed.
type followUpCalls struct {
	caller, cancelled string
	spec              followup.Spec
}

func (f *fakeSessionCommands) FollowUpsEnabled() bool { return f.followUpsOn }
func (f *fakeSessionCommands) ScheduleFollowUp(sessionID string, spec followup.Spec) (sessioncmd.FollowUpResult, error) {
	f.followUp.caller, f.followUp.spec = sessionID, spec
	return sessioncmd.FollowUpResult{FollowUp: sessioncmd.FollowUpInfo{ID: 1, SessionID: sessionID, Note: spec.Note, State: "pending"}, Sleep: "end your turn now"}, nil
}
func (f *fakeSessionCommands) FollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, bool, error) {
	return sessioncmd.FollowUpInfo{}, false, nil
}
func (f *fakeSessionCommands) CancelFollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, error) {
	f.followUp.cancelled = sessionID
	return sessioncmd.FollowUpInfo{ID: 1, SessionID: sessionID, State: "cancelled"}, nil
}

// mute_session with for or until is a snooze: the end is worked out and
// handed to its own call, and an unmute that also names an end is refused
// rather than guessed at.
func TestMuteSessionSnoozesWithForOrUntil(t *testing.T) {
	fake := &fakeSessionCommands{snoozeOn: true}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, fake))

	asked := time.Now()
	text, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4", "for": "90m"})
	if isError {
		t.Fatalf("mute_session for: %s", text)
	}
	if left := fake.snoozedUntil.Sub(asked); fake.mutedID != "a1b2c3d4" || left < 90*time.Minute || left > 91*time.Minute {
		t.Fatalf("snoozed %q for %v, want 90m", fake.mutedID, left)
	}
	if !strings.HasPrefix(text, "muted until ") {
		t.Fatalf("result = %q, want it to say when the session is back", text)
	}

	*fake = fakeSessionCommands{}
	if text, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4", "muted": false, "until": "2999-01-02"}); !isError || !strings.Contains(text, "muted false unmutes") {
		t.Fatalf("an unmute with an end = %q (error %v), want it refused", text, isError)
	}
	if text, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4", "for": "1h", "until": "2999-01-02"}); !isError || !strings.Contains(text, "not both") {
		t.Fatalf("a snooze with a length and an end = %q (error %v), want it refused", text, isError)
	}
	if fake.mutedID != "" {
		t.Fatal("a refused snooze reached the session")
	}

	if text, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4"}); isError || !strings.HasPrefix(text, "muted ") || !fake.snoozedUntil.IsZero() {
		t.Fatalf("a plain mute = %q (error %v, snoozed until %v), want a mute with no end", text, isError, fake.snoozedUntil)
	}
}

// Timed snooze ships off. Off, mute_session's schema and description offer
// no snooze, a call that names an end anyway is refused before it reaches
// the session, and a plain mute still works. On, both fields are there.
func TestMuteSessionOffersNoSnoozeWhileTheExperimentIsOff(t *testing.T) {
	muteTool := func(fake *fakeSessionCommands) (*mcp.ClientSession, *mcp.Tool) {
		t.Helper()
		session := connectServer(t, newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, fake))
		listed, err := session.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		for _, tool := range listed.Tools {
			if tool.Name == "mute_session" {
				return session, tool
			}
		}
		t.Fatal("mute_session is not listed")
		return nil, nil
	}

	fake := &fakeSessionCommands{}
	session, tool := muteTool(fake)
	schema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(schema), `"for"`) || strings.Contains(string(schema), `"until"`) {
		t.Fatalf("mute_session's schema offers a snooze while the experiment is off: %s", schema)
	}
	if strings.Contains(strings.ToLower(tool.Description), "snooze") {
		t.Fatalf("mute_session's description offers a snooze while the experiment is off: %s", tool.Description)
	}
	if _, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4", "for": "1h"}); !isError {
		t.Fatal("mute_session with for while off was not refused")
	}
	if !fake.snoozedUntil.IsZero() {
		t.Fatal("mute_session snoozed while the experiment is off")
	}
	if text, isError := callText(t, session, "mute_session", map[string]any{"session_id": "a1b2c3d4"}); isError || fake.mutedID != "a1b2c3d4" || !fake.snoozedUntil.IsZero() {
		t.Fatalf("a plain mute while off = %q (error %v)", text, isError)
	}

	_, tool = muteTool(&fakeSessionCommands{snoozeOn: true})
	schema, err = json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(schema), `"for"`) || !strings.Contains(string(schema), `"until"`) || !strings.Contains(tool.Description, "snooze") {
		t.Fatalf("mute_session with the experiment on offers no snooze: %s\n%s", tool.Description, schema)
	}
}

// A session snoozes itself through mute_session by leaving session_id out,
// which only the experiment's schema allows and describes. Off, the tool is
// exactly what it was: session_id required, and not a word about muting
// yourself.
func TestMuteSessionLetsASessionSnoozeItselfOnlyWhileTheExperimentIsOn(t *testing.T) {
	listTool := func(fake *fakeSessionCommands) (*mcp.ClientSession, *mcp.Tool, map[string]any) {
		t.Helper()
		session := connectServer(t, newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, fake))
		listed, err := session.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		for _, tool := range listed.Tools {
			if tool.Name == "mute_session" {
				raw, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				var schema map[string]any
				if err := json.Unmarshal(raw, &schema); err != nil {
					t.Fatal(err)
				}
				return session, tool, schema
			}
		}
		t.Fatal("mute_session is not listed")
		return nil, nil, nil
	}
	requires := func(schema map[string]any, field string) bool {
		list, _ := schema["required"].([]any)
		for _, name := range list {
			if name == field {
				return true
			}
		}
		return false
	}

	_, off, offSchema := listTool(&fakeSessionCommands{})
	if off.Description != muteSessionAbout+muteSessionUse {
		t.Fatalf("mute_session's description changed while the experiment is off: %q", off.Description)
	}
	if !requires(offSchema, "session_id") {
		t.Fatalf("session_id is optional while the experiment is off: %v", offSchema)
	}

	fake := &fakeSessionCommands{snoozeOn: true}
	session, on, onSchema := listTool(fake)
	if requires(onSchema, "session_id") {
		t.Fatalf("session_id is still required with the experiment on: %v", onSchema)
	}
	for _, want := range []string{"Omit session_id to snooze yourself", "at most 24h", "CI", "never when you have a question", "message from the user lifts it"} {
		if !strings.Contains(on.Description, want) {
			t.Fatalf("mute_session's description lacks %q: %s", want, on.Description)
		}
	}
	if text, isError := callText(t, session, "mute_session", map[string]any{"for": "30m"}); isError || fake.mutedID != "" || fake.snoozedUntil.IsZero() {
		t.Fatalf("a self-snooze = %q (error %v, target %q, until %v), want a snooze of no named target", text, isError, fake.mutedID, fake.snoozedUntil)
	}
}

func (f *fakeSessionCommands) Tasks(_ string, opts sessioncmd.TaskListOptions) (sessioncmd.TaskList, error) {
	f.taskListOpts = opts
	return sessioncmd.TaskList{Tasks: f.tasks, Matched: len(f.tasks), Returned: len(f.tasks)}, f.err
}

func (f *fakeSessionCommands) CreateTask(_ string, spec sessioncmd.TaskSpec) (sessioncmd.Task, error) {
	f.taskTitle = spec.Title
	f.taskBody = spec.Body
	f.taskDeps = spec.DependsOn
	f.taskAssignee = spec.Assignee
	return sessioncmd.Task{ID: "t1", Title: spec.Title, State: "pending"}, f.err
}

func (f *fakeSessionCommands) AssignTask(_ string, taskID, assignee string) (sessioncmd.Task, error) {
	f.settledTaskID = taskID
	f.taskAssignee = assignee
	return sessioncmd.Task{ID: taskID, Title: "fix retries", State: "pending", Assignee: assignee}, f.err
}

func (f *fakeSessionCommands) ClaimTask(_ string, taskID string, opts sessioncmd.ClaimOptions) (sessioncmd.Task, error) {
	f.claimedTaskID = taskID
	f.claimOpts = opts
	return sessioncmd.Task{ID: "t1", Title: "fix retries", State: "in_progress", Mine: true}, f.err
}

func (f *fakeSessionCommands) FinishTask(_ string, taskID, note string) (sessioncmd.TaskFinish, error) {
	f.settledTaskID, f.finishNote = taskID, note
	return sessioncmd.TaskFinish{
		Task:      sessioncmd.Task{ID: taskID, Title: "fix retries", State: "done", Note: note},
		Unblocked: []sessioncmd.Task{{ID: "t2", Title: "ship retries", State: "pending"}},
		Notified:  "lead0001",
	}, f.err
}

func (f *fakeSessionCommands) ReleaseTask(_ string, taskID string) (sessioncmd.Task, error) {
	f.settledTaskID = taskID
	return sessioncmd.Task{ID: taskID, Title: "fix retries", State: "pending"}, f.err
}

func (f *fakeSessionCommands) DeleteTask(_ string, taskID string, force bool) (sessioncmd.TaskDeletion, error) {
	f.settledTaskID, f.deleteForce = taskID, force
	return sessioncmd.TaskDeletion{
		Task:      sessioncmd.Task{ID: taskID, Title: "fix retries", State: "pending"},
		Unblocked: []sessioncmd.Task{{ID: "t9", Title: "ship retries", State: "pending"}},
	}, f.err
}

func (f *fakeSessionCommands) PruneTasks(_ string, opts sessioncmd.TaskPruneOptions) (sessioncmd.TaskPrune, error) {
	f.pruneOpts = opts
	return sessioncmd.TaskPrune{
		DryRun: !opts.Delete, OlderThanDays: 14, Count: 1,
		Tasks: []sessioncmd.Task{{ID: "old1", Title: "stale plan", State: "pending"}},
	}, f.err
}

func (f *fakeSessionCommands) Reserve(_ string, patterns []string, mode, note string, ttl time.Duration) (sessioncmd.ReserveResult, error) {
	f.reservedPaths = patterns
	f.reservedMode = mode
	f.reservedTTL = ttl
	return sessioncmd.ReserveResult{
		Reserved:  []sessioncmd.Reservation{{Pattern: patterns[0], Mode: "exclusive", Holder: "lead", ExpiresIn: "30m0s", Mine: true}},
		Conflicts: []sessioncmd.Reservation{{Pattern: "internal/store/store.go", Mode: "exclusive", Holder: "worker", ExpiresIn: "12m0s", Note: "adding a table"}},
	}, f.err
}

func (f *fakeSessionCommands) ReleaseFiles(_ string, patterns []string) (int, error) {
	f.releasedPaths = patterns
	return len(patterns), f.err
}

func (f *fakeSessionCommands) Reservations(string) ([]sessioncmd.Reservation, error) {
	return f.reservations, f.err
}

func (f *fakeSessionCommands) Groups(string) ([]sessioncmd.Group, error) {
	return f.groups, f.err
}

func (f *fakeSessionCommands) CreateGroup(_ string, path, directory string, _ bool) (sessioncmd.Group, error) {
	f.groupPath = path
	f.groupDir = directory
	return sessioncmd.Group{Path: path, Directory: directory}, f.err
}

func (f *fakeSessionCommands) DeleteGroup(_ string, path string) (sessioncmd.GroupRemoval, error) {
	f.groupPath = path
	return sessioncmd.GroupRemoval{Removed: []string{path}, Moved: []string{"a1b2c3d4"}}, f.err
}

func connect(t *testing.T, configDir, sessionID string) *mcp.ClientSession {
	t.Helper()
	// A tool call's token row is written in the background, and a write that
	// lands while t.TempDir is being removed fails the test.
	t.Cleanup(func() { tokentelemetry.CloseDir(configDir, 5*time.Second) })
	return connectServer(t, NewServer(configDir, sessionID, "test", all.Extensions(), ""))
}

func connectServer(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callTool(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", tool, err)
	}
	return result
}

func callText(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	result := callTool(t, session, tool, args)
	var text strings.Builder
	for _, content := range result.Content {
		if tc, ok := content.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return text.String(), result.IsError
}

func TestListsAllTools(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{
		"rename",
		"list_terminals", "create_terminal", "send_terminal", "read_terminal", "close_terminal",
	} {
		if !names[want] {
			t.Fatalf("missing tool %q in %v", want, names)
		}
	}
	// The review screen is gone, so an agent must no longer be offered
	// tools that declare what it would have shown. review_comment drafts
	// onto a pull request's review, which is a different thing.
	for name := range names {
		if strings.Contains(name, "review") && name != "review_comment" {
			t.Fatalf("the server still offers %q", name)
		}
	}
}

// The errors this server returns tell an agent what to call next, and it
// can only call the tools this server registered.
func TestTheMCPVocabularyNamesRealTools(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, tool := range tools.Tools {
		registered[tool.Name] = true
	}
	words := reflect.ValueOf(sessioncmd.MCPVocabulary())
	for index := range words.NumField() {
		phrase := words.Field(index).String()
		field := words.Type().Field(index).Name
		// A phrase may carry an argument, as archive_session does; the tool
		// is the first word of it.
		tool, _, _ := strings.Cut(phrase, " ")
		if !registered[tool] {
			t.Fatalf("%s names %q, which this server does not serve: %v", field, tool, registered)
		}
	}
}

// A schema tag is a literal, so raising a constant would leave the tools
// advertising the old ceiling while the shell front rewrote its own help.
func TestSchemaBoundsMatchTheirConstants(t *testing.T) {
	bounds := []struct {
		args  any
		field string
		want  string
	}{
		{reserveFilesArgs{}, "TTLM", fmt.Sprintf("default %d, maximum %d",
			int(sessioncmd.DefaultReservationTTL.Minutes()), int(sessioncmd.MaxReservationTTL.Minutes()))},
		{waitSessionArgs{}, "TimeoutS", fmt.Sprintf("default %d, maximum %d",
			int(sessioncmd.DefaultWaitTimeout.Seconds()), int(sessioncmd.MaxWaitTimeout.Seconds()))},
		{listSessionsArgs{}, "Limit", fmt.Sprintf("default %d, maximum %d",
			sessioncmd.DefaultSessionLimit, sessioncmd.MaxSessionLimit)},
	}
	for _, bound := range bounds {
		field, ok := reflect.TypeOf(bound.args).FieldByName(bound.field)
		if !ok {
			t.Fatalf("%T has no field %s", bound.args, bound.field)
		}
		if schema := field.Tag.Get("jsonschema"); !strings.Contains(schema, bound.want) {
			t.Errorf("%T.%s describes itself as %q, which does not state %q", bound.args, bound.field, schema, bound.want)
		}
	}
}

func TestServerTeachesProactiveTerminalWorkflow(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	instructions := session.InitializeResult().Instructions
	for _, want := range []string{
		"without waiting to be asked",
		"SSH",
		"one-shot",
		"list_terminals",
		"create_terminal",
		"send_terminal",
		"read_terminal",
		"close_terminal",
		"reuse a running terminal",
		"nests under this session",
	} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("server instructions do not teach %q:\n%s", want, instructions)
		}
	}
}

func TestTerminalDescriptionsTeachWhenAndHowToChainTools(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range listed.Tools {
		descriptions[tool.Name] = tool.Description
	}
	for tool, wants := range map[string][]string{
		"list_terminals":  {"human-visible", "Reuse", "create_terminal"},
		"create_terminal": {"SSH", "one-shot", "nests", "close_terminal"},
		"close_terminal":  {"finished", "kills", "SSH"},
		"send_terminal":   {"create_terminal", "read_terminal", "executes on the user's machine"},
		"read_terminal":   {"after send_terminal", "monitor ongoing work"},
	} {
		for _, want := range wants {
			if !strings.Contains(descriptions[tool], want) {
				t.Errorf("%s description does not contain %q: %s", tool, want, descriptions[tool])
			}
		}
	}
}

func TestTerminalToolsExposeStructuredResultsAndForwardArguments(t *testing.T) {
	group := "backend"
	fake := &fakeTerminalCommands{
		listed: []sessioncmd.Terminal{{
			ID: "a1b2c3d4", Name: "terminal-a1b2", Group: group,
			Directory: "/work", Status: "idle", Running: true,
		}},
		created: sessioncmd.Terminal{
			ID: "e5f6a7b8", Name: "terminal-e5f6", Group: group,
			Directory: "/tmp", Status: "starting", Running: true,
		},
		screen: sessioncmd.TerminalScreen{
			Terminal: sessioncmd.Terminal{ID: "a1b2c3d4", Name: "terminal-a1b2", Running: true},
			Output:   "build complete",
		},
	}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", fake, &fakeSessionCommands{}))

	listed := callTool(t, session, "list_terminals", map[string]any{})
	if listed.IsError || listed.StructuredContent == nil {
		t.Fatalf("list_terminals = %+v", listed)
	}
	if text, _ := callText(t, session, "list_terminals", map[string]any{}); !strings.Contains(text, "terminal-a1b2") {
		t.Fatalf("list text = %q", text)
	}

	created := callTool(t, session, "create_terminal", map[string]any{"group": group, "directory": "/tmp"})
	if created.IsError || created.StructuredContent == nil {
		t.Fatalf("create_terminal = %+v", created)
	}
	if fake.createdOpts.Group == nil || *fake.createdOpts.Group != group || fake.createdOpts.Directory != "/tmp" {
		t.Fatalf("create args = %+v", fake.createdOpts)
	}

	if text, isError := callText(t, session, "send_terminal", map[string]any{
		"terminal_id": "a1b2c3d4", "command": "go test ./...",
	}); isError || !strings.Contains(text, "sent command") {
		t.Fatalf("send command = %q, isError=%v", text, isError)
	}
	if fake.sentID != "a1b2c3d4" || fake.sentCommand != "go test ./..." || len(fake.sentKeys) != 0 {
		t.Fatalf("send command args = id %q command %q keys %v", fake.sentID, fake.sentCommand, fake.sentKeys)
	}

	if _, isError := callText(t, session, "send_terminal", map[string]any{
		"terminal_id": "a1b2c3d4", "keys": []string{"C-c", "Enter"},
	}); isError {
		t.Fatal("send keys returned an error")
	}
	if fake.sentCommand != "" || strings.Join(fake.sentKeys, ",") != "C-c,Enter" {
		t.Fatalf("send key args = command %q keys %v", fake.sentCommand, fake.sentKeys)
	}

	if text, isError := callText(t, session, "read_terminal", map[string]any{"terminal_id": "a1b2c3d4"}); isError || text != "build complete" {
		t.Fatalf("read = %q, isError=%v", text, isError)
	}
	if fake.readID != "a1b2c3d4" {
		t.Fatalf("read id = %q", fake.readID)
	}
}

func TestCloseTerminalForwardsID(t *testing.T) {
	fake := &fakeTerminalCommands{}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", fake, &fakeSessionCommands{}))
	text, isError := callText(t, session, "close_terminal", map[string]any{"terminal_id": "a1b2c3d4"})
	if isError || !strings.Contains(text, "closed terminal a1b2c3d4") {
		t.Fatalf("close_terminal = %q, isError=%v", text, isError)
	}
	if fake.closedID != "a1b2c3d4" {
		t.Fatalf("closed id = %q", fake.closedID)
	}
}

func TestCreateTerminalForwardsNest(t *testing.T) {
	fake := &fakeTerminalCommands{
		created: sessioncmd.Terminal{ID: "e5f6a7b8", Name: "terminal-e5f6"},
	}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", fake, &fakeSessionCommands{}))

	if created := callTool(t, session, "create_terminal", map[string]any{}); created.IsError {
		t.Fatalf("create_terminal no args = %+v", created)
	}
	if fake.createdOpts.Nest != nil {
		t.Fatalf("omitted nest = %+v, want nil", fake.createdOpts.Nest)
	}

	if created := callTool(t, session, "create_terminal", map[string]any{"nest": false}); created.IsError {
		t.Fatalf("create_terminal nest false = %+v", created)
	}
	if fake.createdOpts.Nest == nil || *fake.createdOpts.Nest {
		t.Fatalf("nest false = %+v", fake.createdOpts.Nest)
	}
}

func TestTerminalToolAnnotationsDescribeLocalRisk(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool
	}
	for _, name := range []string{"list_terminals", "read_terminal"} {
		if annotations := tools[name].Annotations; annotations == nil || !annotations.ReadOnlyHint || annotations.OpenWorldHint == nil || *annotations.OpenWorldHint {
			t.Fatalf("%s annotations = %+v", name, annotations)
		}
		if tools[name].OutputSchema == nil {
			t.Fatalf("%s has no structured output schema", name)
		}
	}
	if annotations := tools["create_terminal"].Annotations; annotations == nil || annotations.DestructiveHint == nil || *annotations.DestructiveHint {
		t.Fatalf("create annotations = %+v", annotations)
	}
	if annotations := tools["send_terminal"].Annotations; annotations == nil || annotations.DestructiveHint == nil || !*annotations.DestructiveHint || annotations.OpenWorldHint == nil || !*annotations.OpenWorldHint {
		t.Fatalf("send annotations = %+v", annotations)
	}
	if tool := tools["close_terminal"]; tool == nil {
		t.Fatal("missing close_terminal")
	} else if annotations := tool.Annotations; annotations == nil || annotations.DestructiveHint == nil || !*annotations.DestructiveHint {
		t.Fatalf("close annotations = %+v", annotations)
	}
}

func TestTerminalToolErrorsAreToolErrors(t *testing.T) {
	fake := &fakeTerminalCommands{err: errors.New("terminal is not running")}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", fake, &fakeSessionCommands{}))
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"list_terminals", map[string]any{}},
		{"create_terminal", map[string]any{}},
		{"send_terminal", map[string]any{"terminal_id": "a1", "command": "pwd"}},
		{"read_terminal", map[string]any{"terminal_id": "a1"}},
		{"close_terminal", map[string]any{"terminal_id": "a1"}},
	} {
		text, isError := callText(t, session, call.name, call.args)
		if !isError || !strings.Contains(text, "not running") {
			t.Fatalf("%s = %q, isError=%v", call.name, text, isError)
		}
	}
}

// The default board, with naming prompts off, takes the rename: the setting
// only stops the board asking, and /rename reaches the board through this tool.
func TestRenameWritesMailbox(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)
	session := connect(t, configDir, "abc123")
	text, isError := callText(t, session, "rename", map[string]any{"name": "fix-auth-bug"})
	if isError || !strings.Contains(text, "fix-auth-bug") {
		t.Fatalf("rename = %q, isError=%v", text, isError)
	}
	content, err := os.ReadFile(hooks.NewManager(configDir).NameFile("abc123"))
	if err != nil || string(content) != "fix-auth-bug" {
		t.Fatalf("mailbox = %q, %v", content, err)
	}
}

func TestBadInputsReturnToolErrors(t *testing.T) {
	configDir := tmuxtest.ScratchDir(t)

	session := connect(t, configDir, "abc123")
	if text, isError := callText(t, session, "rename", map[string]any{"name": "  "}); !isError {
		t.Fatalf("empty name should error, got %q", text)
	}

	noSession := connect(t, configDir, "")
	if text, isError := callText(t, noSession, "rename", map[string]any{"name": "x"}); !isError || !strings.Contains(text, "GATE_INBOX_SESSION_ID") {
		t.Fatalf("missing session id should error, got %q", text)
	}
}

func TestListsFleetTools(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{
		"list_sessions", "create_session", "read_session", "send_session",
		"revive_session", "kill_session", "archive_session", "cleanup_children",
		"list_groups", "create_group", "delete_group", "message_status", "wait_for_session",
		"list_accounts", "list_providers", "switch_account",
		"task",
		"reserve_files", "release_files", "list_reservations",
	} {
		if !names[want] {
			t.Fatalf("missing tool %q in %v", want, names)
		}
	}
}

// A model already has a way to run work in parallel, and reads a list of
// sessions as that list unless the block says otherwise. What the tools
// reach is the user's machine, so the block names it: other CLIs, running
// whatever the user picked, outliving this conversation.
func TestServerTeachesThatSessionsAreOtherCLIsNotSubagents(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	instructions := session.InitializeResult().Instructions
	for _, want := range []string{
		"separate CLI processes",
		"never subagents of this conversation",
		"Codex",
	} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("server instructions do not teach %q:\n%s", want, instructions)
		}
	}
}

func TestServerTeachesDelegationWorkflow(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	instructions := session.InitializeResult().Instructions
	for _, want := range []string{
		"list_sessions",
		"create_session",
		"send_session",
		"without waiting to be asked",
		// Every CLI offers its own subagents, and a model reads its own
		// tool as the default unless the block names it and says why not.
		"not your CLI's built-in subagent tool",
		"Agent/Task", "spawn_agent", "opencode's subagent",
		"on the user's board",
		// The agentnudge hook denies only a write-capable Agent call, so the
		// block allows exactly what it lets through.
		"only a read-only lookup",
		// Briefing, steering, groups, reservations and archiving are left to
		// the tool descriptions (TestSessionDescriptionsTeachWhenAndHowToChainTools)
		// and the delegate skill, which say them in full.
	} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("server instructions do not teach %q:\n%s", want, instructions)
		}
	}
}

// OpenCode v2 loads no instruction file a launch can name, so its generated
// config starts this server with the steering flag, and the naming and
// delegation steering arrive inside this block. Every other launch carries
// its own and gets the shared block alone, which keeps it under Claude
// Code's cap.
func TestServerCarriesSteeringOnlyWhenAskedTo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[naming]\nask = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	steered := connectServer(t, NewServer(dir, "abc123", "test", all.Extensions(), "opencode")).InitializeResult().Instructions
	want, _ := mcpreg.ServerSteering("opencode", true)
	if !strings.HasPrefix(steered, withoutDelegation(serverInstructions)) || !strings.Contains(steered, want) {
		t.Fatalf("steered instructions are not the shared block plus the opencode steering:\n%s", steered)
	}
	plain := connect(t, t.TempDir(), "abc123").InitializeResult().Instructions
	if strings.Contains(plain, "# Session naming") || strings.Contains(plain, "# Delegating work") {
		t.Fatalf("an unsteered server carries launch steering:\n%s", plain)
	}
}

// Each CLI reads the delegation rule once: claude from this server's block,
// codex, opencode and pi from their launch steering, so their block leaves
// its own copy out. No tool description repeats it.
func TestEachCLIReadsTheDelegationRuleOnce(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name   string
		reads  string
		launch string
	}{
		{"claude", connectServer(t, NewProfileServer(dir, "abc123", "test", nil, "", ProfileCore)).InitializeResult().Instructions, ""},
		{"codex", connectServer(t, NewProfileServer(dir, "abc123", "test", nil, "codex", ProfileCore)).InitializeResult().Instructions, mcpreg.DelegationSteering("codex")},
		{"opencode", connectServer(t, NewProfileServer(dir, "abc123", "test", nil, "opencode", ProfileCore)).InitializeResult().Instructions, ""},
		{"pi", PiInstructions(dir), ""},
		{"claude adopted", AdoptedInstructions(), ""},
	} {
		if n := strings.Count(c.reads+c.launch, mcpreg.DelegationRule); n != 1 {
			t.Errorf("%s reads the delegation rule %d times, want once:\n%s", c.name, n, c.reads)
		}
	}
	listed, err := connect(t, dir, "abc123").ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if strings.Contains(tool.Description, "without asking for separate permission") {
			t.Errorf("%s description repeats the delegation rule", tool.Name)
		}
	}
}

func TestServerOmitsNamingSteeringByDefault(t *testing.T) {
	dir := t.TempDir()
	instructions := connectServer(t, NewServer(dir, "abc123", "test", all.Extensions(), "opencode")).InitializeResult().Instructions
	if strings.Contains(instructions, "# Session naming") {
		t.Fatalf("unasked server still carries naming steering:\n%s", instructions)
	}
	for _, want := range []string{"# Delegating work", "# Messages from the session that spawned you"} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("unasked server is missing %q:\n%s", want, instructions)
		}
	}
}

// The instruction block is the whole discovery mechanism: with it emptied,
// a model offered these same tools reaches for its own subagents instead.
// Claude Code truncates it at 2048 characters, and a block that overruns
// loses its tail there silently, so the length is part of the contract.
func TestServerInstructionsSurviveTheClientLimit(t *testing.T) {
	const claudeCodeLimit = 2048
	session := connect(t, t.TempDir(), "abc123")
	instructions := session.InitializeResult().Instructions
	if len(instructions) >= claudeCodeLimit {
		t.Fatalf("server instructions are %d characters; Claude Code truncates at %d, dropping the tail", len(instructions), claudeCodeLimit)
	}
	// The safety paragraph is the tail, and the one thing no tool
	// description repeats.
	if !strings.Contains(instructions, "acts on the user's machine") {
		t.Fatalf("the instructions no longer say these tools act on the user's machine:\n%s", instructions)
	}
}

func TestSessionDescriptionsTeachWhenAndHowToChainTools(t *testing.T) {
	session := connect(t, withFinishCheck(t, t.TempDir(), "on"), "abc123")
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range listed.Tools {
		descriptions[tool.Name] = tool.Description
	}
	for tool, wants := range map[string][]string{
		"list_sessions":    {"Call first", "create_session"},
		"create_session":   {"cannot see this conversation", "own checkout", "read_session", "never create a group for one", "relayed here"},
		"read_session":     {"after create_session", "current screen"},
		"send_session":     {"self-contained instruction", "at rest", "another agent rather than from the user", "message_status says delivered", "answer_session"},
		"answer_session":   {"word for word", "never its position", "relay true", "kill_session", "two minutes", "comma-separated"},
		"message_status":   {"delivered", "queued"},
		"wait_for_session": {"instead of calling read_session in a loop", "timeout is a normal answer", "reached false", "children true", "never wait on children one at a time", "standing"},
		"revive_session":   {"dead session"},
		"kill_session":     {"revive_session", "ask first"},
		"archive_session":  {"archived false"},
		"create_group":     {"list_groups", "parent", "Not for a fan-out"},
	} {
		for _, want := range wants {
			if !strings.Contains(descriptions[tool], want) {
				t.Errorf("%s description does not contain %q: %s", tool, want, descriptions[tool])
			}
		}
	}
	// create_session and list_sessions leave out the built-in subagent rule
	// and "list_sessions first", so the instructions must keep saying them.
	instructions := session.InitializeResult().Instructions
	for _, want := range []string{"not your CLI's built-in subagent tool", "list_sessions first"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("server instructions do not contain %q, which the tool descriptions no longer repeat", want)
		}
	}
	// The parts of a brief and the evidence a done report carries are each
	// stated in one description, and nowhere a session loads before it needs
	// them.
	for tool, wants := range map[string][]string{
		"create_session": {"the goal and why", "known or ruled out", "paths to read", "scope and its limits", "approvals it already has", "what to report back"},
		"report_status":  {"original objective", "verified the complete objective", "a completed subtask is progress", "never as a call of its own", "the check you ran and its result", "what is unverified"},
	} {
		for _, want := range wants {
			if !strings.Contains(descriptions[tool], want) {
				t.Errorf("%s description does not contain %q: %s", tool, want, descriptions[tool])
			}
		}
	}
}

func TestSessionToolsExposeStructuredResultsAndForwardArguments(t *testing.T) {
	group := "backend"
	fake := &fakeSessionCommands{
		listed: []sessioncmd.Session{{
			ID: "a1b2c3d4", Name: "payments-retry", Tool: "claude", Group: group,
			Directory: "/work", Status: "working", Running: true, Self: true,
		}},
		created: sessioncmd.Session{
			ID: "e5f6a7b8", Name: "payments-retry-fix", Tool: "codex", Group: group,
			Directory: "/work/tree", Status: "starting", Running: true,
		},
		screen: sessioncmd.SessionScreen{
			Session: sessioncmd.Session{ID: "a1b2c3d4", Name: "payments-retry", Running: true},
			Output:  "tests passing",
		},
		groups: []sessioncmd.Group{{Path: group, Directory: "/work", Sessions: 2}},
	}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, fake))

	listed := callTool(t, session, "list_sessions", map[string]any{})
	if listed.IsError || listed.StructuredContent == nil {
		t.Fatalf("list_sessions = %+v", listed)
	}
	if text, _ := callText(t, session, "list_sessions", map[string]any{}); !strings.Contains(text, "payments-retry") || !strings.Contains(text, "this session") {
		t.Fatalf("list text = %q", text)
	}
	if opts := fake.listOpts; opts.Parent != "" || len(opts.Status) != 0 || opts.IncludeArchived || opts.Limit != 0 {
		t.Fatalf("an unfiltered call invented filters: %+v", opts)
	}
	narrowed := callTool(t, session, "list_sessions", map[string]any{
		"parent": "me", "status": []string{"working", "waiting"},
		"include_archived": true, "limit": 5,
	})
	if narrowed.IsError {
		t.Fatalf("filtered list_sessions = %+v", narrowed)
	}
	if opts := fake.listOpts; opts.Parent != "me" || strings.Join(opts.Status, ",") != "working,waiting" ||
		!opts.IncludeArchived || opts.Limit != 5 {
		t.Fatalf("list filters reached the layer as %+v", fake.listOpts)
	}
	// The rendering and the structured rows carry the same sessions and the
	// SDK sends both, so a caller reading only the rows can drop the prose.
	structuredOnly, isError := callText(t, session, "list_sessions", map[string]any{"include_text": false})
	if isError || !strings.Contains(structuredOnly, "1 of 1 matching sessions") {
		t.Fatalf("structured-only list_sessions = %q, isError=%v", structuredOnly, isError)
	}
	// Not an empty rendering: the SDK backfills an empty Content with the
	// structured payload re-encoded, which costs more than the prose it
	// would have replaced.
	if strings.Contains(structuredOnly, "payments-retry") {
		t.Fatalf("include_text false still spelled the rows out: %q", structuredOnly)
	}

	created := callTool(t, session, "create_session", map[string]any{
		"name": "payments-retry-fix", "prompt": "fix the retry backoff",
		"tool": "codex", "group": group, "directory": "/work",
	})
	if created.IsError || created.StructuredContent == nil {
		t.Fatalf("create_session = %+v", created)
	}
	opts := fake.createdOpts
	if opts.Name != "payments-retry-fix" || opts.Prompt != "fix the retry backoff" || opts.Tool != "codex" {
		t.Fatalf("create args = %+v", opts)
	}
	if opts.Group == nil || *opts.Group != group || opts.Directory != "/work" {
		t.Fatalf("create target = %+v", opts)
	}
	if created := callTool(t, session, "create_session", map[string]any{
		"name": "column-worker", "prompt": "own the column",
		"tasks": []any{map[string]any{"id": "t1"}, map[string]any{"title": "backfill", "body": "every row", "depends_on": []string{"t1"}}},
	}); created.IsError {
		t.Fatalf("create_session with tasks = %+v", created)
	}
	wantTasks := []sessioncmd.SpawnTask{{ID: "t1"}, {Title: "backfill", Body: "every row", DependsOn: []string{"t1"}}}
	if !reflect.DeepEqual(fake.createdOpts.Tasks, wantTasks) {
		t.Fatalf("create_session tasks = %+v, want %+v", fake.createdOpts.Tasks, wantTasks)
	}

	if text, isError := callText(t, session, "send_session", map[string]any{
		"session_id": "a1b2c3d4", "message": "rebase on main",
	}); isError || !strings.Contains(text, "queued message 7") {
		t.Fatalf("send_session = %q, isError=%v", text, isError)
	}
	if fake.sentID != "a1b2c3d4" || fake.sentMessage != "rebase on main" {
		t.Fatalf("send args = id %q message %q", fake.sentID, fake.sentMessage)
	}

	if text, isError := callText(t, session, "message_status", map[string]any{"message_id": 7}); isError || !strings.Contains(text, "delivered") {
		t.Fatalf("message_status = %q, isError=%v", text, isError)
	}
	if fake.statusID != 7 {
		t.Fatalf("message_status reached the layer with id %d", fake.statusID)
	}

	if text, isError := callText(t, session, "read_session", map[string]any{"session_id": "a1b2c3d4"}); isError || !strings.Contains(text, "tests passing") {
		t.Fatalf("read_session = %q, isError=%v", text, isError)
	}
	// The cursor is the whole point of the second read, so a front that
	// dropped it would leave every caller silently re-reading whole panes.
	if _, isError := callText(t, session, "read_session", map[string]any{"session_id": "a1b2c3d4", "since": "conv-1@4096"}); isError {
		t.Fatal("read_session with a cursor returned an error")
	}
	if fake.readOpts.Since != "conv-1@4096" {
		t.Fatalf("read_session reached the layer with since %q", fake.readOpts.Since)
	}

	if text, isError := callText(t, session, "wait_for_session", map[string]any{
		"session_id": "a1b2c3d4", "until": []string{"finished"}, "timeout_s": 30,
	}); isError || !strings.Contains(text, "finished") {
		t.Fatalf("wait_for_session = %q, isError=%v", text, isError)
	}
	if fake.waitedID != "a1b2c3d4" || strings.Join(fake.waitedUntil, ",") != "finished" || fake.waitedTimeout != 30*time.Second {
		t.Fatalf("wait args = id %q until %v timeout %v", fake.waitedID, fake.waitedUntil, fake.waitedTimeout)
	}
	// The fan-out arguments reach the layer as the set the tool advertises:
	// the singular id folded in beside the list, and children on its own.
	if _, isError := callText(t, session, "wait_for_session", map[string]any{
		"session_id": "a1b2c3d4", "session_ids": []string{"e5f6a7b8"},
	}); isError {
		t.Fatal("wait_for_session over a named set returned an error")
	}
	if strings.Join(fake.waitedIDs, ",") != "a1b2c3d4,e5f6a7b8" || fake.waitedChildren {
		t.Fatalf("wait set = %v children %v", fake.waitedIDs, fake.waitedChildren)
	}
	if _, isError := callText(t, session, "wait_for_session", map[string]any{"children": true}); isError {
		t.Fatal("wait_for_session over children returned an error")
	}
	if !fake.waitedChildren || len(fake.waitedIDs) != 0 {
		t.Fatalf("children wait = %v ids %v", fake.waitedChildren, fake.waitedIDs)
	}

	if _, isError := callText(t, session, "revive_session", map[string]any{"session_id": "a1b2c3d4"}); isError {
		t.Fatal("revive_session returned an error")
	}
	if fake.revivedID != "a1b2c3d4" {
		t.Fatalf("revive id = %q", fake.revivedID)
	}

	if _, isError := callText(t, session, "kill_session", map[string]any{"session_id": "a1b2c3d4"}); isError {
		t.Fatal("kill_session returned an error")
	}
	if fake.killedID != "a1b2c3d4" {
		t.Fatalf("kill id = %q", fake.killedID)
	}

	if text, _ := callText(t, session, "archive_session", map[string]any{"session_id": "a1b2c3d4"}); !strings.Contains(text, "archived") {
		t.Fatalf("archive text = %q", text)
	}
	if !fake.archived {
		t.Fatal("archive_session should default to archiving")
	}
	if text, _ := callText(t, session, "archive_session", map[string]any{"session_id": "a1b2c3d4", "archived": false}); !strings.Contains(text, "restored") {
		t.Fatalf("restore text = %q", text)
	}
	if fake.archived {
		t.Fatal("archived false should restore")
	}

	if text, _ := callText(t, session, "list_groups", map[string]any{}); !strings.Contains(text, "backend") {
		t.Fatalf("list_groups text = %q", text)
	}
	if _, isError := callText(t, session, "create_group", map[string]any{"path": "work/payments", "directory": "/work"}); isError {
		t.Fatal("create_group returned an error")
	}
	if fake.groupPath != "work/payments" || fake.groupDir != "/work" {
		t.Fatalf("create_group args = %q %q", fake.groupPath, fake.groupDir)
	}

	text, isError := callText(t, session, "delete_group", map[string]any{"path": "work/payments"})
	if isError {
		t.Fatalf("delete_group errored: %q", text)
	}
	if fake.groupPath != "work/payments" {
		t.Fatalf("delete_group path = %q", fake.groupPath)
	}
	if !strings.Contains(text, "deleted work/payments") || !strings.Contains(text, "a1b2c3d4") {
		t.Fatalf("delete_group text = %q", text)
	}
}

func TestSessionToolAnnotationsDescribeLocalRisk(t *testing.T) {
	session := connect(t, t.TempDir(), "abc123")
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool
	}
	// A rename is the change this test exists to catch, and reading the
	// annotations off a tool that is no longer there panics the package.
	for _, name := range []string{"list_sessions", "read_session", "list_groups", "kill_session", "create_session", "send_session"} {
		if tools[name] == nil {
			t.Fatalf("%s is not registered", name)
		}
	}
	for _, name := range []string{"list_sessions", "read_session", "list_groups"} {
		if annotations := tools[name].Annotations; annotations == nil || !annotations.ReadOnlyHint {
			t.Fatalf("%s annotations = %+v", name, annotations)
		}
		if tools[name].OutputSchema == nil {
			t.Fatalf("%s has no structured output schema", name)
		}
	}
	if annotations := tools["kill_session"].Annotations; annotations == nil || annotations.DestructiveHint == nil || !*annotations.DestructiveHint {
		t.Fatalf("kill annotations = %+v", annotations)
	}
	for _, name := range []string{"create_session", "send_session"} {
		annotations := tools[name].Annotations
		if annotations == nil || annotations.ReadOnlyHint || annotations.OpenWorldHint == nil || !*annotations.OpenWorldHint {
			t.Fatalf("%s annotations = %+v", name, annotations)
		}
	}
}

func TestSessionToolErrorsAreToolErrors(t *testing.T) {
	fake := &fakeSessionCommands{err: errors.New("session is not running")}
	session := connectServer(t, serverWithFakes(t, fake))
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"list_sessions", map[string]any{}},
		{"create_session", map[string]any{"name": "x"}},
		{"read_session", map[string]any{"session_id": "a1"}},
		{"send_session", map[string]any{"session_id": "a1", "message": "hi"}},
		{"message_status", map[string]any{"message_id": 7}},
		{"wait_for_session", map[string]any{"session_id": "a1"}},
		{"task", map[string]any{"action": "list"}},
		{"task", map[string]any{"action": "create", "title": "x"}},
		{"task", map[string]any{"action": "claim"}},
		{"task", map[string]any{"action": "finish", "task_id": "t1"}},
		{"task", map[string]any{"action": "release", "task_id": "t1"}},
		{"task", map[string]any{"action": "delete", "task_id": "t1"}},
		{"reserve_files", map[string]any{"paths": []string{"a.go"}}},
		{"release_files", map[string]any{}},
		{"list_reservations", map[string]any{}},
		{"revive_session", map[string]any{"session_id": "a1"}},
		{"kill_session", map[string]any{"session_id": "a1"}},
		{"archive_session", map[string]any{"session_id": "a1"}},
		{"list_groups", map[string]any{}},
		{"create_group", map[string]any{"path": "work"}},
		{"delete_group", map[string]any{"path": "work"}},
	} {
		text, isError := callText(t, session, call.name, call.args)
		if !isError || !strings.Contains(text, "not running") {
			t.Fatalf("%s = %q, isError=%v", call.name, text, isError)
		}
	}
}

// answers reaches the batch path with submit defaulting to true, answer the
// single one, and both at once is refused rather than guessed between.
func TestAnswerSessionRoutesAnswersToTheBatch(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	_, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1",
		"answers": []map[string]any{
			{"question": "Tooling", "answer": "pnpm"},
			{"question": "2", "answer": "Warn for a month, then block"},
		},
	})
	if isError {
		t.Fatal("answer_session with answers failed")
	}
	want := []sessioncmd.QuestionAnswer{{Question: "Tooling", Answer: "pnpm"}, {Question: "2", Answer: "Warn for a month, then block"}}
	if fake.answeredID != "c1" || !reflect.DeepEqual(fake.answeredAll, want) || !fake.answeredSubmit {
		t.Errorf("batch got id %q answers %+v submit %v", fake.answeredID, fake.answeredAll, fake.answeredSubmit)
	}
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answers": []map[string]any{{"question": "1", "answer": "Bun"}}, "submit": false,
	}); isError || fake.answeredSubmit {
		t.Errorf("submit false was not passed through (isError=%v)", isError)
	}
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answers": []map[string]any{{"question": "1", "answer": "Bun"}}, "relay": true,
	}); isError || !fake.answeredRelay {
		t.Errorf("relay was not passed through to the batch (isError=%v)", isError)
	}
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answer": "Bun",
	}); isError || fake.answeredRelay {
		t.Errorf("relay defaulted to true on the single path (isError=%v)", isError)
	}
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answer": "Bun", "relay": true,
	}); isError || !fake.answeredRelay {
		t.Errorf("relay was not passed through to the single path (isError=%v)", isError)
	}
	if text, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answer": "Bun", "answers": []map[string]any{{"question": "1", "answer": "Bun"}},
	}); !isError || !strings.Contains(text, "one of answer, answers, ticks or keys") {
		t.Errorf("both at once = %q, isError=%v", text, isError)
	}
	if _, isError := callText(t, session, "answer_session", map[string]any{"session_id": "c1", "answer": "Bun"}); isError || fake.answeredWith != "Bun" {
		t.Errorf("the single answer did not reach Answer (isError=%v)", isError)
	}
}

// ticks answers the multi-select on the screen through the batch, and keys
// reach the relayed keys path; either beside another answer is refused.
func TestAnswerSessionRoutesTicksAndKeys(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "ticks": []string{"Cheese", "Peppers"}, "relay": true,
	}); isError {
		t.Fatal("answer_session with ticks failed")
	}
	want := []sessioncmd.QuestionAnswer{{Ticks: []string{"Cheese", "Peppers"}}}
	if !reflect.DeepEqual(fake.answeredAll, want) || !fake.answeredSubmit || !fake.answeredRelay {
		t.Errorf("ticks reached the batch as %+v submit %v relay %v", fake.answeredAll, fake.answeredSubmit, fake.answeredRelay)
	}
	fake.answeredRelay = false
	if _, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c2", "keys": []string{"Down", "Enter"}, "relay": true,
	}); isError || fake.answeredID != "c2" || !reflect.DeepEqual(fake.answeredKeys, []string{"Down", "Enter"}) || !fake.answeredRelay {
		t.Errorf("keys reached AnswerKeys as %q relay %v (isError=%v)", fake.answeredKeys, fake.answeredRelay, isError)
	}
	if text, isError := callText(t, session, "answer_session", map[string]any{
		"session_id": "c1", "answer": "Yes", "keys": []string{"Enter"},
	}); !isError || !strings.Contains(text, "one of answer, answers, ticks or keys") {
		t.Errorf("answer and keys at once = %q, isError=%v", text, isError)
	}
}

func TestMessageReceiptTools(t *testing.T) {
	fake := &fakeSessionCommands{}
	client := connectServer(t, serverWithFakes(t, fake))
	args := map[string]any{"session_id": "a1b2c3d4", "message": "tests passed", "in_reply_to_message_id": 7}
	if text, failed := callText(t, client, "send_session", args); failed || fake.repliedTo != 7 {
		t.Fatalf("send_session linked %d, response %q, error %t", fake.repliedTo, text, failed)
	}
	args["relay_question"] = "May I proceed?"
	if text, failed := callText(t, client, "send_session", args); !failed || !strings.Contains(text, "cannot be combined") {
		t.Fatalf("send_session with relay and reply = %q, error %t", text, failed)
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "wait_for_session", Arguments: map[string]any{"message_id": 7, "until": []string{"replied"}},
	})
	if err != nil || result.IsError {
		t.Fatalf("receipt wait = %+v, error %v", result, err)
	}
	if fake.waitedReceipt == nil || *fake.waitedReceipt != 7 {
		t.Fatalf("receipt id did not reach Wait: %v", fake.waitedReceipt)
	}
	data, ok := result.StructuredContent.(map[string]any)
	if !ok || data["receipt"] == nil || data["session"] != nil || data["standing"] != nil {
		t.Fatalf("receipt wait structured result = %#v", result.StructuredContent)
	}
}

func serverWithFakes(t *testing.T, sessions sessionCommands) *mcp.Server {
	t.Helper()
	return newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, sessions)
}

// The account an agent names reaches the command layer as it typed it --
// the normalizing and the refusals belong to one place below this, not to
// the front -- and an omitted account is the CLI's own login rather than
// "leave it alone", which is how a session moves back off a pooled token.
func TestSwitchAccountForwardsTheTargetAndTheAccount(t *testing.T) {
	fake := &fakeSessionCommands{created: sessioncmd.Session{ID: "a1b2c3d4", Name: "worker", Account: "ALICE1"}}
	session := connectServer(t, serverWithFakes(t, fake))

	text, isError := callText(t, session, "switch_account", map[string]any{
		"session_id": "a1b2c3d4", "account": "alice1",
	})
	if isError || !strings.Contains(text, "switched") || !strings.Contains(text, "worker") {
		t.Fatalf("switch_account = %q, isError=%v", text, isError)
	}
	if fake.switchedID != "a1b2c3d4" || fake.switchedAccount != "alice1" {
		t.Fatalf("switch args = id %q account %q", fake.switchedID, fake.switchedAccount)
	}

	fake.switchedAccount = "not-called"
	if _, isError := callText(t, session, "switch_account", map[string]any{"session_id": "a1b2c3d4"}); isError {
		t.Fatal("switch_account with no account errored")
	}
	if fake.switchedAccount != "" {
		t.Fatalf("an omitted account reached the command layer as %q", fake.switchedAccount)
	}

	fake.err = errors.New("a session cannot switch its own account")
	if text, isError := callText(t, session, "switch_account", map[string]any{"session_id": "a1b2c3d4"}); !isError ||
		!strings.Contains(text, "cannot switch its own account") {
		t.Fatalf("a refused switch answered %q, isError=%v", text, isError)
	}
}

func TestTaskToolsForwardArgumentsAndRenderTheList(t *testing.T) {
	fake := &fakeSessionCommands{
		tasks: []sessioncmd.Task{
			{ID: "t1", Title: "add the column", State: "done"},
			{ID: "t2", Title: "backfill it", State: "pending", DependsOn: []string{"t1"}, BlockedBy: []string{"t1"}, Blocked: true},
			{ID: "t3", Title: "verify", State: "in_progress", OwnerName: "worker", Mine: true},
		},
	}
	session := connectServer(t, serverWithFakes(t, fake))

	text, isError := callText(t, session, "task", map[string]any{"action": "list"})
	if isError {
		t.Fatalf("task list errored: %q", text)
	}
	for _, want := range []string{"add the column", "blocked on t1", "held by worker", "yours"} {
		if !strings.Contains(text, want) {
			t.Fatalf("task list text missing %q: %s", want, text)
		}
	}
	if !reflect.DeepEqual(fake.taskListOpts, sessioncmd.TaskListOptions{}) {
		t.Fatalf("a bare list forwarded %+v, want the zero options", fake.taskListOpts)
	}
	if _, isError := callText(t, session, "task", map[string]any{
		"action": "list", "state": []string{"done"}, "include_done": true, "mine": true, "include_body": true, "limit": 7,
		"created_by": "me", "fleet": true,
	}); isError {
		t.Fatal("a narrowed task list errored")
	}
	want := sessioncmd.TaskListOptions{State: []string{"done"}, IncludeDone: true, Mine: true, CreatedBy: "me", Fleet: true, IncludeBody: true, Limit: 7}
	if !reflect.DeepEqual(fake.taskListOpts, want) {
		t.Fatalf("list forwarded %+v, want %+v", fake.taskListOpts, want)
	}

	if _, isError := callText(t, session, "task", map[string]any{
		"action": "create", "title": "fix retries", "body": "see internal/retry", "depends_on": []string{"t1"},
	}); isError {
		t.Fatal("task create errored")
	}
	if fake.taskTitle != "fix retries" || fake.taskBody != "see internal/retry" || strings.Join(fake.taskDeps, ",") != "t1" {
		t.Fatalf("task create args = %q %q %v", fake.taskTitle, fake.taskBody, fake.taskDeps)
	}
	if _, isError := callText(t, session, "task", map[string]any{"action": "create", "title": "handed", "assignee": "me"}); isError || fake.taskAssignee != "me" {
		t.Fatalf("task create assignee = %q, isError=%v", fake.taskAssignee, isError)
	}
	if text, isError := callText(t, session, "task", map[string]any{"action": "assign", "task_id": "t2", "assignee": "w1"}); isError ||
		fake.settledTaskID != "t2" || fake.taskAssignee != "w1" || !strings.HasPrefix(text, "assigned fix retries (t2)") {
		t.Fatalf("task assign = %q forwarded %q %q, isError=%v", text, fake.settledTaskID, fake.taskAssignee, isError)
	}
	if _, isError := callText(t, session, "task", map[string]any{"action": "assign", "task_id": "t2"}); isError || fake.taskAssignee != "" {
		t.Fatalf("an unassign forwarded %q, isError=%v", fake.taskAssignee, isError)
	}

	if _, isError := callText(t, session, "task", map[string]any{"action": "claim"}); isError {
		t.Fatal("claim with no id errored")
	}
	if fake.claimedTaskID != "" || fake.claimOpts.Any {
		t.Fatalf("claim-next should forward an empty id and a fleet scope, got %q %+v", fake.claimedTaskID, fake.claimOpts)
	}
	if _, isError := callText(t, session, "task", map[string]any{"action": "claim", "any": true}); isError || !fake.claimOpts.Any {
		t.Fatalf("claim any forwarded %+v, isError=%v", fake.claimOpts, isError)
	}
	if _, isError := callText(t, session, "task", map[string]any{"action": "claim", "task_id": "t2"}); isError {
		t.Fatal("claim errored")
	}
	if fake.claimedTaskID != "t2" {
		t.Fatalf("claim id = %q", fake.claimedTaskID)
	}
	for _, action := range []string{"finish", "release", "delete"} {
		fake.settledTaskID = ""
		if _, isError := callText(t, session, "task", map[string]any{"action": action, "task_id": "t3"}); isError {
			t.Fatalf("%s errored", action)
		}
		if fake.settledTaskID != "t3" {
			t.Fatalf("%s id = %q", action, fake.settledTaskID)
		}
	}

	text, isError = callText(t, session, "task", map[string]any{"action": "finish", "task_id": "t4", "note": "merged #12; docs left"})
	if isError || fake.finishNote != "merged #12; docs left" {
		t.Fatalf("finish with a note forwarded %q, isError=%v", fake.finishNote, isError)
	}
	for _, want := range []string{"finished fix retries (t4) [done]", "note: merged #12; docs left", "now claimable: ship retries (t2)", "told its creator lead0001"} {
		if !strings.Contains(text, want) {
			t.Fatalf("finish text missing %q: %s", want, text)
		}
	}
	text, isError = callText(t, session, "task", map[string]any{"action": "delete", "task_id": "t5", "force": true})
	if isError || !fake.deleteForce || !strings.Contains(text, "deleted fix retries (t5)") || !strings.Contains(text, "now claimable: ship retries (t9)") {
		t.Fatalf("forced delete = %q, isError=%v, force forwarded %t", text, isError, fake.deleteForce)
	}
	// An omitted dry_run is the dry run; only an explicit false deletes.
	for _, testCase := range []struct {
		args   map[string]any
		delete bool
	}{
		{map[string]any{"action": "prune"}, false},
		{map[string]any{"action": "prune", "dry_run": true}, false},
		{map[string]any{"action": "prune", "dry_run": false, "older_than_days": 30}, true},
	} {
		text, isError := callText(t, session, "task", testCase.args)
		if isError || fake.pruneOpts.Delete != testCase.delete || !strings.Contains(text, "stale plan (old1)") {
			t.Fatalf("prune %v = %q, isError=%v, forwarded %+v", testCase.args, text, isError, fake.pruneOpts)
		}
	}
	if fake.pruneOpts.OlderThanDays != 30 {
		t.Fatalf("older_than_days forwarded as %d", fake.pruneOpts.OlderThanDays)
	}

	if text, isError := callText(t, session, "task", map[string]any{"action": "bogus"}); !isError ||
		!strings.Contains(text, "unknown action") {
		t.Fatalf("an unknown action answered %q, isError=%v", text, isError)
	}
}

func TestReservationToolsReportConflictsWithoutRefusingTheLease(t *testing.T) {
	fake := &fakeSessionCommands{
		reservations: []sessioncmd.Reservation{
			{Pattern: "internal/ui/*.go", Mode: "exclusive", Holder: "worker", ExpiresIn: "20m0s", Note: "focus mode"},
		},
	}
	session := connectServer(t, serverWithFakes(t, fake))

	text, isError := callText(t, session, "reserve_files", map[string]any{
		"paths": []string{"internal/store/*.go"}, "mode": "exclusive", "note": "inbox table", "ttl_minutes": 45,
	})
	if isError {
		t.Fatalf("reserve_files errored: %q", text)
	}
	for _, want := range []string{"reserved internal/store/*.go", "conflicts with leases already held", "held by worker", "adding a table"} {
		if !strings.Contains(text, want) {
			t.Fatalf("reserve text missing %q: %s", want, text)
		}
	}
	if strings.Join(fake.reservedPaths, ",") != "internal/store/*.go" || fake.reservedMode != "exclusive" || fake.reservedTTL != 45*time.Minute {
		t.Fatalf("reserve args = %v %q %v", fake.reservedPaths, fake.reservedMode, fake.reservedTTL)
	}

	if text, _ := callText(t, session, "list_reservations", map[string]any{}); !strings.Contains(text, "focus mode") {
		t.Fatalf("list_reservations text = %q", text)
	}
	released := callTool(t, session, "release_files", map[string]any{"paths": []string{"internal/store/*.go", "internal/ui/*.go"}})
	if released.IsError {
		t.Fatalf("release_files = %+v", released)
	}
	// The count is what tells a caller how much of what it asked for it
	// actually held, and the shell front already hands it back as a number.
	if structured, ok := released.StructuredContent.(map[string]any); !ok || structured["released"] != float64(2) {
		t.Fatalf("release_files structured = %#v", released.StructuredContent)
	}
	if strings.Join(fake.releasedPaths, ",") != "internal/store/*.go,internal/ui/*.go" {
		t.Fatalf("release args = %v", fake.releasedPaths)
	}
}

func TestCreateSessionForwardsTheModel(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	if text, isError := callText(t, session, "create_session",
		map[string]any{"name": "worker", "tool": "claude", "model": "opus"}); isError {
		t.Fatalf("create_session: %s", text)
	}
	if fake.createdOpts.Model != "opus" {
		t.Errorf("Model = %q, want it forwarded", fake.createdOpts.Model)
	}
	// Omitted stays omitted: that is the CLI's own default, and the tool must
	// not invent one.
	fake.createdOpts = sessioncmd.CreateSessionOptions{}
	if text, isError := callText(t, session, "create_session",
		map[string]any{"name": "worker", "tool": "claude"}); isError {
		t.Fatalf("create_session: %s", text)
	}
	if fake.createdOpts.Model != "" {
		t.Errorf("Model = %q, want empty", fake.createdOpts.Model)
	}
}

// A spawn that fell back to the CLI's own login says so in create_session's
// text and as the structured result's warning; one that did not has no
// warning field.
func TestCreateSessionReportsAFallbackWarning(t *testing.T) {
	const warning = "account CAROL3 is unavailable: its secret version is disabled; launched on the CLI's own login"
	for _, want := range []string{warning, ""} {
		fake := &fakeSessionCommands{created: sessioncmd.Session{ID: "beef1234", Name: "worker", Tool: "claude", AccountNote: want}}
		session := connectServer(t, serverWithFakes(t, fake))
		result := callTool(t, session, "create_session", map[string]any{"name": "worker", "tool": "claude", "prompt": "go"})
		if result.IsError {
			t.Fatalf("create_session failed: %+v", result.Content)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		structured, ok := result.StructuredContent.(map[string]any)
		if !ok || structured["id"] != "beef1234" {
			t.Fatalf("structured = %#v", result.StructuredContent)
		}
		got, has := structured["warning"]
		if want == "" {
			if has || strings.Contains(text, "own login") {
				t.Fatalf("a spawn with nothing to warn about reported %q / %q", got, text)
			}
			continue
		}
		if got != want || !strings.Contains(text, "("+want+")") {
			t.Fatalf("warning = %v, text = %q; want %q in both", got, text, want)
		}
	}
}

func TestCreateSessionForwardsKeep(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	if text, isError := callText(t, session, "create_session",
		map[string]any{"name": "worker", "tool": "claude", "keep": true}); isError {
		t.Fatalf("create_session: %s", text)
	}
	if !fake.createdOpts.Keep {
		t.Errorf("Keep = false, want it forwarded")
	}
}

func TestCleanupChildrenForwardsItsFilters(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	text, isError := callText(t, session, "cleanup_children",
		map[string]any{"statuses": []string{"finished", "errored"}, "dry_run": true})
	if isError {
		t.Fatalf("cleanup_children: %s", text)
	}
	if !strings.HasPrefix(text, "archived 1 of 1 children") {
		t.Fatalf("cleanup_children text = %q", text)
	}
	want := sessioncmd.CleanupOptions{Statuses: []string{"finished", "errored"}, DryRun: true}
	if !reflect.DeepEqual(fake.cleanup, want) {
		t.Fatalf("options = %+v, want %+v", fake.cleanup, want)
	}
	if _, isError := callText(t, session, "cleanup_children", map[string]any{"all": true}); isError || !fake.cleanup.All {
		t.Fatalf("all = %+v, isError=%v", fake.cleanup, isError)
	}
}

// migrate_session offers no account: the new session's account is the
// build's extension's choice, so an agent cannot pin a move to one.
func TestMigrateSessionTakesNoAccount(t *testing.T) {
	fake := &fakeSessionCommands{created: sessioncmd.Session{ID: "e5f6a7b8", Name: "worker-claude"}}
	session := connectServer(t, serverWithFakes(t, fake))
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "migrate_session" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(schema), `"account"`) {
			t.Fatalf("migrate_session still offers an account: %s", schema)
		}
	}
	if _, isError := callText(t, session, "migrate_session", map[string]any{"session_id": "a1b2c3d4", "tool": "claude"}); isError {
		t.Fatal("migrate_session errored")
	}
	if fake.migratedID != "a1b2c3d4" || fake.migratedOpts != (sessioncmd.MigrateOptions{Tool: "claude"}) {
		t.Fatalf("migrate args = %q %+v", fake.migratedID, fake.migratedOpts)
	}
	if _, isError := callText(t, session, "migrate_session", map[string]any{"session_id": "a1b2c3d4", "tool": "claude", "account": "ALICE1"}); !isError {
		t.Fatal("migrate_session accepted an account")
	}
}

func TestSessionDigestToolContract(t *testing.T) {
	const cursor = "example@4096"
	const resultText = "the parser tests passed"
	const approvalRef = "abc1/1234567890abcdef1234567890abcdef"
	fake := &fakeSessionCommands{
		screen: sessioncmd.SessionScreen{
			Session: sessioncmd.Session{ID: "abc1", Status: "finished"},
			Mode:    sessioncmd.ReadDigestView,
			Cursor:  cursor,
			Digest:  sessioncmd.ReadDigest{Status: "finished", Result: resultText},
		},
	}
	session := connectServer(t, serverWithFakes(t, fake))

	read := callTool(t, session, "read_session", map[string]any{"session_id": "abc1", "view": "digest", "approval_ref": approvalRef})
	if read.IsError || fake.readID != "abc1" || fake.readOpts.View != sessioncmd.ReadDigestView || fake.readOpts.ApprovalRef != approvalRef {
		t.Fatalf("digest read = %+v, forwarded %q %+v", read, fake.readID, fake.readOpts)
	}
	structured := read.StructuredContent.(map[string]any)
	if _, hasOutput := structured["output"]; hasOutput || structured["mode"] != "digest" || structured["cursor"] != cursor {
		t.Fatalf("digest read structured = %+v", structured)
	}
	digest, ok := structured["digest"].(map[string]any)
	if !ok || digest["result"] != resultText || digest["status"] != "finished" {
		t.Fatalf("read digest = %+v", structured["digest"])
	}
	if text := read.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, resultText) || strings.Contains(text, "screen") {
		t.Fatalf("digest read text = %q", text)
	}

	fake.screen.Mode = sessioncmd.ReadDeltaView
	delta := callTool(t, session, "read_session", map[string]any{"session_id": "abc1", "since": cursor})
	if delta.IsError {
		t.Fatalf("empty delta read = %+v", delta)
	}
	structured = delta.StructuredContent.(map[string]any)
	if structured["output"] != "" || structured["mode"] != "delta" {
		t.Fatalf("empty delta structured = %+v", structured)
	}

	legacy := callTool(t, session, "wait_for_session", map[string]any{"session_id": "abc1"})
	if legacy.IsError || fake.waitedDigest {
		t.Fatalf("default wait = %+v", legacy)
	}
	structured = legacy.StructuredContent.(map[string]any)
	if _, hasDigest := structured["digest"]; hasDigest {
		t.Fatalf("default wait structured = %+v", structured)
	}

	waited := callTool(t, session, "wait_for_session", map[string]any{"session_id": "abc1", "include_digest": true})
	if waited.IsError || !fake.waitedDigest {
		t.Fatalf("wait with digest = %+v", waited)
	}
	structured = waited.StructuredContent.(map[string]any)
	digest, ok = structured["digest"].(map[string]any)
	if !ok || digest["result"] != resultText || structured["cursor"] != cursor || structured["reached"] != true {
		t.Fatalf("wait with digest structured = %+v", structured)
	}
	if text := waited.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, resultText) || strings.Contains(text, "screen") {
		t.Fatalf("wait digest text = %q", text)
	}
}

func (f *fakeSessionCommands) Dismiss(_ string, id, message, subject string) (sessioncmd.DismissedDialog, error) {
	f.dismissedID, f.dismissMessage, f.dismissSubject = id, message, subject
	return sessioncmd.DismissedDialog{SessionID: id, Name: "other", Dialog: "permission prompt", Keys: "Escape", Dismissed: true, Verified: true}, f.err
}

// dismiss_dialog passes the target and the optional message through, and
// reports what the readback found.
func TestDismissDialogPassesTheMessageThrough(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, serverWithFakes(t, fake))
	text, isError := callText(t, session, "dismiss_dialog", map[string]any{
		"session_id": "s9", "message": "Carry on with the census.", "subject": "census",
	})
	if isError {
		t.Fatalf("dismiss_dialog failed: %s", text)
	}
	if fake.dismissedID != "s9" || fake.dismissMessage != "Carry on with the census." || fake.dismissSubject != "census" {
		t.Fatalf("Dismiss got %q %q %q", fake.dismissedID, fake.dismissMessage, fake.dismissSubject)
	}
	if !strings.Contains(text, "dismissed the permission prompt") || !strings.Contains(text, "it is gone") {
		t.Fatalf("text = %q", text)
	}
	if _, isError := callText(t, session, "dismiss_dialog", map[string]any{"session_id": "s9"}); isError || fake.dismissMessage != "" {
		t.Fatalf("a dismissal with no message failed or carried %q", fake.dismissMessage)
	}
}
