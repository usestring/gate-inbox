// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/hostmove"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

const (
	usageSessions      = "sessions [--self] [--parent <id|me>] [--status <state>] [--include-archived] [--limit <n>] [--json [--conversation-ids]]"
	usageSpawn         = "spawn [--name <name>] [--prompt <text>] [--tool <cli>] [--model <model>] [--provider <name>] [--route-from <session-id>] [--priority <tier>] [--track-usage-as <id>] [--group <path>] [--directory <path>] [--directory-reason <why>] [--nest] [--keep] [--task <id,id>] [--new-task <title>]... [--tasks-json <json>] [--arg <cli-arg>]... [--json]"
	usageSend          = `send <session-id> "<message>" [--subject <label>] [--interrupt] [--as-human] [--relay_question <question>] [--in_reply_to_message_id <id>] [--json]`
	usageRead          = "read <session-id> [--since <cursor>] [--json]"
	usageSendChildren  = "send-children \"<message>\" [--json]"
	usagePlace         = "place <session-id> [--release] [--json]"
	usageGroup         = "group <session-id>... --group <path> [--json]"
	usageAnswer        = "answer <session-id> [\"<answer>\" | --answers-json <json> [--submit=false] | --keys-json <json>] [--relay] [--json]"
	usageDismiss       = "dismiss <session-id> [\"<message>\"] [--subject <label>] [--json]"
	usageWait          = "wait [<session-id>... | --children | --message-id <id>] [--until <state|milestone>] [--timeout <duration>] [--json]"
	usageMessageStatus = "message-status <message-id> [--json]"
	usageKill          = "kill <session-id> [--json]"
	usageStop          = "stop [--archive] [--dry-run] [--json]"
	usageRevive        = "revive <session-id> [--json]"
	usageMigrate       = "migrate <session-id> --tool <cli> [--name <name>] [--json]"
	usageMove          = "move <session-id> --host <host|local> [--from <host>] [--dir <directory>] [--json]"
	usageAccounts      = "accounts [--tool <cli>] [--json]"
	usageProviders     = "providers [--tool <cli>] [--json]"
	usageSwitchAccount = "switch-account <session-id> [--account <name>] [--json]"
	usageArchive       = "archive <session-id> [--restore] [--json]"
	usageMute          = "mute <session-id> [--off] [--json]"
	usageMuteSnooze    = "mute [<session-id>] [--for <duration> | --until <time> | --off] [--json]"
	usageCleanup       = "cleanup-children [--status <state>] [--all] [--dry-run] [--json]"
	usagePark          = "park [--dry-run] [--json]"
	usageUnpark        = "unpark [--json]"
	usageHibernate     = "hibernate [<session-id> | --self | --idle <duration>] [--dry-run] [--json]"
	usageFollowUp      = "follow-up (--in <length> | --at <time> | --on <condition> <target>) --note <text> [--deadline <length|time>] [--json]\n       follow-up [<session-id>] (--show | --cancel | --now) [--json]"
	usageGroups        = "groups [--json]"
	usageCreateGroup   = "create-group <path> [--directory <path>] [--pin] [--json]"
	usagePinGroup      = "pin-group <path> [--off] [--json]"
	usageDeleteGroup   = "delete-group <path> [--json]"
)

type sessionCommands interface {
	BoardList(opts sessioncmd.ListOptions) (sessioncmd.SessionList, error)
	List(sessionID string, opts sessioncmd.ListOptions) (sessioncmd.SessionList, error)
	Create(sessionID string, opts sessioncmd.CreateSessionOptions) (sessioncmd.Session, error)
	Send(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error)
	SendReply(sessionID, targetID, message, subject string, interrupt bool, inReplyTo int64) (sessioncmd.SendResult, error)
	SendChildren(sessionID, message string) (sessioncmd.ChildSend, error)
	CleanupChildren(sessionID string, opts sessioncmd.CleanupOptions) (sessioncmd.ChildCleanup, error)
	SendAsHuman(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error)
	SendAttested(sessionID, targetID, message, subject string, interrupt bool, question string) (sessioncmd.SendResult, error)
	Read(sessionID, targetID, since string) (sessioncmd.SessionScreen, error)
	AdoptSession(sessionID, targetID string) (sessioncmd.Session, error)
	ReleaseSession(sessionID, targetID string) (sessioncmd.Session, error)
	GroupSessions(sessionID string, targetIDs []string, group string) (sessioncmd.GroupResult, error)
	Answer(sessionID, targetID, reply string, relay bool) (sessioncmd.AnsweredQuestion, error)
	AnswerAll(sessionID, targetID string, answers []sessioncmd.QuestionAnswer, submit, relay bool) (sessioncmd.AnsweredQuestion, error)
	AnswerKeys(sessionID, targetID string, keys []string, relay bool) (sessioncmd.AnsweredQuestion, error)
	Dismiss(sessionID, targetID, message, subject string) (sessioncmd.DismissedDialog, error)
	Wait(ctx context.Context, sessionID string, opts sessioncmd.WaitOptions) (sessioncmd.WaitResult, error)
	MessageStatus(sessionID string, messageID int64) (sessioncmd.MessageState, error)
	Kill(sessionID, targetID string, via extension.KillSource) (sessioncmd.Session, error)
	Stop(sessionID string, opts sessioncmd.StopOptions) (sessioncmd.StopResult, error)
	Revive(sessionID, targetID string) (sessioncmd.Session, error)
	Migrate(sessionID, targetID string, opts sessioncmd.MigrateOptions) (sessioncmd.Session, error)
	Accounts(tool string) (sessioncmd.AccountList, error)
	Providers(tool string) (sessioncmd.ProviderList, error)
	SwitchAccount(sessionID, targetID, account string) (sessioncmd.Session, error)
	Archive(sessionID, targetID string, archived bool) (sessioncmd.Session, error)
	OperatorArchive(targetID string, archived bool) (sessioncmd.Session, error)
	Mute(sessionID, targetID string, muted bool) (sessioncmd.Session, error)
	Snooze(sessionID, targetID string, until time.Time) (sessioncmd.Session, error)
	SnoozeEnabled() bool
	ScheduleFollowUp(sessionID string, spec followup.Spec) (sessioncmd.FollowUpResult, error)
	FollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, bool, error)
	CancelFollowUp(sessionID, targetID string) (sessioncmd.FollowUpInfo, error)
	RunFollowUpNow(sessionID, targetID string) error
	Park(sessionID string, dryRun bool) (sessioncmd.ParkResult, error)
	Unpark(sessionID string) (sessioncmd.UnparkResult, error)
	Hibernate(sessionID, targetID string, dryRun bool) (sessioncmd.HibernateResult, error)
	HibernateIdle(after time.Duration, dryRun bool) (sessioncmd.HibernateResult, error)
	Groups(sessionID string) ([]sessioncmd.Group, error)
	CreateGroup(sessionID, path, directory string, pin bool) (sessioncmd.Group, error)
	PinGroup(sessionID, path string, pinned bool) (sessioncmd.Group, error)
	DeleteGroup(sessionID, path string) (sessioncmd.GroupRemoval, error)
}

