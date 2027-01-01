// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// fakeSessions records what a subcommand asked the layer for, so the tests
// exercise argument parsing and output without a tmux socket or a store.
type fakeSessions struct {
	snoozedUntil time.Time
	snoozeOn     bool
	followUpSpec followup.Spec
	followUpNow  string
	callerID     string
	targetID     string
	groupedIDs   []string
	groupedTo    *string
	message      string
	subject      string
	answer       string
	answers      []sessioncmd.QuestionAnswer
	keys         []string
	submit       bool
	relay        bool
	sentHuman    bool
	interrupt    bool
	opts         sessioncmd.CreateSessionOptions
	migrate      sessioncmd.MigrateOptions
	waitIDs      []string
	waitChildren bool
	until        []string
	timeout      time.Duration
	messageID    int64
	archived     bool
	operator     bool
	muted        bool
	dryRun       bool
	groupPath    string
	directory    string
	pinned       bool
	taskID       string
	claimOpts    sessioncmd.ClaimOptions
	taskNote     string
	assignee     string
	taskListOpts sessioncmd.TaskListOptions
	title        string
	body         string
	dependsOn    []string
	patterns     []string
	mode         string
	note         string
	ttl          time.Duration
	deleted      bool
	force        bool
	pruneOpts    sessioncmd.TaskPruneOptions
	cleanup      sessioncmd.CleanupOptions
	account      string
	accountTool  string
	providerTool string

	session   sessioncmd.Session
	wait      sessioncmd.WaitResult
	task      sessioncmd.Task
	reserve   sessioncmd.ReserveResult
	released  int
	failWith  error
	callCount int
	listOpts  sessioncmd.ListOptions
}

func (f *fakeSessions) BoardList(opts sessioncmd.ListOptions) (sessioncmd.SessionList, error) {
	return f.List("", opts)
}

func (f *fakeSessions) List(sessionID string, opts sessioncmd.ListOptions) (sessioncmd.SessionList, error) {
	f.callerID = sessionID
	f.listOpts = opts
	f.callCount++
	return sessioncmd.SessionList{Sessions: []sessioncmd.Session{f.session}, Matched: 1, Returned: 1}, f.failWith
}

func (f *fakeSessions) Create(sessionID string, opts sessioncmd.CreateSessionOptions) (sessioncmd.Session, error) {
	f.callerID, f.opts = sessionID, opts
	return f.session, f.failWith
}

func (f *fakeSessions) Send(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error) {
	f.callerID, f.targetID, f.message, f.subject, f.interrupt = sessionID, targetID, message, subject, interrupt
	return sessioncmd.SendResult{MessageID: 7, QueuePosition: 1, ManagerAwake: true}, f.failWith
}

func (f *fakeSessions) SendReply(sessionID, targetID, message, subject string, interrupt bool, inReplyTo int64) (sessioncmd.SendResult, error) {
	f.messageID = inReplyTo
	return f.Send(sessionID, targetID, message, subject, interrupt)
}

func (f *fakeSessions) SendAttested(sessionID, targetID, message, subject string, interrupt bool, question string) (sessioncmd.SendResult, error) {
	return f.Send(sessionID, targetID, message, subject, interrupt)
}

func (f *fakeSessions) SendAsHuman(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error) {
	f.sentHuman = true
	return f.Send(sessionID, targetID, message, subject, interrupt)
}

func (f *fakeSessions) Read(sessionID, targetID, since string) (sessioncmd.SessionScreen, error) {
	f.callerID, f.targetID = sessionID, targetID
	return sessioncmd.SessionScreen{Session: f.session, Output: "screen text"}, f.failWith
}

func (f *fakeSessions) SendChildren(sessionID, message string) (sessioncmd.ChildSend, error) {
	f.callerID, f.message = sessionID, message
	return sessioncmd.ChildSend{Queued: 2, Deliveries: []sessioncmd.ChildDelivery{
		{SessionID: "kid-a", Name: "kid-a", MessageID: 1},
		{SessionID: "kid-b", Name: "kid-b", MessageID: 2},
	}}, f.failWith
}

func (f *fakeSessions) CleanupChildren(sessionID string, opts sessioncmd.CleanupOptions) (sessioncmd.ChildCleanup, error) {
	f.callerID, f.cleanup = sessionID, opts
	return sessioncmd.ChildCleanup{Archived: 1, Skipped: 1, Children: []sessioncmd.ChildCleaned{
		{SessionID: "kid-a", Name: "kid-a", Status: "finished", Archived: true},
		{SessionID: "kid-b", Name: "kid-b", Status: "working", Skipped: "working, which this cleanup does not take"},
	}}, f.failWith
}

func (f *fakeSessions) AdoptSession(sessionID, targetID string) (sessioncmd.Session, error) {
	f.callerID, f.targetID = sessionID, targetID
	return sessioncmd.Session{ID: targetID, Name: "child", ParentID: sessionID}, f.failWith
}

func (f *fakeSessions) ReleaseSession(sessionID, targetID string) (sessioncmd.Session, error) {
	f.callerID, f.targetID = sessionID, targetID
	return sessioncmd.Session{ID: targetID, Name: "child"}, f.failWith
}

// GroupSessions refuses an id starting "nested", as the engine refuses a
// child, and records what it was asked.
func (f *fakeSessions) GroupSessions(sessionID string, targetIDs []string, group string) (sessioncmd.GroupResult, error) {
	f.callerID, f.groupedIDs, f.groupedTo = sessionID, targetIDs, &group
	result := sessioncmd.GroupResult{Group: group}
	for _, id := range targetIDs {
		if strings.HasPrefix(id, "nested") {
			result.Sessions = append(result.Sessions, sessioncmd.GroupedSession{Requested: id, Error: "session " + id + " is nested under session lead0001"})
			result.Failed++
			continue
		}
		result.Sessions = append(result.Sessions, sessioncmd.GroupedSession{
			Requested: id, ID: id, Name: "row-" + id, Moved: true,
		})
	}
	return result, f.failWith
}

func (f *fakeSessions) Answer(sessionID, targetID, reply string, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.callerID, f.targetID, f.answer, f.relay = sessionID, targetID, reply, relay
	return sessioncmd.AnsweredQuestion{SessionID: targetID, Name: "child", Answer: reply, Selected: reply}, f.failWith
}

func (f *fakeSessions) AnswerAll(sessionID, targetID string, answers []sessioncmd.QuestionAnswer, submit, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.callerID, f.targetID, f.answers, f.submit, f.relay = sessionID, targetID, answers, submit, relay
	return sessioncmd.AnsweredQuestion{SessionID: targetID, Name: "child", Submitted: submit}, f.failWith
}

func (f *fakeSessions) AnswerKeys(sessionID, targetID string, keys []string, relay bool) (sessioncmd.AnsweredQuestion, error) {
	f.callerID, f.targetID, f.keys, f.relay = sessionID, targetID, keys, relay
	return sessioncmd.AnsweredQuestion{SessionID: targetID, Name: "child", Changed: true}, f.failWith
}

