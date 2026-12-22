package extension

import (
	"context"
	"log/slog"
	"time"
)

// Host is what the board lends an extension to act with: where it keeps its
// files and the sessions it runs. It is a set of narrow services over
// values, never the board's model, store or tmux driver, so an extension
// cannot hold a handle the host later needs to change the shape of.
//
// A Host acts as one session -- the one SessionContext names -- with that
// session's permissions: a session cannot kill or archive itself through it
// any more than through its own tools.
//
// A CLI command typed in an operator's shell, which is no session, gets a
// Host acting as nobody: Caller is empty, Get and List read with the
// operator's reach, as Board does, and everything else is refused, since
// a spawn needs a parent and a message a sender.
type Host interface {
	// ConfigDir is the operator's config directory, the one config.toml is
	// read from.
	ConfigDir() string
	// Caller is the ID of the session the Host acts as, or empty for an
	// operator's shell.
	Caller() string
	// Sessions reads and acts on the board's agent sessions.
	Sessions() SessionService
	// Tools are the CLIs the config declares, sorted by name, read afresh
	// on each call.
	Tools(ctx context.Context) ([]ToolInfo, error)
	// PlanReplace is BoardHost.PlanReplace for code that runs outside the
	// board, such as a CLI command: what the board would launch if this
	// extension replaced session id, with nothing done. It is the board's
	// plan rather than the caller's, so it is answered from any shell.
	PlanReplace(ctx context.Context, id string, req LaunchRequest) (LaunchPlan, error)
	// Logger writes into the board's own log, each line tagged with the
	// extension's id and scrubbed of credentials like the board's lines.
	// It writes nowhere where the process keeps no log.
	Logger() *slog.Logger
	// Tracer opens spans in the board's trace, scoped to the extension.
	// Its spans go nowhere where the process is not tracing.
	Tracer() Tracer
}

// SessionService is the board's agent sessions, as the calling session's
// tools see them. Every value it returns is a copy: changing one changes
// nothing on the board, and a later read is the only way to see a later
// state.
type SessionService interface {
	// Get is one session, without reading its pane.
	Get(ctx context.Context, id string) (SessionInfo, error)
	// List is the sessions filter keeps, in the order the board lists
	// them.
	List(ctx context.Context, filter SessionFilter) (SessionList, error)
	// Spawn launches a new agent session, filed under the calling session
	// unless the request says otherwise.
	Spawn(ctx context.Context, req SpawnRequest) (SessionInfo, error)
	// Send queues text for a session, delivered the way send_session
	// delivers it: at the session's next prompt, not into a busy turn.
	Send(ctx context.Context, id, text string) error
	// Kill ends a session's pane and leaves its row dead. It ends a
	// terminal the same way when it is nested under an agent session the
	// caller could kill, or under the caller itself, so whoever ends a
	// session's work can end the shells it opened. A terminal nested under
	// no session, or under one that is gone, is refused.
	Kill(ctx context.Context, id string) error
	// Archive ends a session if it is running and files it out of the
	// active list.
	Archive(ctx context.Context, id string) error
	// Read is what a session is showing. With since empty it is the whole
	// visible pane; with a cursor from an earlier Read it is only the
	// conversation added after it, where the session's transcript can be
	// read.
	Read(ctx context.Context, id, since string) (Screen, error)
	// Transcript is where a session's conversation can be read, as
	// Board.Transcript finds it; the calling session reaches every agent
	// session's, as its migrate tool does.
	Transcript(ctx context.Context, id string) (Transcript, error)
	// Handover writes the filtered copy of a session's transcript, as
	// Board.Handover does.
	Handover(ctx context.Context, id string, opts HandoverOptions) (Handover, error)
}