func newSessions(configDir string) sessionCommands {
	return sessioncmd.NewSessions(configDir, sessioncmd.CLIVocabulary())
}

func sessionSection() section {
	return section{
		title: "Agent sessions",
		commands: []command{
			{name: "sessions", usage: usageSessions, about: "list every agent session with its id, CLI, group, directory and status; call it before delegating anything", run: bind(newSessions, runSessions)},
			{name: "spawn", usage: usageSpawn, about: "start another agent CLI on a task of its own, so independent work runs beside you instead of queued behind you", run: bind(newSessions, runSpawn)},
			{name: "send", usage: usageSend, about: "queue a message for another agent; it is typed in once that agent is at rest, so it never lands on an approval prompt", run: bind(newSessions, runSend)},
			{name: "read", usage: usageRead, about: "read what another agent is doing: its status, any question it is holding, its last words, and either its whole screen or only what it has added --since a previous read's cursor", run: bind(newSessions, runRead)},
			{name: "send-children", usage: usageSendChildren, about: "queue one message for every session you spawned, for a correction about the work rather than about one worker", run: bind(newSessions, runSendChildren)},
			{name: "place", usage: usagePlace, about: "file a session under this one when a spawn of yours landed with no parent, or --release one of your own children back to the top level", run: bind(newSessions, runPlace)},
			{name: "group", usage: usageGroup, about: "refile top-level sessions, this one included, under another existing group on the board, children and all; parent, directory and process stay, and --group \"\" is the root", run: bind(newSessions, runGroup)},
			{name: "answer", usage: usageAnswer, about: "answer a question one of the sessions you spawned has stopped on, a question at a time; send queues a message and a session on a dialog never reads it", run: bind(newSessions, runAnswer)},
			{name: "dismiss", usage: usageDismiss, about: "cancel the dialog any other session is holding with its CLI's cancel key, answering nothing, then optionally queue a message for it; refused on trust dialogs and screens it cannot read, and sends nothing when no dialog is showing", run: bind(newSessions, runDismiss)},
			{name: "wait", usage: usageWait, about: "park until a session stops working, instead of reading its screen in a loop; name several or pass --children to park on a whole fan-out and return on the first one to arrive; exits non-zero when none of them did", run: bind(newSessions, runWait)},
			{name: "message-status", usage: usageMessageStatus, about: "check whether a message you sent is queued, held, delivered, dropped or answered", run: bind(newSessions, runMessageStatus)},
			{name: "kill", usage: usageKill, about: "stop another agent's process, ending whatever it is doing; its row keeps the last screen", run: bind(newSessions, runKill)},
			{name: "stop", usage: usageStop, about: "end this managed session intentionally, preserving its history and excluding it from crash restoration", run: bind(newSessions, runStop)},
			{name: "revive", usage: usageRevive, about: "bring a dead session back on its old row, resuming the conversation it held", run: bind(newSessions, runRevive)},
			{name: "migrate", usage: usageMigrate, about: "move a session's conversation to another agent CLI: a new session there reads the source's transcript and carries on; the source stays until you archive it", run: bind(newSessions, runMigrate)},
			{name: "move", usage: usageMove, about: "move a Claude Code session to another machine: the same conversation resumes on a [hosts] worker, or here with --host local, and the source ends once it runs there", run: configCommand(runMove)},
			{name: "accounts", usage: usageAccounts, about: "list the named accounts each CLI can run on, for spawn --account and switch-account, instead of guessing a name", run: bind(newSessions, runAccounts)},
			{name: "providers", usage: usageProviders, about: "list the provider profiles each CLI can be pointed at, for spawn --provider, and the one it runs on by default", run: bind(newSessions, runProviders)},
			{name: "switch-account", usage: usageSwitchAccount, about: "move another session onto a named account, or back to its CLI's own login with no --account, when its account is spent or nearly so; restarts it, so use it on a session at rest, never your own", run: bind(newSessions, runSwitchAccount)},
			{name: "archive", usage: usageArchive, about: "file a finished session out of the active list, ending it if it is still running, or restore it with --restore; a row left archived is deleted for good after 7 days", run: bind(newSessions, runArchive)},
			{name: "mute", usage: usageMute, about: "keep a session out of triage until it is unmuted: the row stays on the list and reads muted, and --off puts it back", run: bind(newSessions, runMute)},
			{name: "cleanup-children", usage: usageCleanup, about: "archive the sessions you spawned that are done, each with whatever it spawned: finished, idle and dead by default, --status to choose, --all for every one; a finished child you have read is archived on its own after a grace period anyway", run: bind(newSessions, runCleanupChildren)},
			{name: "park", usage: usagePark, about: "stop every live agent session the manager started and record the set, so the machine can reboot; --dry-run only prints the plan; runs from any shell", run: bind(newSessions, runPark)},
			{name: "unpark", usage: usageUnpark, about: "bring back every session park stopped, each on the conversation it held: work in flight first, only the ones interrupted told to continue, paced one at a time; runs from any shell", run: bind(newSessions, runUnpark)},
			{name: "follow-up", usage: usageFollowUp, about: "experimental (Scheduled follow-ups): when only an external wait is left, schedule a wake-up for a time or a condition (a CI run or PR's checks finishing, a PR merging or closing, another session finishing) and end your turn; the board hibernates you and wakes you on this conversation with your note", run: bind(newSessions, runFollowUp)},
			{name: "hibernate", usage: usageHibernate, about: "stop an idle agent to give its memory back while keeping its row, mail and claims; the next message for it, from anyone, wakes it on its conversation; --self waits for the calling session to finish its turn; --idle <duration> hibernates sessions at rest that long", run: bind(newSessions, runHibernate)},
			{name: "groups", usage: usageGroups, about: "list the groups sessions and terminals are filed under", run: bind(newSessions, runGroups)},
			{name: "create-group", usage: usageCreateGroup, about: "create a group so a fleet you spawn stays together in the user's list", run: bind(newSessions, runCreateGroup)},
			{name: "pin-group", usage: usagePinGroup, about: "make a group's directory where every session spawned into it starts, so that repository's settings and MCP servers load; --off unpins it", run: bind(newSessions, runPinGroup)},
			{name: "delete-group", usage: usageDeleteGroup, about: "remove a group whose work is done; sessions still in it move to the root rather than stopping", run: bind(newSessions, runDeleteGroup)},
		},
	}
}