func (f *fakeSessions) Dismiss(sessionID, targetID, message, subject string) (sessioncmd.DismissedDialog, error) {
	f.callerID, f.targetID, f.message, f.subject = sessionID, targetID, message, subject
	return sessioncmd.DismissedDialog{SessionID: targetID, Name: "other", Dialog: "permission prompt", Keys: "Escape", Dismissed: true, Verified: true}, f.failWith
}

func (f *fakeSessions) Wait(ctx context.Context, sessionID string, opts sessioncmd.WaitOptions) (sessioncmd.WaitResult, error) {
	f.callerID, f.waitIDs, f.waitChildren = sessionID, opts.SessionIDs, opts.Children
	f.until, f.timeout = opts.Until, opts.Timeout
	if opts.MessageID != nil {
		f.messageID = *opts.MessageID
	}
	if len(opts.SessionIDs) > 0 {
		f.targetID = opts.SessionIDs[0]
	}
	return f.wait, f.failWith
}

func (f *fakeSessions) MessageStatus(sessionID string, messageID int64) (sessioncmd.MessageState, error) {
	f.callerID, f.messageID = sessionID, messageID
	return sessioncmd.MessageState{MessageID: messageID, SessionID: "beef", State: "delivered"}, f.failWith
}

func (f *fakeSessions) Kill(sessionID, targetID string, _ extension.KillSource) (sessioncmd.Session, error) {
	f.callerID, f.targetID = sessionID, targetID
	return f.session, f.failWith
}

func (f *fakeSessions) Stop(sessionID string, opts sessioncmd.StopOptions) (sessioncmd.StopResult, error) {
	f.callerID, f.dryRun = sessionID, opts.DryRun
	return sessioncmd.StopResult{Target: f.session, DryRun: opts.DryRun, Archive: opts.Archive, Hibernate: opts.Hibernate}, f.failWith
}

func (f *fakeSessions) Hibernate(sessionID, targetID string, dryRun bool) (sessioncmd.HibernateResult, error) {
	f.callerID, f.targetID, f.dryRun = sessionID, targetID, dryRun
	return sessioncmd.HibernateResult{DryRun: dryRun, Hibernated: []sessioncmd.Session{f.session}}, f.failWith
}

func (f *fakeSessions) HibernateIdle(after time.Duration, dryRun bool) (sessioncmd.HibernateResult, error) {
	f.dryRun = dryRun
	return sessioncmd.HibernateResult{DryRun: dryRun, Hibernated: []sessioncmd.Session{f.session}}, f.failWith
}

func (f *fakeSessions) Park(sessionID string, dryRun bool) (sessioncmd.ParkResult, error) {
	f.callerID, f.dryRun = sessionID, dryRun
	return sessioncmd.ParkResult{DryRun: dryRun, Parked: []sessioncmd.Session{f.session}, Promoted: 2, Owed: 1}, f.failWith
}

func (f *fakeSessions) Unpark(sessionID string) (sessioncmd.UnparkResult, error) {
	f.callerID = sessionID
	return sessioncmd.UnparkResult{Revived: []sessioncmd.Session{f.session}, Continued: 1}, f.failWith
}

func (f *fakeSessions) Revive(sessionID, targetID string) (sessioncmd.Session, error) {
	f.callerID, f.targetID = sessionID, targetID
	return f.session, f.failWith
}

func (f *fakeSessions) Migrate(sessionID, targetID string, opts sessioncmd.MigrateOptions) (sessioncmd.Session, error) {
	f.callerID, f.targetID, f.migrate = sessionID, targetID, opts
	return f.session, f.failWith
}

func (f *fakeSessions) Accounts(tool string) (sessioncmd.AccountList, error) {
	f.accountTool = tool
	return sessioncmd.AccountList{Tool: tool, Tools: []sessioncmd.ToolAccounts{{Tool: "claude", AccountsCommand: "list-secrets", Accounts: []string{"ALICE1", "BOB2"}}}}, f.failWith
}

func (f *fakeSessions) Providers(tool string) (sessioncmd.ProviderList, error) {
	f.providerTool = tool
	return sessioncmd.ProviderList{Tool: tool, Providers: []sessioncmd.ProviderEntry{{Name: "proxy", Wire: "anthropic", BaseURL: "https://proxy.example"}}}, f.failWith
}

func (f *fakeSessions) SwitchAccount(sessionID, targetID, account string) (sessioncmd.Session, error) {
	f.callerID, f.targetID, f.account = sessionID, targetID, account
	return f.session, f.failWith
}

// The row an archive returns carries the state it landed in, which is what
// the front reads its verb off.
func (f *fakeSessions) Archive(sessionID, targetID string, archived bool) (sessioncmd.Session, error) {
	f.callerID, f.targetID, f.archived = sessionID, targetID, archived
	updated := f.session
	updated.Archived = archived
	return updated, f.failWith
}

func (f *fakeSessions) OperatorArchive(targetID string, archived bool) (sessioncmd.Session, error) {
	f.operator = true
	return f.Archive("", targetID, archived)
}

func (f *fakeSessions) Mute(sessionID, targetID string, muted bool) (sessioncmd.Session, error) {
	f.callerID, f.targetID, f.muted = sessionID, targetID, muted
	updated := f.session
	updated.Muted = muted
	return updated, f.failWith
}

func (f *fakeSessions) Snooze(sessionID, targetID string, until time.Time) (sessioncmd.Session, error) {
	f.callerID, f.targetID, f.muted, f.snoozedUntil = sessionID, targetID, true, until
	updated := f.session
	updated.Muted, updated.MutedUntil = true, until.Format(time.RFC3339)
	return updated, f.failWith
}

func (f *fakeSessions) SnoozeEnabled() bool { return f.snoozeOn }
func (f *fakeSessions) ScheduleFollowUp(sessionID string, spec followup.Spec) (sessioncmd.FollowUpResult, error) {
	f.followUpSpec = spec
	return sessioncmd.FollowUpResult{FollowUp: sessioncmd.FollowUpInfo{ID: 1, SessionID: sessionID, Note: spec.Note, State: "pending"}, Sleep: "end your turn now"}, nil
}
func (f *fakeSessions) FollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, bool, error) {
	return sessioncmd.FollowUpInfo{}, false, nil
}
func (f *fakeSessions) CancelFollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, error) {
	return sessioncmd.FollowUpInfo{ID: 1, SessionID: sessionID, State: "cancelled"}, nil
}
func (f *fakeSessions) RunFollowUpNow(sessionID, targetID string) error {
	f.followUpNow = targetID
	return nil
}

func (f *fakeSessions) Groups(sessionID string) ([]sessioncmd.Group, error) {
	f.callerID = sessionID
	return []sessioncmd.Group{{Path: "api", Sessions: 2}}, f.failWith
}

func (f *fakeSessions) CreateGroup(sessionID, path, directory string, pin bool) (sessioncmd.Group, error) {
	f.callerID, f.groupPath, f.directory, f.pinned = sessionID, path, directory, pin
	return sessioncmd.Group{Path: path, Directory: directory, Pinned: pin}, f.failWith
}

func (f *fakeSessions) PinGroup(sessionID, path string, pinned bool) (sessioncmd.Group, error) {
	f.callerID, f.groupPath, f.pinned = sessionID, path, pinned
	return sessioncmd.Group{Path: path, Directory: "/repo", Pinned: pinned}, f.failWith
}