// SessionInfo is one agent session as it stood when it was read.
type SessionInfo struct {
	ID    string
	Name  string
	Tool  string
	Model string
	// Group is the group path holding the session; empty is the root.
	Group string
	// Directory is the session's current working directory, or its launch
	// directory when it is not running.
	Directory string
	// Status is the board's status: starting, working, waiting, delegating,
	// background, finished, idle, errored or dead.
	Status   string
	Running  bool
	Archived bool
	// Muted is true while the operator keeps the session out of their
	// triage queue: muted until they unmute it, or snoozed until the snooze
	// lifts.
	Muted bool
	// ParentID is the session this one is drawn under; SpawnedBy is the one
	// that spawned it and answers its questions. They differ for a spawn
	// made by a session that is itself a child.
	ParentID  string
	SpawnedBy string
	// Role is "<extension id>/<role>" for a session an extension launched
	// with a role through BoardHost.Launch, and empty for every other.
	Role string
	// AgentSessionID is the agent CLI's own id for the conversation the
	// session runs (a Claude Code session UUID, a Codex rollout id). It is
	// empty until the board has captured it, and changes when the session
	// starts a new conversation on the same row, so it is the key for state
	// kept about one conversation rather than one row.
	AgentSessionID string
	// Terminal marks a shell rather than an agent, which only a List with
	// IncludeTerminals returns. Kill takes one; every other call that
	// names a session refuses it.
	Terminal bool
	// CreatedAt is when the board first recorded the session. A restart, a
	// revive or a move to another tool keeps it.
	CreatedAt time.Time
	// LaunchedAt is when the agent process now in the pane started: the
	// last restart, revive or account switch, or CreatedAt for a session
	// that never relaunched. A CLI reads its account's token at launch, so
	// whatever its transcript holds from before this time came from an
	// earlier process, which may have run on another account. It is the
	// time on the board's record when the session was read: the session a
	// call returns after relaunching it may still carry the launch before.
	LaunchedAt time.Time
	// ArchivedAt is when the session was last archived. It is zero for a
	// session that is not archived, and for one archived by a board too old
	// to have recorded when.
	ArchivedAt time.Time
	// ReplacedBy is the id of the session that took this one's seat through
	// a committed replacement, and empty for a session no replacement
	// retired. It is written with the swap itself, so it survives the
	// successor's row being deleted later: an extension recovering from a
	// crash can tell a committed swap from an aborted one by it alone.
	ReplacedBy string
	// Provider is the [providers.<name>] profile the session runs on, and
	// empty for one on an account or the CLI's own login.
	Provider string
	// FallbackFrom is the provider a ProviderKeeper took the session off on
	// a relaunch, and empty for every other session, including one the
	// operator put on its own login or an account on purpose. While it is
	// set, Relaunch asks that provider again and puts the session back on
	// it once the provider keeps it, so an extension that knows the
	// provider is back relaunches such sessions at rest.
	FallbackFrom string
}

// SessionFilter narrows List. The zero value is every unarchived session,
// up to the host's default limit.
type SessionFilter struct {
	// ParentID keeps only the sessions drawn under that one, in the order
	// they were created rather than the board's.
	ParentID string
	// Status keeps only sessions in these states; empty keeps every state.
	Status []string
	// IncludeArchived reads archived sessions too, which is slower.
	IncludeArchived bool
	// IncludeTerminals lists terminals beside the agent sessions, marked
	// Terminal, so whoever ends a session's work can end the shells it
	// opened too. ParentID and Status narrow them as they do agents.
	IncludeTerminals bool
	// Limit caps the rows returned; zero takes the host's default, and
	// the host refuses more than it will return in one page.
	Limit int
	// After is a list's Cursor: only the sessions after that page are
	// returned. A cursor holds a place in the order rather than a count,
	// so a session archived or started between two pages neither skips nor
	// repeats a row. It is opaque, and good only for a List with the same
	// filter.
	//
	// With ParentID set, the order is creation order, which nothing
	// changes, so paging reads every session exactly once. Without it the
	// order is the board's, which a reorder, a group move or a replacement
	// taking its predecessor's seat changes: a session moved across the
	// cursor between two pages is skipped or read twice.
	After string
}

// SessionList is what List found. Matched counts before After and Limit,
// so a caller can tell a short board from a truncated one.
type SessionList struct {
	Sessions []SessionInfo
	Matched  int
	// Truncated is whether matching sessions follow this page.
	Truncated bool
	// Cursor is passed as After to read the page after this one, and
	// empty when this page is the last.
	Cursor string
}

// SpawnRequest is a session to launch. Tool is required; everything else
// takes the board's defaults.
type SpawnRequest struct {
	Tool   string
	Name   string
	Prompt string
	// Directory is where it starts; empty inherits the group's directory.
	Directory string
	Model     string
	// Sibling files the new session beside the caller rather than under
	// it, which is the only way to place it in another Group.
	Sibling bool
	Group   string
}

// Screen is one Read of a session.
type Screen struct {
	Session SessionInfo
	// Output is the whole pane when Mode is "pane", and only what was added
	// after the since cursor when Mode is "delta".
	Output string
	Mode   string
	// Cursor is passed back as since to read only what comes after this
	// point. Empty when the session's conversation cannot be read.
	Cursor string
	// Question is the dialog the session is holding, if any, as prose.
	Question string
	// Result is the last thing the session said, bounded.
	Result string
}

// Approvals is implemented by the SessionService a session's own command
// line gets: it spends that session's user's approval of one action.
//
// A command an agent's shell is refused names an Approval question word for
// word, with ApproveOption among its options. The agent asks it in its own
// dialog (a child's parent passes its user's answer on verbatim), and the
// command then calls SpendApproval with the same question. It returns nil
// once, for an answer of ApproveOption given by the user within the last 30
// minutes; an error otherwise, saying why.
type Approvals interface {
	SpendApproval(ctx context.Context, question string) error
}

// RelayedAnswers is implemented by the SessionService a session's own command
// line gets: it spends that session's user's answer to an Approval question
// the session asked them word for word, so the session can pass the choice
// on into another session's Approval dialog as the user's own.
//
// SpendAnswer returns nil once, for an answer of exactly answer given by the
// user within the last 30 minutes -- not one Gate Inbox keyed for an agent --
// and an error otherwise, saying why.
type RelayedAnswers interface {
	SpendAnswer(ctx context.Context, question, answer string) error
}

// ApproveOption is the option label that approves an action.
const ApproveOption = "Approve"