func runSessions(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageSessions)
	var states stringList
	self := set.Bool("self", false, "show only the calling session")
	parent := set.String("parent", "", `keep only the sessions one spawned; "`+sessioncmd.SelfParent+`" is this session's own children`)
	set.Var(&states, "status", "state to keep, repeatable or comma separated: starting, working, waiting, delegating, background, finished, idle, errored or dead")
	includeArchived := set.Bool("include-archived", false, "also list rows archived out of the active list, which on an old board are most of them")
	limit := set.Int("limit", sessioncmd.DefaultSessionLimit, fmt.Sprintf("how many rows to print, at most %d; the last line says what was left out", sessioncmd.MaxSessionLimit))
	conversationIDs := set.Bool("conversation-ids", false, "include native conversation ids for live rows in JSON output")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	if *conversationIDs && !*asJSON {
		return errors.New("--conversation-ids requires --json")
	}
	if *conversationIDs && os.Getenv(agentEnv) != "" {
		return errors.New("--conversation-ids is available from the operator's shell")
	}
	opts := sessioncmd.ListOptions{
		Parent:          *parent,
		Status:          states,
		IncludeArchived: *includeArchived,
		Limit:           *limit,
	}
	if *self {
		if sessionID == "" {
			return errors.New("--self requires a calling session")
		}
		opts.ID = sessionID
	}
	var list sessioncmd.SessionList
	var err error
	if *conversationIDs && sessionID == "" {
		list, err = sessions.BoardList(opts)
	} else {
		list, err = sessions.List(sessionID, opts)
	}
	if err != nil {
		return err
	}
	if *conversationIDs {
		ids := make(map[string]string)
		for _, row := range list.Sessions {
			if row.Running && !row.Archived && row.AgentSessionID != "" {
				ids[row.ID] = row.AgentSessionID
			}
		}
		return cmdline.Emit(out, true, struct {
			sessioncmd.SessionList
			ConversationIDs map[string]string `json:"conversation_ids"`
		}{SessionList: list, ConversationIDs: ids}, "")
	}
	return cmdline.Emit(out, *asJSON, list, sessioncmd.FormatSessionList(list))
}