func (f *fakeSessions) DeleteGroup(sessionID, path string) (sessioncmd.GroupRemoval, error) {
	f.callerID, f.groupPath = sessionID, path
	return sessioncmd.GroupRemoval{Removed: []string{path}, Moved: []string{"beef1234"}}, f.failWith
}

func (f *fakeSessions) Tasks(sessionID string, opts sessioncmd.TaskListOptions) (sessioncmd.TaskList, error) {
	f.callerID = sessionID
	f.taskListOpts = opts
	return sessioncmd.TaskList{Tasks: []sessioncmd.Task{f.task}, Matched: 1, Returned: 1}, f.failWith
}

func (f *fakeSessions) CreateTask(sessionID string, spec sessioncmd.TaskSpec) (sessioncmd.Task, error) {
	f.callerID, f.title, f.body, f.dependsOn, f.assignee = sessionID, spec.Title, spec.Body, spec.DependsOn, spec.Assignee
	return f.task, f.failWith
}

func (f *fakeSessions) AssignTask(sessionID, taskID, assignee string) (sessioncmd.Task, error) {
	f.callerID, f.taskID, f.assignee = sessionID, taskID, assignee
	return f.task, f.failWith
}

func (f *fakeSessions) ClaimTask(sessionID, taskID string, opts sessioncmd.ClaimOptions) (sessioncmd.Task, error) {
	f.callerID, f.taskID, f.claimOpts = sessionID, taskID, opts
	return f.task, f.failWith
}

func (f *fakeSessions) FinishTask(sessionID, taskID, note string) (sessioncmd.TaskFinish, error) {
	f.callerID, f.taskID, f.taskNote = sessionID, taskID, note
	return sessioncmd.TaskFinish{Task: f.task}, f.failWith
}

func (f *fakeSessions) ReleaseTask(sessionID, taskID string) (sessioncmd.Task, error) {
	f.callerID, f.taskID = sessionID, taskID
	return f.task, f.failWith
}

func (f *fakeSessions) DeleteTask(sessionID, taskID string, force bool) (sessioncmd.TaskDeletion, error) {
	f.callerID, f.taskID, f.deleted, f.force = sessionID, taskID, true, force
	return sessioncmd.TaskDeletion{Task: f.task}, f.failWith
}

func (f *fakeSessions) PruneTasks(sessionID string, opts sessioncmd.TaskPruneOptions) (sessioncmd.TaskPrune, error) {
	f.callerID, f.pruneOpts = sessionID, opts
	return sessioncmd.TaskPrune{DryRun: !opts.Delete, OlderThanDays: opts.OlderThanDays, Count: 1, Tasks: []sessioncmd.Task{f.task}}, f.failWith
}

func (f *fakeSessions) Reserve(sessionID string, patterns []string, mode, note string, ttl time.Duration) (sessioncmd.ReserveResult, error) {
	f.callerID, f.patterns, f.mode, f.note, f.ttl = sessionID, patterns, mode, note, ttl
	return f.reserve, f.failWith
}

func (f *fakeSessions) ReleaseFiles(sessionID string, patterns []string) (int, error) {
	f.callerID, f.patterns = sessionID, patterns
	return f.released, f.failWith
}

func (f *fakeSessions) Reservations(sessionID string) ([]sessioncmd.Reservation, error) {
	f.callerID = sessionID
	return []sessioncmd.Reservation{{Pattern: "internal/cli", Mode: "exclusive", Holder: "api", ExpiresIn: "30m0s"}}, f.failWith
}

type fakeTerminals struct {
	callerID   string
	terminalID string
	closedID   string
	command    string
	keys       []string
	opts       sessioncmd.CreateTerminalOptions
	failWith   error
}

func (f *fakeTerminals) List(sessionID string) ([]sessioncmd.Terminal, error) {
	f.callerID = sessionID
	return []sessioncmd.Terminal{{ID: "t1", Name: "build", Directory: "/repo", Status: "idle", Running: true}}, f.failWith
}

func (f *fakeTerminals) Close(sessionID, terminalID string) error {
	f.callerID, f.closedID = sessionID, terminalID
	return f.failWith
}

func (f *fakeTerminals) Create(sessionID string, opts sessioncmd.CreateTerminalOptions) (sessioncmd.Terminal, error) {
	f.callerID, f.opts = sessionID, opts
	return sessioncmd.Terminal{ID: "t2", Name: "zsh-t2", Directory: "/repo"}, f.failWith
}

// The fake decides the input kind the way the real layer does, since the
// front is only allowed to report what it was handed.
func (f *fakeTerminals) Send(sessionID, terminalID, command string, keys []string) (sessioncmd.TerminalInput, error) {
	f.callerID, f.terminalID, f.command, f.keys = sessionID, terminalID, command, keys
	sent := "keys"
	if strings.TrimSpace(command) != "" {
		sent = "command"
	}
	return sessioncmd.TerminalInput{TerminalID: terminalID, Sent: sent}, f.failWith
}

func (f *fakeTerminals) Read(sessionID, terminalID string) (sessioncmd.TerminalScreen, error) {
	f.callerID, f.terminalID = sessionID, terminalID
	return sessioncmd.TerminalScreen{Output: "build passed"}, f.failWith
}

func sampleSession() sessioncmd.Session {
	return sessioncmd.Session{
		ID: "beef1234", Name: "api-worker", Tool: "claude",
		Group: "api", Directory: "/repo", Status: "working", Running: true,
	}
}