func runSpawn(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageSpawn)
	name := set.String("name", "", "kebab-case name naming the work it will do; the new agent names itself when this is empty")
	prompt := set.String("prompt", "", "first task to hand it, written as a full instruction, since it cannot see your conversation")
	tool := set.String("tool", "", "agent CLI to run; defaults to the CLI this session runs, and is required when this session is a terminal")
	model := set.String("model", "", "model that CLI should run on, in its own names; omit, with -provider and -account, to run a child of this session's CLI on this session's model and provider, else the CLI's default")
	account := set.String("account", "", "named account it runs on, read from its secret at launch; omit for the board's launch-account setting")
	provider := set.String("provider", "", "provider profile it runs on instead of its CLI's own login, from gate-inbox providers; none for the own login; omit for the CLI's default")
	routeFrom := set.String("route-from", "", "run the source session's CLI on the build's routed provider or the source's saved route")
	priority := set.String("priority", "", "initial triage tier of the new session")
	trackUsageAs := set.String("track-usage-as", "", trackusage.Help)
	group := set.String("group", "", "existing group path for a detached (--nest=false) session; a nested one is always in yours")
	directory := set.String("directory", "", "existing directory it works in; defaults to yours, or to the group's inherited path")
	directoryReason := set.String("directory-reason", "", "why it must start in --directory although its group pins another; leave empty to start where the group pins")
	nest := set.Bool("nest", true, "file it under this session, where its questions and rests reach you; --nest=false detaches it: the user's, not yours, and nothing about it is relayed to you. "+
		"From your own shell, outside any session, --nest=false is required and launches it as your own top-level session")
	skipPermissions := set.Bool("skip-permissions", false, "launch it with its CLI's permission prompts off; omit to follow the setting for this session's children, and refused unless the user allowed it there")
	keep := set.Bool("keep", false, "keep it on the list after it finishes, where Gate Inbox would otherwise archive it once you have read its finish and the grace period has passed")
	var taskIDs stringList
	set.Var(&taskIDs, "task", "existing pending task to assign to it, repeatable or comma separated; you must be its creator or assignee")
	var newTasks argList
	set.Var(&newTasks, "new-task", "title of a new task to create and assign to it; repeat for several")
	tasksJSON := set.String("tasks-json", "", `tasks to assign to it as JSON, the create_session tasks shape: [{"id": "..."}, {"title": "...", "body": "...", "depends_on": ["..."]}]`)
	var cliArgs argList
	set.Var(&cliArgs, "arg", "one more argument for the CLI's command line, such as --chrome; repeat for several; only from your own shell or a terminal")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	opts := sessioncmd.CreateSessionOptions{
		Args:            cliArgs,
		Tool:            *tool,
		Name:            *name,
		Directory:       *directory,
		DirectoryReason: *directoryReason,
		Prompt:          *prompt,
		Model:           *model,
		Account:         *account,
		Provider:        *provider,
		RouteFrom:       *routeFrom,
		Priority:        *priority,
		Keep:            *keep,
	}
	for _, id := range taskIDs {
		opts.Tasks = append(opts.Tasks, sessioncmd.SpawnTask{ID: id})
	}
	for _, title := range newTasks {
		opts.Tasks = append(opts.Tasks, sessioncmd.SpawnTask{Title: title})
	}
	if strings.TrimSpace(*tasksJSON) != "" {
		var described []sessioncmd.SpawnTask
		if err := json.Unmarshal([]byte(*tasksJSON), &described); err != nil {
			return fmt.Errorf("--tasks-json is not a JSON list of tasks: %w", err)
		}
		opts.Tasks = append(opts.Tasks, described...)
	}
	// An omitted group inherits this session's and an omitted nest the
	// engine's own, so only a flag the caller actually typed is passed on.
	set.Visit(func(given *flag.Flag) {
		switch given.Name {
		case "group":
			opts.Group = group
		case "nest":
			opts.Nest = nest
		case "skip-permissions":
			opts.SkipPermissions = skipPermissions
		case "track-usage-as":
			// Typed, even empty: --track-usage-as= drops a workload
			// this session would otherwise pass on.
			opts.TrackUsageAs = trackUsageAs
		}
	})
	if sessionID == "" {
		// From outside any session the spawn is the operator's own, which
		// only a detached one can be: there is no session to nest it under.
		if opts.Nest == nil || *opts.Nest {
			return errors.New("not inside a Gate Inbox session, so there is nothing to nest under; pass --nest=false to launch it as your own session")
		}
		if os.Getenv(agentEnv) != "" {
			return fmt.Errorf("a spawn from outside any session is the operator's own, which is not an agent's to claim: "+
				"run it from your own shell (%s is set here)", agentEnv)
		}
		if opts.Directory == "" {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			opts.Directory = cwd
		}
	}
	created, err := sessions.Create(sessionID, opts)
	if err != nil {
		return err
	}
	if created.TrackUsageAs != "" {
		fmt.Fprintln(os.Stderr, trackusage.LaunchLine(created.TrackUsageAs))
	}
	return cmdline.Emit(out, *asJSON, sessioncmd.SpawnResult{Session: created, Warning: created.AccountNote}, "created "+sessioncmd.FormatSession(created))
}

// argList collects a repeated flag whole, where stringList splits on commas:
// a CLI argument may hold one.
type argList []string

func (list *argList) String() string { return strings.Join(*list, " ") }

func (list *argList) Set(value string) error {
	*list = append(*list, value)
	return nil
}

// agentEnv is set by Claude Code inside the shell it runs tool calls in, and
// not by a person's own shell. It is the only signal available that tells an
// agent's call apart from a person's, and a soft one on purpose: it stops an
// agent claiming the operator's voice in the ordinary course of its work, not
// one set on defeating it.
const agentEnv = "CLAUDECODE"