// A shell caller reads the exit status and the error line, so a handler
// that printed its sentence anyway would tell an agent the work happened.
// The MCP front pins the same contract for its tools.
func TestALayerFailureReachesTheCaller(t *testing.T) {
	failure := errors.New("session is not running")
	sessions := &fakeSessions{session: sampleSession(), failWith: failure}
	terminals := &fakeTerminals{failWith: failure}
	cases := []struct {
		name string
		args []string
		run  func(io.Writer, []string) error
	}{
		{"sessions", nil, func(out io.Writer, args []string) error { return runSessions(out, sessions, args, "cafe0001") }},
		{"spawn", nil, func(out io.Writer, args []string) error { return runSpawn(out, sessions, args, "cafe0001") }},
		{"send", []string{"beef1234", "ship it"}, func(out io.Writer, args []string) error { return runSend(out, sessions, args, "cafe0001") }},
		{"read", []string{"beef1234"}, func(out io.Writer, args []string) error { return runRead(out, sessions, args, "cafe0001") }},
		{"wait", []string{"beef1234"}, func(out io.Writer, args []string) error { return runWait(out, sessions, args, "cafe0001") }},
		{"message-status", []string{"7"}, func(out io.Writer, args []string) error { return runMessageStatus(out, sessions, args, "cafe0001") }},
		{"kill", []string{"beef1234"}, func(out io.Writer, args []string) error { return runKill(out, sessions, args, "cafe0001") }},
		{"revive", []string{"beef1234"}, func(out io.Writer, args []string) error { return runRevive(out, sessions, args, "cafe0001") }},
		{"archive", []string{"beef1234"}, func(out io.Writer, args []string) error { return runArchive(out, sessions, args, "cafe0001") }},
		{"mute", []string{"beef1234"}, func(out io.Writer, args []string) error { return runMute(out, sessions, args, "cafe0001") }},
		{"groups", nil, func(out io.Writer, args []string) error { return runGroups(out, sessions, args, "cafe0001") }},
		{"create-group", []string{"api/web"}, func(out io.Writer, args []string) error { return runCreateGroup(out, sessions, args, "cafe0001") }},
		{"pin-group", []string{"api/web"}, func(out io.Writer, args []string) error { return runPinGroup(out, sessions, args, "cafe0001") }},
		{"delete-group", []string{"api/web"}, func(out io.Writer, args []string) error { return runDeleteGroup(out, sessions, args, "cafe0001") }},
		{"task list", nil, func(out io.Writer, args []string) error { return runTaskList(out, sessions, args, "cafe0001") }},
		{"task create", []string{"ship the api"}, func(out io.Writer, args []string) error { return runTaskCreate(out, sessions, args, "cafe0001") }},
		{"task claim", nil, func(out io.Writer, args []string) error { return runTaskClaim(out, sessions, args, "cafe0001") }},
		{"task finish", []string{"t1"}, func(out io.Writer, args []string) error { return runTaskFinish(out, sessions, args, "cafe0001") }},
		{"task release", []string{"t1"}, func(out io.Writer, args []string) error { return runTaskRelease(out, sessions, args, "cafe0001") }},
		{"task delete", []string{"t1"}, func(out io.Writer, args []string) error { return runTaskDelete(out, sessions, args, "cafe0001") }},
		{"task prune", nil, func(out io.Writer, args []string) error { return runTaskPrune(out, sessions, args, "cafe0001") }},
		{"reserve", []string{"internal/cli"}, func(out io.Writer, args []string) error { return runReserve(out, sessions, args, "cafe0001") }},
		{"release-files", nil, func(out io.Writer, args []string) error { return runReleaseFiles(out, sessions, args, "cafe0001") }},
		{"reservations", nil, func(out io.Writer, args []string) error { return runReservations(out, sessions, args, "cafe0001") }},
		{"terminal list", nil, func(out io.Writer, args []string) error { return runTerminalList(out, terminals, args, "cafe0001") }},
		{"terminal create", nil, func(out io.Writer, args []string) error { return runTerminalCreate(out, terminals, args, "cafe0001") }},
		{"terminal send", []string{"t1"}, func(out io.Writer, args []string) error { return runTerminalSend(out, terminals, args, "cafe0001") }},
		{"terminal read", []string{"t1"}, func(out io.Writer, args []string) error { return runTerminalRead(out, terminals, args, "cafe0001") }},
		{"terminal close", []string{"t1"}, func(out io.Writer, args []string) error { return runTerminalClose(out, terminals, args, "cafe0001") }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			err := testCase.run(out, testCase.args)
			if !errors.Is(err, failure) {
				t.Fatalf("error = %v, want the layer's own", err)
			}
			if out.Len() != 0 {
				t.Fatalf("a failed call printed a result anyway: %q", out.String())
			}
		})
	}
}

func TestJSONFlagPrintsTheRecord(t *testing.T) {
	out := &bytes.Buffer{}
	fake := &fakeSessions{session: sampleSession()}
	if err := runSessions(out, fake, []string{"--json"}, "cafe0001"); err != nil {
		t.Fatalf("sessions --json: %v", err)
	}
	var listed sessioncmd.SessionList
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatalf("sessions --json is not JSON: %v (%q)", err, out.String())
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != "beef1234" || listed.Sessions[0].Tool != "claude" {
		t.Fatalf("sessions --json = %+v", listed)
	}
	// A shell caller scripting against the list has to be able to tell a
	// quiet board from one the limit cut short.
	if listed.Matched != 1 || listed.Returned != 1 || listed.Truncated {
		t.Fatalf("sessions --json does not report what the filters matched: %+v", listed)
	}

	released := &bytes.Buffer{}
	if err := runReleaseFiles(released, &fakeSessions{released: 3}, []string{"--json"}, "cafe0001"); err != nil {
		t.Fatalf("release-files --json: %v", err)
	}
	var count releasedCount
	if err := json.Unmarshal(released.Bytes(), &count); err != nil {
		t.Fatalf("release-files --json is not JSON: %v (%q)", err, released.String())
	}
	if count.Released != 3 {
		t.Fatalf("release-files --json = %+v", count)
	}
}

func TestMissingSessionIDIsAUsageError(t *testing.T) {
	for name, run := range map[string]func(*bytes.Buffer, *fakeSessions, []string) error{
		"read": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runRead(out, f, args, "cafe0001")
		},
		"kill": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runKill(out, f, args, "cafe0001")
		},
		"revive": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runRevive(out, f, args, "cafe0001")
		},
		"archive": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runArchive(out, f, args, "cafe0001")
		},
		"wait": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runWait(out, f, args, "cafe0001")
		},
		"send": func(out *bytes.Buffer, f *fakeSessions, args []string) error {
			return runSend(out, f, args, "cafe0001")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeSessions{session: sampleSession()}
			err := run(&bytes.Buffer{}, fake, nil)
			if err == nil {
				t.Fatal("a command with no session id should not reach the layer")
			}
			if !strings.HasPrefix(err.Error(), "usage: gate-inbox "+name) {
				t.Fatalf("error = %q, want the usage line", err)
			}
			if fake.callerID != "" {
				t.Fatal("the layer was called despite the missing id")
			}
		})
	}
}

func TestHelpFlagPrintsUsageAndStops(t *testing.T) {
	out := &bytes.Buffer{}
	fake := &fakeSessions{session: sampleSession()}
	err := runSessions(out, fake, []string{"-h"}, "cafe0001")
	if !errors.Is(err, ErrUsageShown) {
		t.Fatalf("-h should return ErrUsageShown, got %v", err)
	}
	if !strings.Contains(out.String(), "usage: gate-inbox "+usageSessions) {
		t.Fatalf("-h output = %q", out.String())
	}
	if fake.callCount != 0 {
		t.Fatal("-h should not reach the layer")
	}

	group := &bytes.Buffer{}
	if err := dispatch(group, "task", taskVerbs(), []string{"-h"}, "cafe0001", t.TempDir()); !errors.Is(err, ErrUsageShown) {
		t.Fatalf("task -h should return ErrUsageShown, got %v", err)
	}
	if !strings.Contains(group.String(), usageTaskClaim) {
		t.Fatalf("task -h output = %q", group.String())
	}
}

func TestTaskGroupRejectsAnUnknownVerb(t *testing.T) {
	err := dispatch(&bytes.Buffer{}, "task", taskVerbs(), []string{"finnish", "t1"}, "cafe0001", t.TempDir())
	if err == nil {
		t.Fatal("an unknown verb should not dispatch")
	}
	want := `task has no "finnish" command; it takes list, create, claim, assign, finish, release, delete, prune`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}

	bare := dispatch(&bytes.Buffer{}, "task", taskVerbs(), nil, "cafe0001", t.TempDir())
	if bare == nil || bare.Error() != "usage: gate-inbox task <list|create|claim|assign|finish|release|delete|prune>" {
		t.Fatalf("a bare group should print its verbs, got %v", bare)
	}
}

// A bulleted or dash-leading line is ordinary agent prose, and the MCP
// front takes it without ceremony. Reading it as a flag makes the shell
// front refuse text the other front accepts, over a "--" escape that
// appears in no usage line.
func TestOperandTextMayStartWithADash(t *testing.T) {
	sent := &fakeSessions{session: sampleSession()}
	if err := runSend(&bytes.Buffer{}, sent, []string{"beef1234", "- fix the parser"}, "cafe0001"); err != nil {
		t.Fatalf("send with a dash-leading message: %v", err)
	}
	if sent.message != "- fix the parser" {
		t.Fatalf("message = %q", sent.message)
	}

	created := &fakeSessions{task: sessioncmd.Task{ID: "t1", Title: "-n flag handling", State: "pending"}}
	args := []string{"-n flag handling", "--body", "- start with the parser", "--json"}
	out := &bytes.Buffer{}
	if err := runTaskCreate(out, created, args, "cafe0001"); err != nil {
		t.Fatalf("task create with a dash-leading title: %v", err)
	}
	if created.title != "-n flag handling" || created.body != "- start with the parser" {
		t.Fatalf("create got title %q body %q", created.title, created.body)
	}
	// The flags either side of that text still have to be read as flags.
	if !json.Valid(out.Bytes()) {
		t.Fatalf("--json after a dash-leading operand was swallowed: %q", out.String())
	}

	// A flag the command does not define is still an operand, so the arity
	// check refuses it with the usage line rather than accepting it.
	if err := runSessions(&bytes.Buffer{}, &fakeSessions{}, []string{"--jsonn"}, "cafe0001"); err == nil {
		t.Fatal("an unknown flag should not be accepted as a session operand")
	}
}

// Help must not promise a flag a command refuses: an agent that believes a
// blanket promise gets "flag provided but not defined" instead of a record.
func TestJSONIsPromisedOnlyWhereTheCommandTakesIt(t *testing.T) {
	preamble, _, found := strings.Cut(Help(), "\n"+sessionSection().title)
	if !found {
		t.Fatalf("help has no sections:\n%s", Help())
	}
	if strings.Contains(preamble, "--json") {
		t.Fatalf("the preamble promises --json for every command, and several refuse it:\n%s", preamble)
	}

	cases := []struct {
		usage string
		run   func(*bytes.Buffer, []string) error
	}{
		{usageSessions, func(out *bytes.Buffer, args []string) error {
			return runSessions(out, &fakeSessions{session: sampleSession()}, args, "cafe0001")
		}},
		{usageTaskDelete, func(out *bytes.Buffer, args []string) error {
			return runTaskDelete(out, &fakeSessions{}, append([]string{"t1"}, args...), "cafe0001")
		}},
		{usageTerminalSend, func(out *bytes.Buffer, args []string) error {
			return runTerminalSend(out, &fakeTerminals{}, append([]string{"t1", "--keys", "C-c"}, args...), "cafe0001")
		}},
		{usageRename, func(out *bytes.Buffer, args []string) error {
			return runRename(out, append([]string{"payments-fix"}, args...), "cafe0001", t.TempDir())
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.usage, func(t *testing.T) {
			err := testCase.run(&bytes.Buffer{}, []string{"--json"})
			if advertised := strings.Contains(testCase.usage, "--json"); advertised != (err == nil) {
				t.Fatalf("usage %q disagrees with what --json did: %v", testCase.usage, err)
			}
		})
	}
}

// Which input kind went into a terminal, and whether an archive archived or
// restored, are the layer's answers. A front that reads them back off its
// own arguments drifts from the other front the moment either changes.
func TestAFrontReportsWhatTheLayerDecided(t *testing.T) {
	// A blank command is no command, so the layer sends the keys; the front
	// saw a --command flag either way.
	sent := &bytes.Buffer{}
	if err := runTerminalSend(sent, &fakeTerminals{}, []string{"t1", "--command", "   ", "--keys", "C-c"}, "cafe0001"); err != nil {
		t.Fatalf("terminal send: %v", err)
	}
	if sent.String() != "sent keys to terminal t1\n" {
		t.Fatalf("terminal send output = %q", sent.String())
	}

	archived := &bytes.Buffer{}
	if err := runArchive(archived, &fakeSessions{session: sampleSession()}, []string{"beef1234", "--restore"}, "cafe0001"); err != nil {
		t.Fatalf("archive --restore: %v", err)
	}
	if !strings.HasPrefix(archived.String(), "restored ") {
		t.Fatalf("archive --restore output = %q", archived.String())
	}

	muted := &bytes.Buffer{}
	fake := &fakeSessions{}
	if err := runMute(muted, fake, []string{"beef1234"}, "cafe0001"); err != nil {
		t.Fatalf("mute: %v", err)
	}
	if fake.callerID != "cafe0001" || fake.targetID != "beef1234" || !fake.muted {
		t.Fatalf("mute forwarded caller=%q target=%q muted=%v", fake.callerID, fake.targetID, fake.muted)
	}
	if !strings.HasPrefix(muted.String(), "muted ") {
		t.Fatalf("mute output = %q", muted.String())
	}
	if err := runMute(&bytes.Buffer{}, fake, []string{"beef1234", "--off"}, "cafe0001"); err != nil {
		t.Fatalf("mute --off: %v", err)
	}
	if fake.muted {
		t.Fatal("--off did not clear the mute")
	}
}

// --for and --until make the mute a snooze, which goes to its own call with
// the end worked out; a mute that both ends and does not is refused.
func TestMuteForAndUntilSnooze(t *testing.T) {
	fake := &fakeSessions{snoozeOn: true}
	out := &bytes.Buffer{}
	asked := time.Now()
	if err := runMute(out, fake, []string{"beef1234", "--for", "4h"}, "cafe0001"); err != nil {
		t.Fatalf("mute --for: %v", err)
	}
	if left := fake.snoozedUntil.Sub(asked); fake.targetID != "beef1234" || left < 4*time.Hour || left > 4*time.Hour+time.Minute {
		t.Fatalf("mute --for 4h snoozed %q for %v", fake.targetID, left)
	}
	if !strings.HasPrefix(out.String(), "muted until ") {
		t.Fatalf("mute --for output = %q, want it to say when the session is back", out.String())
	}

	fake = &fakeSessions{snoozeOn: true}
	if err := runMute(&bytes.Buffer{}, fake, []string{"beef1234", "--until", "2999-01-02 03:04"}, "cafe0001"); err != nil {
		t.Fatalf("mute --until: %v", err)
	}
	if want := time.Date(2999, 1, 2, 3, 4, 0, 0, time.Local); !fake.snoozedUntil.Equal(want) {
		t.Fatalf("mute --until snoozed until %v, want %v", fake.snoozedUntil, want)
	}

	for args, want := range map[string]string{
		"--for 4h --until 23:00": "not both",
		"--off --for 4h":         "--off unmutes",
		"--for soon":             "not a duration",
		"--for -1h":              "more than zero",
		"--until 2001-01-01":     "has passed",
		"--until teatime":        "not a time",
	} {
		fake = &fakeSessions{snoozeOn: true}
		err := runMute(&bytes.Buffer{}, fake, append([]string{"beef1234"}, strings.Fields(args)...), "cafe0001")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("mute %s: err = %v, want %q", args, err, want)
		}
		if fake.targetID != "" {
			t.Errorf("mute %s reached the session", args)
		}
	}
}