func runSend(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageSend)
	subject := set.String("subject", "",
		"label for what this message is about; your next message to the same session under the same label replaces this one while it is still unread")
	interrupt := set.Bool("interrupt", false,
		"stop the session's running turn first so this is its next turn; refused for a CLI with no interrupt_keys, and never sent over a dialog")
	asHuman := set.Bool("as-human", false,
		"deliver as your own words rather than fenced as a message from another agent; for a person at a terminal, and refused from an agent's shell")
	relayQuestion := set.String("relay_question", "",
		"relay your user's approval to a child you spawned: the question you put to your user, word for word; Gate Inbox attaches an attestation of their answer from your own transcript")
	inReplyTo := set.Int64("in_reply_to_message_id", 0, "link this reply to a delivered message from the recipient")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 2, 2)
	if err != nil {
		return err
	}
	linkReply := false
	set.Visit(func(given *flag.Flag) {
		if given.Name == "in_reply_to_message_id" {
			linkReply = true
		}
	})
	send := sessions.Send
	switch {
	case linkReply:
		if *asHuman || *relayQuestion != "" {
			return errors.New("--in_reply_to_message_id cannot be combined with --as-human or --relay_question")
		}
		send = func(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error) {
			return sessions.SendReply(sessionID, targetID, message, subject, interrupt, *inReplyTo)
		}
	case *relayQuestion != "":
		if *asHuman {
			return errors.New("--relay_question relays your user's answer to your child; it cannot be sent --as-human")
		}
		send = func(sessionID, targetID, message, subject string, interrupt bool) (sessioncmd.SendResult, error) {
			return sessions.SendAttested(sessionID, targetID, message, subject, interrupt, *relayQuestion)
		}
	case *asHuman:
		if os.Getenv(agentEnv) != "" {
			return fmt.Errorf("--as-human delivers a message as the operator's own words, which is not an agent's to claim: "+
				"send it without the flag, or run it from your own shell (%s is set here)", agentEnv)
		}
		send = sessions.SendAsHuman
	}
	result, err := send(sessionID, operands[0], operands[1], *subject, *interrupt)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, result, sessioncmd.FormatSendResult(result, operands[0]))
}

func runSendChildren(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageSendChildren)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	sent, err := sessions.SendChildren(sessionID, operands[0])
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, sent, sessioncmd.FormatChildSend(sent))
}

func runPlace(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usagePlace)
	release := set.Bool("release", false, "take one of this session's own children, or a child of a parent that is gone, back out to the top level")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	place := sessions.AdoptSession
	if *release {
		place = sessions.ReleaseSession
	}
	placed, err := place(sessionID, operands[0])
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, placed, sessioncmd.FormatPlacement(placed))
}

// errGroupRefused is the exit of a group call that refused any session it
// was given, after the line for each one is printed.
var errGroupRefused = errors.New("not every session was moved")

func runGroup(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageGroup)
	group := set.String("group", "", `existing group path from groups; "" for the root group`)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, cmdline.AnyNumber)
	if err != nil {
		return err
	}
	// An omitted --group would read as the root and empty a heading by
	// accident, so the root has to be asked for by name.
	given := false
	set.Visit(func(flag *flag.Flag) { given = given || flag.Name == "group" })
	if !given {
		return fmt.Errorf(`--group is required; pass --group "" for the root group; usage: %s %s`, program, usageGroup)
	}
	grouped, err := sessions.GroupSessions(sessionID, operands, *group)
	if err != nil {
		return err
	}
	if err := cmdline.Emit(out, *asJSON, grouped, sessioncmd.FormatGroupResult(grouped)); err != nil {
		return err
	}
	if grouped.Failed > 0 {
		return fmt.Errorf("%w: %d of %d refused", errGroupRefused, grouped.Failed, len(grouped.Sessions))
	}
	return nil
}

// runAnswer takes every shape answer_session does -- one answer, several
// (answers_json, which also carries a multi-select's ticks) or keys -- so a
// stale MCP server can hand any of them to current code; see
// mcpserver.answerSession. Errors from the engine exit with
// AnswerRefusedExitCode, which that server passes on rather than retrying.
func runAnswer(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageAnswer)
	relay := set.Bool("relay", false, "the answer is your user's own, given to the same question word for word in your own dialog; required for a question headed Approval")
	answersJSON := set.String("answers-json", "", `several questions of one dialog as a JSON array of {"question","answer"} or {"question","ticks":[...]}, as answer_session's answers take`)
	submit := set.Bool("submit", true, "with --answers-json: false stops before submitting the dialog")
	keysJSON := set.String("keys-json", "", `keys for a screen with no readable choices, as a JSON array such as ["Down","Enter"]; --relay only`)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 2)
	if err != nil {
		return err
	}
	given := 0
	for _, set := range []bool{len(operands) == 2, *answersJSON != "", *keysJSON != ""} {
		if set {
			given++
		}
	}
	if given != 1 {
		return errors.New("give one of an answer, --answers-json or --keys-json; usage: " + program + " " + usageAnswer)
	}
	var answered sessioncmd.AnsweredQuestion
	switch {
	case *answersJSON != "":
		var answers []sessioncmd.QuestionAnswer
		if err := json.Unmarshal([]byte(*answersJSON), &answers); err != nil {
			return fmt.Errorf("reading --answers-json: %w", err)
		}
		if len(answers) == 0 {
			return errors.New("--answers-json holds no answers")
		}
		answered, err = sessions.AnswerAll(sessionID, operands[0], answers, *submit, *relay)
	case *keysJSON != "":
		var keys []string
		if err := json.Unmarshal([]byte(*keysJSON), &keys); err != nil {
			return fmt.Errorf("reading --keys-json: %w", err)
		}
		if len(keys) == 0 {
			return errors.New("--keys-json holds no keys")
		}
		answered, err = sessions.AnswerKeys(sessionID, operands[0], keys, *relay)
	default:
		answered, err = sessions.Answer(sessionID, operands[0], operands[1], *relay)
	}
	if err != nil {
		return &sessioncmd.AnswerRefused{Err: err}
	}
	return cmdline.Emit(out, *asJSON, answered, sessioncmd.FormatAnswer(answered))
}