// Timed snooze ships off. Off, mute neither offers --for and --until in its
// usage nor accepts them, and nothing is snoozed; a plain mute still works.
func TestMuteOffersNoSnoozeWhileTheExperimentIsOff(t *testing.T) {
	for _, args := range [][]string{{"beef1234", "--for", "4h"}, {"beef1234", "--until", "23:00"}} {
		fake := &fakeSessions{}
		err := runMute(&bytes.Buffer{}, fake, args, "cafe0001")
		if err == nil || !strings.HasSuffix(err.Error(), usageMute) {
			t.Errorf("mute %v while off: err = %v, want the usage without the snooze flags", args[1:], err)
		}
		if fake.targetID != "" || !fake.snoozedUntil.IsZero() {
			t.Errorf("mute %v while off reached the session", args[1:])
		}
	}
	out := &bytes.Buffer{}
	if err := runMute(out, &fakeSessions{}, []string{"-h"}, "cafe0001"); err != ErrUsageShown {
		t.Fatalf("mute -h: err = %v", err)
	}
	if strings.Contains(out.String(), "--for") || strings.Contains(out.String(), "--until") || strings.Contains(out.String(), "snooze") {
		t.Fatalf("mute -h offers a snooze while the experiment is off:\n%s", out.String())
	}
	fake := &fakeSessions{}
	if err := runMute(&bytes.Buffer{}, fake, []string{"beef1234"}, "cafe0001"); err != nil || !fake.muted || !fake.snoozedUntil.IsZero() {
		t.Fatalf("plain mute while off: err = %v muted = %v snoozed until %v", err, fake.muted, fake.snoozedUntil)
	}
	if help := Help(); strings.Contains(help, usageMuteSnooze) || strings.Contains(help, "snooze") {
		t.Fatal("the top-level help offers a snooze")
	}

	out = &bytes.Buffer{}
	if err := runMute(out, &fakeSessions{snoozeOn: true}, []string{"-h"}, "cafe0001"); err != ErrUsageShown {
		t.Fatalf("mute -h: err = %v", err)
	}
	if !strings.Contains(out.String(), "--for") || !strings.Contains(out.String(), "--until") {
		t.Fatalf("mute -h with the experiment on does not offer the snooze flags:\n%s", out.String())
	}
}

// With the experiment on, mute with no session id is the calling session
// snoozing itself; off, the id is still required.
func TestMuteWithNoIDSnoozesTheCaller(t *testing.T) {
	fake := &fakeSessions{snoozeOn: true}
	if err := runMute(&bytes.Buffer{}, fake, []string{"--for", "30m"}, "cafe0001"); err != nil {
		t.Fatalf("mute --for with no id: %v", err)
	}
	if fake.targetID != "" || fake.snoozedUntil.IsZero() {
		t.Fatalf("mute --for with no id snoozed %q until %v, want the caller (no target named)", fake.targetID, fake.snoozedUntil)
	}
	fake = &fakeSessions{snoozeOn: true}
	if err := runMute(&bytes.Buffer{}, fake, []string{"--off"}, "cafe0001"); err != nil || fake.callerID != "cafe0001" || fake.muted || fake.targetID != "" {
		t.Fatalf("mute --off with no id: err = %v caller %q muted = %v target %q", err, fake.callerID, fake.muted, fake.targetID)
	}

	fake = &fakeSessions{}
	if err := runMute(&bytes.Buffer{}, fake, nil, "cafe0001"); err == nil || !strings.HasSuffix(err.Error(), usageMute) {
		t.Fatalf("mute with no id while off: err = %v, want the usage", err)
	}
	if fake.muted {
		t.Fatal("mute with no id while off reached the session")
	}
}

func TestCleanupChildrenForwardsItsFilters(t *testing.T) {
	fake := &fakeSessions{}
	out := &bytes.Buffer{}
	if err := runCleanupChildren(out, fake, []string{"--status", "finished,idle", "--status", "errored", "--dry-run"}, "cafe0001"); err != nil {
		t.Fatalf("cleanup-children: %v", err)
	}
	if fake.callerID != "cafe0001" {
		t.Fatalf("caller = %q, want the calling session", fake.callerID)
	}
	want := sessioncmd.CleanupOptions{Statuses: []string{"finished", "idle", "errored"}, DryRun: true}
	if !reflect.DeepEqual(fake.cleanup, want) {
		t.Fatalf("options = %+v, want %+v", fake.cleanup, want)
	}
	if !strings.HasPrefix(out.String(), "archived 1 of 2 children") || !strings.Contains(out.String(), "kid-b (kid-b) left: working") {
		t.Fatalf("output = %q", out.String())
	}

	fake = &fakeSessions{}
	if err := runCleanupChildren(&bytes.Buffer{}, fake, []string{"--all"}, "cafe0001"); err != nil {
		t.Fatalf("cleanup-children --all: %v", err)
	}
	if !fake.cleanup.All || len(fake.cleanup.Statuses) != 0 {
		t.Fatalf("--all options = %+v", fake.cleanup)
	}
	if err := runCleanupChildren(&bytes.Buffer{}, &fakeSessions{}, []string{"stray"}, "cafe0001"); err == nil {
		t.Fatal("cleanup-children took an operand it has no use for")
	}
}

// ownLoginWarning is a spawn's note after its chosen account proved
// unavailable.
const ownLoginWarning = "account CAROL3 is unavailable: its secret version is disabled; launched on the CLI's own login"