func runDismiss(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageDismiss)
	subject := set.String("subject", "", "label for the message, as on send")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 2)
	if err != nil {
		return err
	}
	message := ""
	if len(operands) == 2 {
		message = operands[1]
	}
	dismissed, err := sessions.Dismiss(sessionID, operands[0], message, *subject)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, dismissed, sessioncmd.FormatDismissal(dismissed))
}

func runRead(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageRead)
	since := set.String("since", "", "cursor from a previous read of this session; returns only what it has added since, instead of the whole pane")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	screen, err := sessions.Read(sessionID, operands[0], *since)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, screen, sessioncmd.FormatSessionScreen(screen))
}

// runWait exits non-zero when no waited-on session reached an awaited state,
// so `gate-inbox wait <id> && next-step` reads the outcome the way a shell
// caller expects. The result still goes out first, JSON included.
func runWait(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageWait)
	var until stringList
	set.Var(&until, "until", "states that end the wait, repeatable or comma separated; with --message-id, use one of admitted, delivered or replied (default)")
	children := set.Bool("children", false, "park on every session you spawned instead of naming ids; the first to arrive ends the wait and the result carries the whole set")
	messageID := set.Int64("message-id", 0, "wait on one receipt id from your own send")
	timeout := set.Duration("timeout", 0, "how long to wait before giving up, default "+sessioncmd.DefaultWaitTimeout.String()+", maximum "+sessioncmd.MaxWaitTimeout.String())
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 0, anyNumber)
	if err != nil {
		return err
	}
	opts := sessioncmd.WaitOptions{
		SessionIDs: operands,
		Children:   *children,
		Until:      until,
		Timeout:    *timeout,
	}
	set.Visit(func(given *flag.Flag) {
		if given.Name == "message-id" {
			opts.MessageID = messageID
		}
	})
	if len(operands) == 0 && !opts.Children && opts.MessageID == nil {
		return usageError(set.Name())
	}
	result, err := sessions.Wait(context.Background(), sessionID, opts)
	if err != nil {
		return err
	}
	human := sessioncmd.FormatWaitResult(result)
	if !result.Reached {
		if *asJSON {
			if err := cmdline.WriteJSON(out, result); err != nil {
				return err
			}
		}
		return errors.New(human)
	}
	return cmdline.Emit(out, *asJSON, result, human)
}

func runMessageStatus(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageMessageStatus)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	messageID, err := strconv.ParseInt(operands[0], 10, 64)
	if err != nil {
		return fmt.Errorf("message id %q is not a number; gate-inbox send prints the id it queued", operands[0])
	}
	state, err := sessions.MessageStatus(sessionID, messageID)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, state, sessioncmd.FormatMessageState(state))
}

func runKill(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageKill)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	killed, err := sessions.Kill(sessionID, operands[0], extension.KillByCLI)
	// Kill leaves its SIGKILL pass running; this process must outlive it.
	tmux.AwaitReaps()
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, killed, sessioncmd.FormatKilled(killed))
}

func runRevive(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageRevive)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	revived, err := sessions.Revive(sessionID, operands[0])
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, revived, "revived "+sessioncmd.FormatSession(revived))
}

func runMigrate(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageMigrate)
	tool := set.String("tool", "", "agent CLI the conversation moves to")
	name := set.String("name", "", "name for the new session; defaults to the source's name with the tool appended")
	skipPermissions := set.Bool("skip-permissions", false, "run the moved session with its permission prompts off; omit to keep the source's setting")
	childrenSkip := set.Bool("children-skip-permissions", false, "let the sessions it spawns skip their permission prompts by default; omit to keep the source's setting")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	opts := sessioncmd.MigrateOptions{Tool: *tool, Name: *name}
	// Only a flag the caller typed replaces the source's setting.
	set.Visit(func(given *flag.Flag) {
		switch given.Name {
		case "skip-permissions":
			opts.SkipPermissions = skipPermissions
		case "children-skip-permissions":
			opts.ChildrenSkipPermissions = childrenSkip
		}
	})
	migrated, err := sessions.Migrate(sessionID, operands[0], opts)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, migrated, "migrated "+operands[0]+" to "+sessioncmd.FormatSession(migrated))
}

func runMove(out io.Writer, args []string, sessionID, configDir string) error {
	set := cmdline.NewFlagSet(usageMove)
	host := set.String("host", "", "where the session goes: local for this machine, or a [hosts] name")
	from := set.String("from", "", "the [hosts] name a session coming to this machine runs on; omit to ask every host")
	dir := set.String("dir", "", "directory to run it in there; omit to map its directory through the host's repo")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return err
	}
	result, err := hostmove.Run(cfg, configDir, sessioncmd.NewSessions(configDir, sessioncmd.CLIVocabulary()), hostmove.Request{
		Caller: sessionID, Session: operands[0], Host: *host, From: *from, Directory: *dir,
	})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("moved %s from %s to %s: %s", operands[0], result.From, result.To, sessioncmd.FormatSession(result.Moved))
	if result.Moved.AccountNote != "" {
		text += "\n" + result.Moved.AccountNote
	}
	return cmdline.Emit(out, *asJSON, result, text)
}

func runAccounts(out io.Writer, sessions sessionCommands, args []string, _ string) error {
	set := cmdline.NewFlagSet(usageAccounts)
	tool := set.String("tool", "", "list one CLI's accounts, saying why when it cannot run on one; omit for every CLI that can")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	list, err := sessions.Accounts(*tool)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, list, strings.TrimRight(sessioncmd.FormatAccounts(list), "\n"))
}