// A spawn that fell back says so in its text and, as warning, in its JSON;
// one that did not has no warning field at all.
func TestSpawnReportsAFallbackWarning(t *testing.T) {
	fell := sampleSession()
	fell.AccountNote = ownLoginWarning
	var text bytes.Buffer
	if err := runSpawn(&text, &fakeSessions{session: fell}, []string{"--name", "fell-back"}, "cafe0001"); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if !strings.Contains(text.String(), "("+ownLoginWarning+")") {
		t.Fatalf("spawn text = %q", text.String())
	}
	for _, tc := range []struct {
		session sessioncmd.Session
		want    any
	}{{fell, ownLoginWarning}, {sampleSession(), nil}} {
		var out bytes.Buffer
		if err := runSpawn(&out, &fakeSessions{session: tc.session}, []string{"--name", "fell-back", "--json"}, "cafe0001"); err != nil {
			t.Fatalf("spawn --json: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("spawn --json printed %q: %v", out.String(), err)
		}
		if got["id"] != "beef1234" || got["warning"] != tc.want {
			t.Fatalf("spawn --json = %s, want warning %v", out.String(), tc.want)
		}
	}
}

func TestSpawnKeepReachesCreate(t *testing.T) {
	fake := &fakeSessions{session: sampleSession()}
	if err := runSpawn(&bytes.Buffer{}, fake, []string{"--name", "kept", "--keep"}, "cafe0001"); err != nil {
		t.Fatalf("spawn --keep: %v", err)
	}
	if !fake.opts.Keep {
		t.Fatalf("spawn --keep options = %+v, want Keep", fake.opts)
	}
}

func TestSpawnProviderReachesCreate(t *testing.T) {
	fake := &fakeSessions{session: sampleSession()}
	if err := runSpawn(&bytes.Buffer{}, fake, []string{"--name", "routed", "--provider", "proxy"}, "cafe0001"); err != nil {
		t.Fatalf("spawn --provider: %v", err)
	}
	if fake.opts.Provider != "proxy" {
		t.Fatalf("spawn --provider options = %+v", fake.opts)
	}
}

func TestSpawnRouteFromReachesCreate(t *testing.T) {
	// A spawn from no session is the operator's. From inside an agent (its
	// CLI sets agentEnv) it is refused, which is the guard and not what this
	// test is about.
	t.Setenv(agentEnv, "")
	fake := &fakeSessions{session: sampleSession()}
	if err := runSpawn(&bytes.Buffer{}, fake, []string{"--route-from", "cafe0001", "--priority", "high", "--nest=false"}, ""); err != nil {
		t.Fatal(err)
	}
	if fake.opts.RouteFrom != "cafe0001" || fake.opts.Tool != "" || fake.opts.Priority != "high" {
		t.Fatalf("spawn --route-from options = %+v", fake.opts)
	}
}

func TestProvidersListsForOneTool(t *testing.T) {
	fake := &fakeSessions{}
	var out bytes.Buffer
	if err := runProviders(&out, fake, []string{"--tool", "claude"}, ""); err != nil {
		t.Fatal(err)
	}
	if fake.providerTool != "claude" || !strings.Contains(out.String(), "proxy (anthropic wire, https://proxy.example)") {
		t.Fatalf("asked for %q, printed %q", fake.providerTool, out.String())
	}
}

// Every way the shell names a spawn's tasks reaches Create, in order: ids,
// then titles, then the JSON a stale MCP server delegates with.
func TestSpawnTasksReachCreate(t *testing.T) {
	fake := &fakeSessions{session: sampleSession()}
	if err := runSpawn(&bytes.Buffer{}, fake, []string{
		"--name", "worker", "--task", "t1,t2", "--new-task", "write docs",
		"--tasks-json", `[{"title":"backfill","body":"every row","depends_on":["t1"]}]`,
	}, "cafe0001"); err != nil {
		t.Fatalf("spawn with tasks: %v", err)
	}
	want := []sessioncmd.SpawnTask{{ID: "t1"}, {ID: "t2"}, {Title: "write docs"}, {Title: "backfill", Body: "every row", DependsOn: []string{"t1"}}}
	if !reflect.DeepEqual(fake.opts.Tasks, want) {
		t.Fatalf("spawn tasks = %+v, want %+v", fake.opts.Tasks, want)
	}
	if err := runSpawn(&bytes.Buffer{}, fake, []string{"--tasks-json", "{nope"}, "cafe0001"); err == nil || !strings.Contains(err.Error(), "--tasks-json") {
		t.Fatalf("malformed --tasks-json = %v", err)
	}
}

func TestCommandsAndHelpCoverEverySection(t *testing.T) {
	table := Commands()
	registered := []string{
		"sessions", "spawn", "send", "read", "send-children", "place", "group", "answer", "dismiss", "wait", "message-status", "kill", "revive", "migrate", "move", "accounts", "providers", "switch-account", "archive", "mute", "cleanup-children", "park", "unpark", "follow-up", "hibernate",
		"groups", "create-group", "pin-group", "delete-group", "task", "reserve", "release-files", "reservations", "terminal",
		"rename", "priority", "sweep", "tokens", "config", "db", "pi-rule-counts", "stop", "_finish-stop", "children", "inbox", "pr-owner", "pr-feedback",
	}
	for _, name := range registered {
		if table[name] == nil {
			t.Fatalf("%s is not registered as a subcommand", name)
		}
	}
	if len(table) != len(registered) {
		t.Fatalf("the command table holds %d entries, not the %d named here: %v", len(table), len(registered), table)
	}

	help := Help()
	for _, line := range []string{usageSessions, usageChildren, usageReserve, usageTerminalSend, usageRename, usagePriority, usageSweep, usagePiRuleCounts, usageInboxServe, usagePROwner, usagePRFeedback,
		"task <list|create|claim|assign|finish|release|delete|prune>"} {
		if !strings.Contains(help, line) {
			t.Fatalf("help is missing %q:\n%s", line, help)
		}
	}
}

// Both fronts reach one layer, so a filter the MCP tool takes and the
// subcommand does not is a shell caller left with the whole board.
func TestSessionsSubcommandCarriesTheSameFiltersAsTheTool(t *testing.T) {
	sessions := &fakeSessions{session: sampleSession()}
	out := &bytes.Buffer{}
	if err := runSessions(out, sessions, []string{
		"--parent", "me", "--status", "working,waiting",
		"--include-archived", "--limit", "5",
	}, "cafe0001"); err != nil {
		t.Fatalf("runSessions: %v", err)
	}
	opts := sessions.listOpts
	if opts.Parent != "me" || strings.Join(opts.Status, ",") != "working,waiting" ||
		!opts.IncludeArchived || opts.Limit != 5 {
		t.Fatalf("flags reached the layer as %+v", opts)
	}
	// An omitted --limit still asks for the documented default rather than
	// leaving the layer to guess what a shell caller wanted.
	if err := runSessions(&bytes.Buffer{}, sessions, nil, "cafe0001"); err != nil {
		t.Fatalf("runSessions bare: %v", err)
	}
	if bare := sessions.listOpts; bare.Limit != sessioncmd.DefaultSessionLimit || bare.Parent != "" ||
		len(bare.Status) != 0 || bare.IncludeArchived {
		t.Fatalf("a bare call asked for %+v", bare)
	}
}

func TestSessionsSelfUsesResolvedCaller(t *testing.T) {
	sessions := &fakeSessions{}
	if err := runSessions(&bytes.Buffer{}, sessions, []string{"--self", "--json"}, "cafe0001"); err != nil {
		t.Fatal(err)
	}
	if sessions.listOpts.ID != "cafe0001" {
		t.Fatalf("sessions --self options = %+v", sessions.listOpts)
	}
	if err := runSessions(&bytes.Buffer{}, sessions, []string{"--self"}, ""); err == nil {
		t.Fatal("sessions --self should refuse a caller outside the board")
	}
}

func TestSessionsExposeConversationIDsOnlyWhenRequested(t *testing.T) {
	// These cases are the operator's shell. Run from inside an agent (its
	// CLI sets agentEnv), the flag is refused, which is the guard and
	// not what this test is about.
	t.Setenv(agentEnv, "")
	sample := sampleSession()
	sample.AgentSessionID = "native-thread"
	for _, tc := range []struct {
		name     string
		args     []string
		running  bool
		archived bool
		want     string
	}{
		{name: "ordinary JSON", args: []string{"--json"}, running: true},
		{name: "live", args: []string{"--json", "--conversation-ids"}, running: true, want: sample.AgentSessionID},
		{name: "stopped", args: []string{"--json", "--conversation-ids"}},
		{name: "archived", args: []string{"--json", "--conversation-ids"}, running: true, archived: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := sample
			row.Running, row.Archived = tc.running, tc.archived
			var out bytes.Buffer
			if err := runSessions(&out, &fakeSessions{session: row}, tc.args, ""); err != nil {
				t.Fatal(err)
			}
			var result struct {
				sessioncmd.SessionList
				ConversationIDs map[string]string `json:"conversation_ids"`
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Sessions) != 1 || result.ConversationIDs[row.ID] != tc.want {
				t.Fatalf("unexpected session list: %s", out.String())
			}
			if tc.name == "ordinary JSON" && result.ConversationIDs != nil {
				t.Fatalf("ordinary JSON exposed conversation metadata: %s", out.String())
			}
		})
	}
}