func runProviders(out io.Writer, sessions sessionCommands, args []string, _ string) error {
	set := cmdline.NewFlagSet(usageProviders)
	tool := set.String("tool", "", "list the providers one CLI can run on, saying why when it can run on none; omit for every CLI that can")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	list, err := sessions.Providers(*tool)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, list, strings.TrimRight(sessioncmd.FormatProviders(list), "\n"))
}

func runSwitchAccount(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageSwitchAccount)
	account := set.String("account", "", "named account to move it onto, from gate-inbox accounts; omit to move it back to its CLI's own login")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	switched, err := sessions.SwitchAccount(sessionID, operands[0], *account)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, switched, "switched "+sessioncmd.FormatSession(switched))
}

func runArchive(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageArchive)
	restore := set.Bool("restore", false, "put an archived session back on the active list")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	var updated sessioncmd.Session
	if sessionID == "" {
		// From outside any session an archive is the operator's own, the
		// board's archive key run from their shell, so a script or scheduler
		// of theirs can file a session away by id. An agent outside the board
		// cannot claim it; spawn --nest=false draws the same line.
		if os.Getenv(agentEnv) != "" {
			return fmt.Errorf("an archive from outside any session is the operator's own, which is not an agent's to claim: "+
				"run it from your own shell (%s is set here)", agentEnv)
		}
		updated, err = sessions.OperatorArchive(operands[0], !*restore)
	} else {
		updated, err = sessions.Archive(sessionID, operands[0], !*restore)
	}
	// Archiving a running session kills it, and the kill leaves its SIGKILL
	// pass running; this process must outlive it, as kill's does.
	tmux.AwaitReaps()
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, updated, sessioncmd.FormatArchiveState(updated))
}

// runMute keeps a session out of triage, or puts it back with --off. It is a
// board command like archive: it reaches the row directly, so it works with
// no manager running, and the manager's next poll shows the change. A snooze
// is the exception to the first half of that: the manager's poll is what
// lifts one, so it holds until a board is running to end it.
//
// The snooze flags are the Timed snooze experiment: with it off they are
// not defined, so the usage does not offer them and passing one is the
// unknown-flag error any other would be. With it on, the session id may be
// left out: the calling session snoozes itself, with --for or --until, up to
// 24h, and only over a snooze of its own (see sessioncmd.Sessions.Snooze).
func runMute(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	usage, snooze := usageMute, sessions.SnoozeEnabled()
	if snooze {
		usage = usageMuteSnooze
	}
	set := cmdline.NewFlagSet(usage)
	off := set.Bool("off", false, "unmute the session, putting it back in triage")
	var length, until string
	if snooze {
		set.StringVar(&length, "for", "", "snooze: mute for this long, such as 90m, 4h or 2d, then put it back in triage; it comes back sooner if it stops on a dialog or errors")
		set.StringVar(&until, "until", "", "snooze: mute until this time, written 15:04, 2006-01-02, 2006-01-02 15:04 or RFC3339")
	}
	asJSON := cmdline.JSONFlag(set)
	least := 1
	if snooze {
		least = 0
	}
	operands, err := parseCommand(out, set, args, least, 1)
	if err != nil {
		return err
	}
	target := ""
	if len(operands) == 1 {
		target = operands[0]
	}
	end, err := sessioncmd.ParseSnoozeEnd(length, until, time.Now())
	if err != nil {
		return fmt.Errorf("usage: %s %s: %w", program, usage, err)
	}
	var muted sessioncmd.Session
	switch {
	case end.IsZero():
		muted, err = sessions.Mute(sessionID, target, !*off)
	case *off:
		return fmt.Errorf("usage: %s %s: --off unmutes, so it takes no --for or --until", program, usage)
	default:
		muted, err = sessions.Snooze(sessionID, target, end)
	}
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, muted, sessioncmd.FormatMuteState(muted))
}

func runCleanupChildren(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageCleanup)
	var states stringList
	set.Var(&states, "status", "state of the children to archive, repeatable or comma separated; defaults to finished, idle and dead")
	all := set.Bool("all", false, "archive every child whatever its state, including ones spawned with --keep")
	dryRun := set.Bool("dry-run", false, "print what would be archived without archiving anything")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	cleaned, err := sessions.CleanupChildren(sessionID, sessioncmd.CleanupOptions{
		Statuses: states,
		All:      *all,
		DryRun:   *dryRun,
	})
	tmux.AwaitReaps()
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, cleaned, sessioncmd.FormatChildCleanup(cleaned))
}

func runPark(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usagePark)
	dryRun := set.Bool("dry-run", false, "print what park would stop and leave, without stopping anything or recording the set")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	result, err := sessions.Park(sessionID, *dryRun)
	tmux.AwaitReaps()
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, result, sessioncmd.FormatParkResult(result))
}

// runHibernate stops one named session, or with --idle every session that
// has rested that long, keeping each row to wake on its next message.
func runFollowUp(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageFollowUp)
	var req sessioncmd.FollowUpRequest
	set.StringVar(&req.Note, "note", "", "what to check and do when it fires; it comes back word for word")
	set.StringVar(&req.In, "in", "", "fire, or start checking, after this long, such as 20m, 2h or 1d")
	set.StringVar(&req.At, "at", "", "fire, or start checking, at this time: 15:04, 2006-01-02 15:04 or RFC3339")
	set.StringVar(&req.Kind, "on", "", "a condition to wait for instead of a time: run, pr_checks, pr_closed or session, followed by its target")
	set.StringVar(&req.Deadline, "deadline", "", "when an unmet condition fires anyway, as a length after --in/--at or a time; default 24h")
	show := set.Bool("show", false, "show the pending follow-up, else the last one")
	cancel := set.Bool("cancel", false, "cancel the pending follow-up")
	now := set.Bool("now", false, "operator: fire the session's pending follow-up on the board's next pass")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 0, 1)
	if err != nil {
		return err
	}
	modes := 0
	for _, on := range []bool{*show, *cancel, *now} {
		if on {
			modes++
		}
	}
	if modes > 1 {
		return fmt.Errorf("usage: %s %s: give one of --show, --cancel and --now", program, usageFollowUp)
	}
	target := ""
	if modes == 1 && len(operands) == 1 {
		target = operands[0]
	}
	switch {
	case *show:
		info, ok, err := sessions.FollowUp(sessionID, target)
		if err != nil {
			return err
		}
		if !ok {
			return cmdline.Emit(out, *asJSON, nil, "no follow-up")
		}
		return cmdline.Emit(out, *asJSON, info, sessioncmd.FormatFollowUp(info))
	case *cancel:
		info, err := sessions.CancelFollowUp(sessionID, target)
		if err != nil {
			return err
		}
		return cmdline.Emit(out, *asJSON, info, sessioncmd.FormatFollowUp(info))
	case *now:
		if err := sessions.RunFollowUpNow(sessionID, target); err != nil {
			return err
		}
		return cmdline.Emit(out, *asJSON, map[string]string{"session_id": target}, "the follow-up fires on the board's next pass")
	}
	if req.Kind != "" {
		if len(operands) != 1 {
			return fmt.Errorf("usage: %s %s: --on %s needs its target", program, usageFollowUp, req.Kind)
		}
		req.Target = operands[0]
	} else if len(operands) != 0 {
		return fmt.Errorf("usage: %s %s: a time follow-up takes no target", program, usageFollowUp)
	}
	spec, err := sessioncmd.ParseFollowUp(req, time.Now())
	if err != nil {
		return fmt.Errorf("usage: %s %s: %w", program, usageFollowUp, err)
	}
	result, err := sessions.ScheduleFollowUp(sessionID, spec)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, result, sessioncmd.FormatFollowUp(result.FollowUp)+"\n"+result.Sleep)
}

func runHibernate(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageHibernate)
	self := set.Bool("self", false, "hibernate the calling session once it returns to its prompt")
	idle := set.Duration("idle", 0, "hibernate every session idle or finished for at least this long, instead of one named session")
	dryRun := set.Bool("dry-run", false, "print what would be hibernated without stopping anything")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 0, 1)
	if err != nil {
		return err
	}
	if *self {
		if len(operands) != 0 || *idle != 0 {
			return errors.New("--self cannot be combined with a session ID or --idle")
		}
		result, err := sessions.Stop(sessionID, sessioncmd.StopOptions{DryRun: *dryRun, Hibernate: true})
		if err != nil {
			return err
		}
		return emitStop(out, *asJSON, result, "hibernate")
	}
	var result sessioncmd.HibernateResult
	switch {
	case len(operands) == 1 && *idle == 0:
		result, err = sessions.Hibernate(sessionID, operands[0], *dryRun)
	case len(operands) == 0 && *idle > 0:
		result, err = sessions.HibernateIdle(*idle, *dryRun)
	default:
		return fmt.Errorf("usage: gate-inbox %s: choose a session ID, --self or --idle", usageHibernate)
	}
	tmux.AwaitReaps()
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, result, sessioncmd.FormatHibernateResult(result))
}

func runUnpark(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageUnpark)
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	result, err := sessions.Unpark(sessionID)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, result, sessioncmd.FormatUnparkResult(result))
}

func runGroups(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageGroups)
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	listed, err := sessions.Groups(sessionID)
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, listed, sessioncmd.FormatGroupList(listed))
}

func runCreateGroup(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageCreateGroup)
	directory := set.String("directory", "", "default working directory sessions created in this group inherit")
	pin := set.Bool("pin", false, "start every session spawned into the group in --directory, whatever directory it asks for")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	created, err := sessions.CreateGroup(sessionID, operands[0], *directory, *pin)
	if err != nil {
		return err
	}
	text := "created group " + created.Path
	if created.Pinned {
		text += ", pinned to " + created.Directory
	}
	return cmdline.Emit(out, *asJSON, created, text)
}

func runPinGroup(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usagePinGroup)
	off := set.Bool("off", false, "unpin the group, so a session spawned into it starts in the directory it asks for")
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	group, err := sessions.PinGroup(sessionID, operands[0], !*off)
	if err != nil {
		return err
	}
	text := "unpinned group " + group.Path
	if group.Pinned {
		text = "pinned group " + group.Path + " to " + group.Directory
	}
	return cmdline.Emit(out, *asJSON, group, text)
}

func runDeleteGroup(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageDeleteGroup)
	asJSON := cmdline.JSONFlag(set)
	operands, err := parseCommand(out, set, args, 1, 1)
	if err != nil {
		return err
	}
	removal, err := sessions.DeleteGroup(sessionID, operands[0])
	if err != nil {
		return err
	}
	return cmdline.Emit(out, *asJSON, removal, sessioncmd.FormatGroupRemoval(removal))
}