// Inside an agent the conversation ids stay hidden: --conversation-ids is
// the operator's, and refused when the agent's CLI marks the environment.
func TestSessionsRefuseConversationIDsInsideAnAgent(t *testing.T) {
	t.Setenv(agentEnv, "1")
	err := runSessions(io.Discard, &fakeSessions{session: sampleSession()}, []string{"--json", "--conversation-ids"}, "")
	if err == nil || !strings.Contains(err.Error(), "operator's shell") {
		t.Fatalf("--conversation-ids inside an agent = %v, want refused", err)
	}
}

// From a plain shell spawn is the operator's own: it must be detached, it
// takes the shell's directory when none is named, an agent cannot claim it,
// and each --arg reaches the CLI whole, commas and all.
func TestSpawnFromOutsideAnySession(t *testing.T) {
	t.Setenv(agentEnv, "")
	sessions := &fakeSessions{session: sampleSession()}
	if err := runSpawn(io.Discard, sessions, []string{"--tool", "claude"}, ""); err == nil || !strings.Contains(err.Error(), "--nest=false") {
		t.Fatalf("nested spawn from a plain shell error = %v", err)
	}
	if err := runSpawn(io.Discard, sessions, []string{"--nest=false", "--tool", "claude", "--arg", "--chrome", "--arg", "a,b"}, ""); err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if sessions.callerID != "" || sessions.opts.Directory != cwd || !slices.Equal(sessions.opts.Args, []string{"--chrome", "a,b"}) {
		t.Fatalf("caller %q, opts %+v", sessions.callerID, sessions.opts)
	}
	t.Setenv(agentEnv, "1")
	if err := runSpawn(io.Discard, sessions, []string{"--nest=false", "--tool", "claude"}, ""); err == nil || !strings.Contains(err.Error(), agentEnv) {
		t.Fatalf("agent operator spawn error = %v", err)
	}
}

// From a plain shell an archive is the operator's own, as the board's archive
// key is: it files or restores the session it names, a session's archive
// stays the caller's, and an agent outside the board cannot claim it.
func TestArchiveFromOutsideAnySession(t *testing.T) {
	t.Setenv(agentEnv, "")
	filed := &fakeSessions{session: sampleSession()}
	if err := runArchive(io.Discard, filed, []string{"beef1234"}, ""); err != nil {
		t.Fatal(err)
	}
	if !filed.operator || filed.targetID != "beef1234" || !filed.archived {
		t.Fatalf("operator %v, target %q, archived %v", filed.operator, filed.targetID, filed.archived)
	}
	restored := &fakeSessions{session: sampleSession()}
	if err := runArchive(io.Discard, restored, []string{"--restore", "beef1234"}, ""); err != nil || !restored.operator || restored.archived {
		t.Fatalf("operator restore: err %v, operator %v, archived %v", err, restored.operator, restored.archived)
	}
	inside := &fakeSessions{session: sampleSession()}
	if err := runArchive(io.Discard, inside, []string{"beef1234"}, "cafe0001"); err != nil || inside.operator || inside.callerID != "cafe0001" {
		t.Fatalf("archive from a session: err %v, operator %v, caller %q", err, inside.operator, inside.callerID)
	}
	t.Setenv(agentEnv, "1")
	agent := &fakeSessions{session: sampleSession()}
	if err := runArchive(io.Discard, agent, []string{"beef1234"}, ""); err == nil || !strings.Contains(err.Error(), agentEnv) {
		t.Fatalf("agent operator archive error = %v", err)
	}
	if agent.operator || agent.targetID != "" {
		t.Fatal("the refused archive still reached the layer")
	}
}

func TestRunDismissTakesAnOptionalMessage(t *testing.T) {
	fake := &fakeSessions{}
	var out bytes.Buffer
	if err := runDismiss(&out, fake, []string{"s9", "Carry on.", "--subject", "census"}, "cafe0001"); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if fake.targetID != "s9" || fake.message != "Carry on." || fake.subject != "census" || !strings.Contains(out.String(), "dismissed the") {
		t.Fatalf("got target %q message %q subject %q, out %q", fake.targetID, fake.message, fake.subject, out.String())
	}
	if err := runDismiss(&bytes.Buffer{}, fake, []string{"s9"}, "cafe0001"); err != nil || fake.message != "" {
		t.Fatalf("dismiss without a message: %v, message %q", err, fake.message)
	}
}

// follow-up --on takes its target as the operand; a time follow-up takes
// none, and --show, --cancel and --now are one at a time.
func TestFollowUpSchedulesATimeOrACondition(t *testing.T) {
	fake := &fakeSessions{}
	asked := time.Now()
	if err := runFollowUp(&bytes.Buffer{}, fake, []string{"--in", "30m", "--note", "check the deploy"}, "cafe0001"); err != nil {
		t.Fatalf("follow-up --in: %v", err)
	}
	if left := fake.followUpSpec.At.Sub(asked); fake.followUpSpec.Kind != "" || left < 30*time.Minute || left > 31*time.Minute {
		t.Fatalf("follow-up --in 30m = %+v", fake.followUpSpec)
	}
	fake = &fakeSessions{}
	if err := runFollowUp(&bytes.Buffer{}, fake, []string{"--on", "run", "--note", "read the logs", "octo/app/runs/7"}, "cafe0001"); err != nil {
		t.Fatalf("follow-up --on run: %v", err)
	}
	if fake.followUpSpec.Kind != "run" || fake.followUpSpec.Target != "octo/app/runs/7" {
		t.Fatalf("follow-up --on run = %+v", fake.followUpSpec)
	}
	if err := runFollowUp(&bytes.Buffer{}, &fakeSessions{}, []string{"--in", "5m", "--note", "x", "octo/app#1"}, "cafe0001"); err == nil {
		t.Fatal("a time follow-up with a target was accepted")
	}
	if err := runFollowUp(&bytes.Buffer{}, &fakeSessions{}, []string{"--show", "--cancel"}, "cafe0001"); err == nil {
		t.Fatal("--show with --cancel was accepted")
	}
	fake = &fakeSessions{}
	if err := runFollowUp(&bytes.Buffer{}, fake, []string{"beef1234", "--now"}, ""); err != nil || fake.followUpNow != "beef1234" {
		t.Fatalf("follow-up --now = %q %v", fake.followUpNow, err)
	}
}
