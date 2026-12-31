// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/gitroot"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/closecmd"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/git"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/piauto"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/relayask"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tracing"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

type Session struct {
	ID                      string `json:"id" jsonschema:"agent session id"`
	Name                    string `json:"name" jsonschema:"session name shown in Gate Inbox"`
	Tool                    string `json:"tool" jsonschema:"agent CLI the session runs"`
	Model                   string `json:"model,omitempty" jsonschema:"model that CLI runs on; empty is the CLI's own default"`
	Account                 string `json:"account,omitempty" jsonschema:"named subscription the session runs on; empty is the CLI's own login"`
	Provider                string `json:"provider,omitempty" jsonschema:"provider profile the session runs on, from list_providers; empty is the CLI's own login"`
	SkipPermissions         bool   `json:"skip_permissions,omitempty" jsonschema:"the session runs with its CLI's permission prompts off"`
	TrackUsageAs            string `json:"track_usage_as,omitempty" jsonschema:"workload its CLI Proxy usage is tracked under; empty is untracked"`
	ChildrenSkipPermissions bool   `json:"children_skip_permissions,omitempty" jsonschema:"sessions it spawns run with their permission prompts off unless the spawn says otherwise"`
	Group                   string `json:"group,omitempty" jsonschema:"group path holding the session; empty is the root"`
	Directory               string `json:"directory" jsonschema:"session's current working directory, or its launch directory when stopped"`
	Host                    string `json:"host,omitempty" jsonschema:"worker it runs on; empty is this machine"`
	Status                  string `json:"status" jsonschema:"Gate Inbox status: starting, working, waiting, delegating, background, finished, idle, errored or dead"`
	Running                 bool   `json:"running,omitempty" jsonschema:"whether the session currently has a live tmux pane"`
	Archived                bool   `json:"archived,omitempty" jsonschema:"whether the session is archived out of the active list"`
	ArchiveReason           string `json:"archive_reason,omitempty" jsonschema:"why an archived session was archived, when recorded"`
	Muted                   bool   `json:"muted,omitempty" jsonschema:"whether the operator has muted this session out of their triage queue until it is unmuted"`
	MutedUntil              string `json:"muted_until,omitempty" jsonschema:"RFC3339 time a snoozed session comes back into the triage queue on its own, sooner if it stops on a dialog or errors; empty for a mute with no end"`
	Self                    bool   `json:"self,omitempty" jsonschema:"whether this row is the calling session itself"`
	// ParentID is where the board draws this row, and SpawnedBy is who owns
	// it. Nothing the tools hand back used to carry either, so a fan-out that
	// landed flat -- every spawn a sibling of the session that asked for it --
	// was invisible to that session: it could read its children's screens one
	// by one and never learn that none of them were its children.
	//
	// The two differ for every spawn made by a session that is itself a
	// child, because the tree carries one level: such a row is drawn beside
	// its spawner, under their shared root, and answered by its spawner.
	ParentID  string `json:"parent_id,omitempty" jsonschema:"session this row is drawn under on the board; empty for a top-level session"`
	SpawnedBy string `json:"spawned_by,omitempty" jsonschema:"session that spawned this one, which is the only session that can answer its questions or reach it with send_children unless it is detached; empty for a session nobody spawned"`
	// Detached is a spawn made with nest false: SpawnedBy says who made it,
	// and that session follows it no further. See store.TrackerOf.
	Detached bool `json:"detached,omitempty" jsonschema:"whether this session was created detached (nest false): its creator, in spawned_by, is told nothing of its questions or finishes and cannot answer its dialogs, and the two talk only through send_session"`
	// Role is the extension's, and reaches extensions only: no tool's output
	// carries it, so it costs a session's context nothing.
	Role string `json:"-"`
	// AgentSessionID reaches extensions only, as the key their state about
	// one conversation is kept under; no tool's output carries it.
	AgentSessionID string `json:"-"`
	// FallbackFrom is the provider a relaunch took the session off while
	// that provider refused it (store.Session.FallbackFrom); it reaches
	// extensions only, so one can move the session back once it is up.
	FallbackFrom string `json:"-"`
	// Terminal marks a shell row, which only a list asked for terminals
	// returns; like Role, it reaches extensions only.
	Terminal bool `json:"-"`
	// CreatedAt and ArchivedAt are for the Go callers that read a Session,
	// the extension host among them; the tools' JSON leaves them out.
	CreatedAt  time.Time `json:"-"`
	ArchivedAt time.Time `json:"-"`
	// LaunchedAt is when the agent process now in the pane started, as the
	// row had it when it was read; like CreatedAt, for the Go callers.
	LaunchedAt time.Time `json:"-"`
	// ReplacedBy reaches extensions only, as Role does.
	ReplacedBy string `json:"-"`
	// AccountNote says why a session runs somewhere other than asked:
	// create_session fills it in when the named account is spent and the
	// session runs on another, when no account it was given could be used
	// and it launched on the CLI's own login, or its provider stepped aside;
	// revive_session and unpark when the session came back on the CLI's own
	// login because its account's secret could not be read; and a migration
	// when the new session stepped aside from its provider or launched on
	// the CLI's own login.
	// It reaches the caller in the result's text line (FormatSession) rather
	// than as a schema field: Session is the output schema of most tools,
	// and every session's tool list would carry the field for a rare note.
	// A spawn's result carries it as SpawnResult.Warning instead.
	AccountNote string `json:"-"`
	// Permissions is only filled in by a list, which reads every grant in
	// one query; see grant.go.
	Permissions []string `json:"permissions,omitempty" jsonschema:"permissions its spawner granted it with grant_permission on its user's approval, each as kind and value; revoke one with grant_permission revoke true"`
	// ReleasedTasks is filled in only by the calls that end a session for
	// good, archive and kill, which hand its claims back to the task list.
	ReleasedTasks int `json:"released_tasks,omitempty" jsonschema:"how many tasks this archive or kill handed back to pending: claims this session (and, on an archive, everything filed with it) held in progress, which any agent can now claim"`
}

// SpawnResult is a new session as spawn --json and create_session report
// it: the session, and its AccountNote as Warning, which only a spawn's
// result has room for (see Session.AccountNote).
type SpawnResult struct {
	Session
	Warning string `json:"warning,omitempty" jsonschema:"why the session runs somewhere other than asked, such as on the CLI's own login because no account it was given could be used"`
}

type SessionScreen struct {
	Session Session `json:"session"`
	Output  string  `json:"output" jsonschema:"the session's output: its whole visible pane, or, when since was passed, only the conversation added after that cursor"`
	// Mode distinguishes a blank pane, an empty delta, and a digest-only read.
	Mode string `json:"mode" jsonschema:"pane for the visible screen, delta for transcript output, or digest for a read without output"`
	// Cursor is this read's position in the session's conversation. Passing
	// it back as since on the next read returns only what came after it.
	// Empty for a session whose conversation cannot be read.
	Cursor string `json:"cursor,omitempty" jsonschema:"pass back as since on the next read to get only what the session added after this point"`
	// Digest is the session's state as fields rather than as prose, so a
	// parent can branch on whether a child finished without reading for it.
	Digest ReadDigest `json:"digest" jsonschema:"the session's status, the question it is holding, and its last result"`
	// Degraded explains a limitation of the requested transcript read.
	Degraded string `json:"degraded,omitempty" jsonschema:"why the transcript was unavailable or the requested delta could only be partially served"`
}

type Group struct {
	Path      string `json:"path" jsonschema:"full group path, slash separated; pass this value as a group argument"`
	Directory string `json:"directory,omitempty" jsonschema:"group's default working directory, inherited by sessions created in it"`
	Pinned    bool   `json:"pinned,omitempty" jsonschema:"whether every session spawned into this group starts in its directory, whatever directory it was asked for"`
	Archived  bool   `json:"archived" jsonschema:"whether the group is archived"`
	Sessions  int    `json:"sessions" jsonschema:"number of active agent sessions directly in this group"`
}

type CreateSessionOptions struct {
	Tool string
	Name string
	// Placeholder shows Name on the board until the session gets a name for
	// its work. Ignored when Name is empty.
	Placeholder bool
	// Nil inherits the calling session's group; a pointer to an empty string
	// deliberately targets the root group.
	Group     *string
	Directory string
	// DirectoryReason is why this launch must start in Directory although
	// its group pins another one. Empty lets the pin apply.
	DirectoryReason string
	Prompt          string
	// Model launches on a chosen model rather than the CLI's own default.
	// Empty is that default, and a tool with no model flag refuses one. A
	// spawn that names no model, provider or account inherits its caller's
	// model and provider instead (inheritedLaunch).
	Model string
	// Account pins a subscription; empty follows the board's routing settings.
	// A tool with no account_env refuses an explicit account.
	Account string
	// Provider names the [providers.<name>] profile it runs on; "none" is
	// the CLI's own login, and empty follows the tool's provider setting and
	// then the build's. Naming both a provider and an account is refused.
	Provider string
	// RouteFrom selects the source session's CLI and keeps its route when the
	// build has no active provider route for that CLI.
	RouteFrom string
	// Priority declares the new session's initial triage tier.
	Priority string
	// Nest files the new session under the caller, which is what a fan-out
	// wants and what the list draws as a tree. Nil is true. Setting it false
	// makes a sibling, which is the only way to put a spawned session in
	// another group -- the store forces a child into its parent's.
	Nest *bool
	// Keep exempts the child from automatic cleanup: the board never files
	// it away on its own, and cleanup_children takes it only when asked for
	// all. See cleanupchildren.go.
	Keep bool
	// SkipPermissions launches the child with its CLI's skip-permissions
	// flag. Nil follows the permission bypass the operator gave the caller
	// or its children. False keeps this child's prompts on.
	SkipPermissions *bool
	// TrackUsageAs opts the session into having its CLI Proxy usage tracked
	// under a workload (package trackusage). Nil carries the caller's
	// workload, or, for a spawn from outside any session, the one the
	// launching process carries in GATE_INBOX_TRACK_USAGE_AS; a pointer to
	// an empty string drops it. Never derived from the name or the prompt.
	TrackUsageAs *string
	// Args go on the CLI's command line after its configured command, such
	// as claude's --chrome. Only a person may pass them, from outside any
	// session or from a terminal row: an agent could otherwise hand its child
	// any flag, skip-permissions among them, past every setting that gates one.
	Args []string
	// Tasks are assigned to the new session before it launches, and its
	// prompt lists them. See SpawnTask.
	Tasks []SpawnTask
	// RemoteLaunch records a launch a controller board asked for over SSH:
	// the grant whose token it carried and the controller's session asking.
	// Only LaunchHost sets it, after checking the token.
	RemoteLaunch *store.RemoteLaunch `json:"-"`
}

// SpawnTask is one task handed to a session at spawn: an existing pending
// task by ID, which the caller must be allowed to assign, or a new one
// described by Title, Body and DependsOn, created by the caller.
type SpawnTask struct {
	ID        string   `json:"id,omitempty" jsonschema:"pending task you created or hold"`
	Title     string   `json:"title,omitempty" jsonschema:"new task's one-line summary"`
	Body      string   `json:"body,omitempty" jsonschema:"new task's instruction"`
	DependsOn []string `json:"depends_on,omitempty" jsonschema:"ids it waits on"`
}

type Sessions struct {
	commands
	newGit func() (*git.Driver, error)
	// claudeHome is where park reads Claude Code's per-process session
	// files from; tests point it at a directory of their own.
	claudeHome string
	// roots are the agent CLIs' state directories a migration locates the
	// source transcript under; tests point them at fixtures.
	roots migrate.Roots
	// newPacer replaces the relaunch queue; tests point it at their own
	// clock.
	newPacer func(*runtime) *launchpace.Pacer
	// gateLaunches makes a top-level agent confirm each launch it makes on a
	// voiced turn (see launchgate.go). Only NewSessions sets it, so a test
	// that spawns from a top-level caller to check something else need not
	// approve first.
	gateLaunches bool
	// voicedLaunch and userAskedLaunch replace the voice and JEV checks;
	// tests answer them themselves.
	voicedLaunch    func(*runtime, store.Session, time.Time) (store.InboxMessage, bool)
	userAskedLaunch func(*runtime, store.Session) bool
	// boardStores are the handles the board's reads reuse; see openBoard.
	boardStores boardStores
	// boardScan is the pane listing the board's reads share; see boardscan.go.
	boardScan boardScan
	// boardListCache shares a built board listing across the listings a
	// pass makes; see boardlistcache.go.
	boardListCache boardListCache
	// setDraftAside empties a session's composer for a command BoardCommand
	// is about to type; nil refuses the command instead. See UseDraftSetter.
	setDraftAside DraftSetter
}

// DraftSetter empties a session's composer of a draft nobody is writing, for
// a command about to be typed there. A draft it leaves standing is an error
// wrapping extension.ErrNotAtPrompt.
type DraftSetter func(target store.Session) error

// UseDraftSetter has BoardCommand set a standing draft aside with set,
// where it would otherwise refuse the command. Whether a draft is still
// somebody's to finish is known to the board's interface, which sees the
// operator's keystrokes and remembers what it typed itself; a process
// without one leaves this unset. It is set before any extension starts.
func (s *Sessions) UseDraftSetter(set DraftSetter) {
	s.setDraftAside = set
}

func NewSessions(configDir string, words Vocabulary) *Sessions {
	s := newSessions(configDir, words, tmux.NewWithSocket, git.New)
	s.gateLaunches = true
	return s
}

func newSessions(configDir string, words Vocabulary, newDriver func(socket string) (*tmux.Driver, error), newGit func() (*git.Driver, error)) *Sessions {
	return &Sessions{
		commands:   commands{configDir: configDir, words: words, newDriver: newDriver, loadConfig: config.LoadDir},
		newGit:     newGit,
		claudeHome: convo.ClaudeHome(),
		roots:      migrate.DefaultRoots(),
	}
}

// agent resolves a target id to an agent session, refusing the ids that
// belong to terminals so an agent never types a sentence at a shell. The id
// may be the board's own row id or the CLI conversation id the row holds,
// because that is the id a user hands over: what `codex resume`,
// `claude --resume` and `pi --continue` take.
func (r *runtime) agent(id string) (store.Session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return store.Session{}, fmt.Errorf("session_id is empty; call %s to get one", r.words.ListSessions)
	}
	sess, err := r.store.GetAny(id)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Session{}, fmt.Errorf("session %s does not exist; call %s for current ids", id, r.words.ListSessions)
	}
	if err != nil {
		return store.Session{}, err
	}
	if r.cfg.Tools[sess.Tool].Shell {
		return store.Session{}, fmt.Errorf("session %s is a terminal, not an agent; use the terminal tools for it", id)
	}
	return sess, nil
}

// killable resolves what an extension's kill may end: an agent session, or
// a terminal that reaches allows.
func (r *runtime) killable(id string, reaches func(terminal store.Session) error) (store.Session, error) {
	sess, err := r.store.GetAny(strings.TrimSpace(id))
	if err != nil || !r.cfg.Tools[sess.Tool].Shell {
		return r.agent(id)
	}
	terminal, err := r.terminal(id)
	if err != nil {
		return store.Session{}, err
	}
	return terminal, reaches(terminal)
}

// deliverable refuses a target the manager would never type into.
//
// Archived is tested before running because it is the more useful answer of
// the two: archiving now ends the pane, so an archived row is also a dead
// one, and reporting only that it is not running would send the caller to
// revive it -- which puts a process back but leaves the row off the poller,
// so the next message would queue against it just the same.
func (r *runtime) deliverable(target store.Session) error {
	if target.Archived {
		return fmt.Errorf("session %s is archived, so Gate Inbox no longer polls it; only its spawner's send restores it, so restore it with %s, revive it with %s, then send again", target.ID, r.words.restoreCall(target.ID), r.words.reviveCall(target.ID))
	}
	if !r.driver.Exists(target.ID) {
		return fmt.Errorf("session %s is not running; revive it with %s, then send again", target.ID, r.words.reviveCall(target.ID))
	}
	if r.cfg.Tools[target.Tool].ActivityCutoff == "" {
		return fmt.Errorf("tool %q declares no activity_cutoff, so Gate Inbox cannot tell when %s is ready to read a message; add one to config.toml", target.Tool, target.ID)
	}
	return nil
}

// currentInfo is sessionInfo for a row whose liveness is not known yet. One tmux
// call answers both whether its pane is alive and where it sits; asking
// Exists first and then sessionInfo is two, and a board extension asks this
// of every session it watches on every poll pass.
//
// A row the store holds dead has no pane to ask about. Every revive and
// restart stores a fresh status with the pane it starts, and for a row that
// is not archived the board's poll, which lists every pane in one call,
// writes a live status back the pass a window reappears. An extension that
// keeps a dead id on record asks after it on every pass, and each ask was a
// list-panes that tmux refused with "can't find window" and a WARN to go
// with it -- 222k in 3.5 hours from 19 archived rows, which rotated the log
// every half hour, and later 700 in 80 minutes from one dead child nobody
// had filed away.
func (r *runtime) currentInfo(sess store.Session, self bool) Session {
	if sess.Status == status.Dead {
		return r.sessionInfoIn(sess, sess.Cwd, false, self)
	}
	dir, live := r.livePaneDir(sess.ID)
	if dir == "" {
		dir = sess.Cwd
	}
	return r.sessionInfoIn(sess, dir, live, self)
}

func (r *runtime) sessionInfo(sess store.Session, running, self bool) Session {
	return r.sessionInfoIn(sess, r.paneDir(sess, running), running, self)
}

// paneDir is where a running session's pane sits now, and the directory it
// was launched in when it is not running or tmux cannot say.
func (r *runtime) paneDir(sess store.Session, running bool) string {
	if running {
		if current, err := r.driver.PaneCurrentPath(sess.ID); err == nil {
			return current
		}
	}
	return sess.Cwd
}

// shownStatus is sess's status as the tools report it: a row hibernate
// stopped is dead in the store, because its process is gone, but it is
// resting until its next message, and a caller told it was dead would
// revive it by hand or give up on it.
func (r *runtime) shownStatus(sess store.Session) string {
	if sess.Status != status.Dead || sess.Archived {
		return sess.Status
	}
	hibernated, err := r.store.Hibernated()
	if err != nil {
		logging.Info("could not read the hibernated set", "session", sess.ID, logging.Err(err))
		return sess.Status
	}
	return store.Shown(sess, hibernated)
}

// sessionInfoIn is sessionInfo with the directory already read.
func (r *runtime) sessionInfoIn(sess store.Session, dir string, running, self bool) Session {
	sess.Status = r.shownStatus(sess)
	return r.shownInfo(sess, dir, running, self)
}

// shownInfo is sessionInfoIn for a row whose status is already the one the
// tools report (store.Shown).
func (r *runtime) shownInfo(sess store.Session, dir string, running, self bool) Session {
	return Session{
		ID:                      sess.ID,
		Name:                    sess.Name,
		Tool:                    sess.Tool,
		Model:                   sess.Model,
		Account:                 sess.Account,
		Provider:                sess.Provider,
		FallbackFrom:            sess.FallbackFrom,
		Group:                   sess.Group,
		Directory:               dir,
		SkipPermissions:         sess.SkipPermissions,
		ChildrenSkipPermissions: sess.AllowsChildPermissionBypass(),
		TrackUsageAs:            sess.TrackUsageAs,
		Status:                  sess.Status,
		Running:                 running,
		Archived:                sess.Archived,
		Muted:                   sess.Muted,
		MutedUntil:              snoozeEnd(sess),
		Self:                    self,
		ParentID:                sess.ParentID,
		SpawnedBy:               store.SpawnerOf(sess),
		Detached:                store.Detached(sess),
		Role:                    sess.Role,

		AgentSessionID: sess.AgentSessionID,
		Terminal:       r.cfg.Tools[sess.Tool].Shell,
		CreatedAt:      sess.CreatedAt,
		ArchivedAt:     sess.ArchivedAt,
		LaunchedAt:     sess.LaunchTime(),
		ReplacedBy:     sess.ReplacedBy,
	}
}

// A board that has run for months is mostly history: of the 631 rows on
// the board this was measured against, 539 were archived, and listing them
// all came to 229KB across the two renderings the MCP front sends. A
// parent that only wants to know which of its children finished paid for
// every one of those rows, because the schema offered nothing else to ask
// for. These bound what it can ask for instead.
const (
	DefaultSessionLimit = 50
	// MaxSessionLimit is well past a board anybody reads row by row; a
	// caller that wants the whole table still has to say so.
	MaxSessionLimit = 500
	// SelfParent is what a caller passes for its own id. It knows that id,
	// but spelling it out on every call is the kind of friction that stops
	// a caller filtering at all.
	SelfParent = "me"
)

// ListOptions narrows the session list. The zero value is the cheap read:
// unarchived, every state, the first DefaultSessionLimit rows.
type ListOptions struct {
	// ID and Name match the stored session ID and name exactly.
	ID   string
	Name string
	// Directory matches the launch directory or current pane directory,
	// spelled with or without its symlinks resolved; see inDirectory.
	Directory string
	// realDirectory is Directory with its symlinks resolved.
	realDirectory string
	// Parent keeps only the sessions that one spawned, reported as
	// parent_id is stored. SelfParent resolves to the caller, which is how
	// a manager reads its own fan-out and nothing else.
	Parent string
	// Status keeps only rows in these states; empty keeps every state.
	Status []string
	// IncludeArchived reads the filed rows too. The store decodes a launch
	// prompt per archived row and takes several times as long for it, and
	// on a long-lived board they are most of the table -- so only a caller
	// looking for a row to restore should ask.
	IncludeArchived bool
	// IncludeTerminals reads shell rows beside the agent sessions. No tool
	// asks for them: an extension ending a tree of sessions does, so the
	// terminals its workers opened end with them.
	IncludeTerminals bool
	// Limit caps the rows returned, after filtering. Zero takes
	// DefaultSessionLimit and anything over MaxSessionLimit is refused.
	Limit int
	// After is a Cursor from an earlier list: only the rows after it are
	// returned, which is how a caller reads a board wider than
	// MaxSessionLimit. A cursor holds a place in the order rather than a
	// count, so a row archived or started between two pages shifts
	// neither. With Parent set, rows come in creation order, whose key never
	// moves, so every row is read once. Without it they come in board order,
	// which a reorder or a group move changes: a row moved across the
	// cursor mid-scan is skipped or read twice.
	After string
	after *store.ListKey
	// Extension is the extension the list is for, which only its span
	// reads: a board whose extensions list it several times a pass can
	// then say which of them does.
	Extension string
	// rowID is set once ID has been resolved to the board row it names, so
	// only that row's own id matches it.
	rowID bool
}

// SessionList carries the rows plus what the limit hid, because a manager
// that silently saw 50 of its 80 children would act on a wrong board.
type SessionList struct {
	Sessions []Session `json:"sessions"`
	Matched  int       `json:"matched" jsonschema:"how many sessions matched the filters, before limit"`
	Returned int       `json:"returned" jsonschema:"how many rows are in sessions"`
	// Truncated is stated rather than left to matched > returned, so a
	// caller reading the structured payload does not have to derive it.
	Truncated bool `json:"truncated" jsonschema:"true when limit left matching sessions out; narrow parent or status, or raise limit"`
	// Cursor is passed back as After to read the rows after this page;
	// empty when none follow.
	Cursor string `json:"cursor,omitempty" jsonschema:"pass as after with the same filters to continue this list"`
}

func (o ListOptions) normalize(callerID string) (ListOptions, error) {
	o.ID = strings.TrimSpace(o.ID)
	o.Name = strings.TrimSpace(o.Name)
	o.Directory = strings.TrimSpace(o.Directory)
	if o.Directory != "" {
		if !filepath.IsAbs(o.Directory) {
			return ListOptions{}, errors.New("directory filter must be an absolute path")
		}
		o.Directory = filepath.Clean(o.Directory)
		o.realDirectory = resolvedPath(o.Directory)
	}
	parent := strings.TrimSpace(o.Parent)
	if strings.EqualFold(parent, SelfParent) {
		parent = callerID
	}
	o.Parent = parent
	states := make([]string, 0, len(o.Status))
	seen := map[string]bool{}
	for _, raw := range o.Status {
		state, err := normalizeState(raw)
		if err != nil {
			return ListOptions{}, err
		}
		if !seen[state] {
			seen[state] = true
			states = append(states, state)
		}
	}
	o.Status = states
	switch {
	case o.Limit == 0:
		o.Limit = DefaultSessionLimit
	case o.Limit < 0 || o.Limit > MaxSessionLimit:
		return ListOptions{}, fmt.Errorf("limit %d is out of range; ask for between 1 and %d", o.Limit, MaxSessionLimit)
	}
	if o.After != "" {
		after, err := store.ParseListKey(o.After)
		if err != nil {
			return ListOptions{}, err
		}
		if after.Creation != (o.Parent != "") {
			return ListOptions{}, errors.New("cursor is from a list with a different parent filter")
		}
		o.after = &after
	}
	return o, nil
}

// namesSession reports whether id names sess: its board row id, the CLI
// conversation id it holds now, or the one it held before a restart. A
// caller reads a session's conversation id off its CLI, and asked to find
// the row for it, this has to answer yes.
func namesSession(sess store.Session, id string) bool {
	return sess.ID == id || sess.AgentSessionID == id || sess.RetiredAgentSessionID == id
}

// names is namesSession for the ID filter. An ID the store resolved is a row
// id and matches only that row; one it did not, a row on a board it does not
// hold, is still matched by any id the row answers to.
func (o ListOptions) names(sess store.Session) bool {
	if o.rowID {
		return sess.ID == o.ID
	}
	return namesSession(sess, o.ID)
}

// keeps reads the stored row rather than the built one: sessionInfo forks
// a tmux process per running session to ask its pane for a current path,
// and a row the filter drops should never cost that.
func (o ListOptions) keeps(sess store.Session) bool {
	if o.ID != "" && !o.names(sess) || o.Name != "" && sess.Name != o.Name {
		return false
	}
	if o.Parent != "" && sess.ParentID != o.Parent {
		return false
	}
	if len(o.Status) == 0 {
		return true
	}
	return slices.Contains(o.Status, sess.Status)
}

// inDirectory reports whether a row launched in cwd, whose pane sits in pane
// now, is in the directory the filter names. tmux reports a pane's directory
// with its symlinks resolved, a launch directory is stored as it was asked
// for, and a caller may name either spelling: on macOS every temp directory
// sits behind /var or /tmp, links into /private. So both sides are compared
// in both spellings. A launch directory is resolved only when neither matches
// it as written, and once per list in resolved, so a filter on a big board
// costs a lookup per directory rather than per row.
func (o ListOptions) inDirectory(cwd, pane string, resolved map[string]string) bool {
	cwd, pane = filepath.Clean(cwd), filepath.Clean(pane)
	if cwd == o.Directory || cwd == o.realDirectory || pane == o.Directory || pane == o.realDirectory {
		return true
	}
	if !filepath.IsAbs(cwd) {
		return false
	}
	realCwd, ok := resolved[cwd]
	if !ok {
		realCwd = resolvedPath(cwd)
		resolved[cwd] = realCwd
	}
	return realCwd == o.realDirectory
}

// List reports the sessions matching opts.
func (s *Sessions) List(sessionID string, opts ListOptions) (list SessionList, err error) {
	// The first call nearly every agent makes, and it is not free: the
	// session table, then a tmux server asked which of those panes still
	// exist.
	op := start("sessioncmd.list", sessionAttr(sessionID))
	defer func() {
		if op.name != "" {
			op.done(&err, listAttrs(list, opts)...)
		}
	}()
	runtime, err := s.open()
	if err != nil {
		return SessionList{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return SessionList{}, err
	}
	return runtime.list(caller.ID, opts)
}

// list is List once the caller is settled. callerID is empty for the board,
// which is no session: nothing is marked as the caller's own row.
func (r *runtime) list(callerID string, opts ListOptions) (SessionList, error) {
	opts, err := opts.normalize(callerID)
	if err != nil {
		return SessionList{}, err
	}
	stored, err := r.store.ListSessionsWithoutInputs(opts.IncludeArchived)
	if err != nil {
		return SessionList{}, err
	}
	// The id is resolved once, the way send and kill resolve it, so a
	// conversation id one row holds now and another held before lists the
	// row those act on, and one two rows tie on is refused here too.
	//
	// A caller naming a row by its conversation id cannot have been expected
	// to know the row is filed away, so that row is read even when archived
	// rows were not asked for: the row's own archived state then says why
	// nothing is pending against it. Answering "no sessions matched" to the
	// one id the caller holds is the worst reply, because it reads as though
	// the session never existed.
	if opts.ID != "" {
		filed, err := r.store.GetAny(opts.ID)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return SessionList{}, err
		default:
			opts.ID, opts.rowID = filed.ID, true
			if filed.Archived && !opts.IncludeArchived {
				stored = append(stored, filed)
			}
		}
	}
	// One scan answers for every row, adopted panes on other servers
	// included, but only for the ones the driver has been told about; an
	// adopted row left out would list as not running.
	for _, sess := range stored {
		if err := r.reach(sess); err != nil {
			return SessionList{}, err
		}
	}
	if stored, err = r.delegated(stored); err != nil {
		return SessionList{}, err
	}
	// Before the filter, so a caller can ask for hibernating rows by name
	// and a dead filter leaves them out.
	hibernated, err := r.store.Hibernated()
	if err != nil {
		return SessionList{}, err
	}
	stored = store.ApplyHibernated(stored, hibernated)
	scan, err := r.paneScan(stored)
	if err != nil {
		return SessionList{}, err
	}
	matched := 0
	more := false
	var last store.ListKey
	var keys []store.ListKey
	var launchDirs map[string]string
	if opts.Directory != "" {
		launchDirs = map[string]string{}
	}
	if opts.Parent != "" {
		stored, keys = store.ByCreation(stored)
	} else {
		keys = store.ListKeys(stored)
	}
	// kept holds where the rows this listing returns sit in stored, worked
	// out before any of them is built so the result is allocated once at its
	// final size. Growing it row by row recopied every row built so far at
	// each doubling, hundreds of bytes a row.
	kept := make([]int, 0, min(len(stored), opts.Limit))
	for i, sess := range stored {
		if r.cfg.Tools[sess.Tool].Shell && !opts.IncludeTerminals {
			continue
		}
		if !opts.keeps(sess) {
			continue
		}
		if opts.Directory != "" && !opts.inDirectory(sess.Cwd, scan.Paths[sess.ID], launchDirs) {
			continue
		}
		matched++
		if opts.after != nil && !keys[i].After(*opts.after) {
			continue
		}
		if len(kept) == opts.Limit {
			more = true
			continue
		}
		kept = append(kept, i)
		last = keys[i]
	}
	sessions := make([]Session, len(kept))
	for j, i := range kept {
		sess := stored[i]
		path := scan.Paths[sess.ID]
		self := callerID != "" && sess.ID == callerID
		_, running := scan.PIDs[sess.ID]
		// The listing that proved the pane alive also read where it sits,
		// so a page of rows costs one tmux call, not one per running row.
		// An adopted pane's directory is shown but was not filtered on above:
		// see tmux.PaneScan.AdoptedPaths.
		if path == "" {
			path = scan.AdoptedPaths[sess.ID]
		}
		if path == "" || !running {
			path = r.paneDir(sess, running)
		}
		// The rows went through ApplyHibernated above. Asking shownStatus
		// again read and decoded the hibernated set once for every dead row
		// left, on every listing a board extension or an MCP server makes:
		// on a board with 150 such rows, nearly half of what a listing cost.
		sessions[j] = r.shownInfo(sess, path, running, self)
	}
	granted, err := r.store.ActiveGrants()
	if err != nil {
		return SessionList{}, err
	}
	for i := range sessions {
		for _, g := range granted[sessions[i].ID] {
			sessions[i].Permissions = append(sessions[i].Permissions,
				fmt.Sprintf("%s %s until %s", g.Kind, g.Value, g.ExpiresAt.Format("15:04")))
		}
	}
	if slices.ContainsFunc(sessions, func(sess Session) bool { return sess.Archived }) {
		reasons, err := r.store.ArchiveReasons()
		if err != nil {
			return SessionList{}, err
		}
		for i := range sessions {
			if sessions[i].Archived {
				sessions[i].ArchiveReason = reasons[sessions[i].ID]
			}
		}
	}
	list := SessionList{
		Sessions:  sessions,
		Matched:   matched,
		Returned:  len(sessions),
		Truncated: more,
	}
	if more {
		list.Cursor = last.String()
	}
	return list, nil
}

func (s *Sessions) Groups(sessionID string) ([]Group, error) {
	runtime, err := s.open()
	if err != nil {
		return nil, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return nil, err
	}
	stored, err := runtime.store.Groups()
	if err != nil {
		return nil, err
	}
	sessions, err := runtime.store.ListSessions(true)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(stored))
	for _, sess := range sessions {
		if runtime.cfg.Tools[sess.Tool].Shell || sess.Archived {
			continue
		}
		counts[sess.Group]++
	}
	groups := make([]Group, 0, len(stored))
	for _, group := range stored {
		groups = append(groups, Group{
			Path:      group.Name,
			Directory: group.Path,
			Pinned:    group.PinPath,
			Archived:  group.Archived,
			Sessions:  counts[group.Name],
		})
	}
	return groups, nil
}

// CreateGroup adds a group under an existing parent, so sessions spawned
// later can be filed into it. Directory becomes the group's inherited
// default working directory, and pin makes it where every one of them
// starts, as the board's group form does.
func (s *Sessions) CreateGroup(sessionID, path, directory string, pin bool) (Group, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	if path == "" {
		return Group{}, errors.New("group path is empty")
	}
	if pin && strings.TrimSpace(directory) == "" {
		return Group{}, errors.New("a pinned group needs a directory to pin")
	}
	runtime, err := s.open()
	if err != nil {
		return Group{}, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return Group{}, err
	}
	existing, err := runtime.store.Groups()
	if err != nil {
		return Group{}, err
	}
	for _, group := range existing {
		if group.Name == path {
			return Group{}, fmt.Errorf("group %q already exists", path)
		}
	}
	if parent := parentGroup(path); parent != "" {
		known := false
		for _, group := range existing {
			if group.Name == parent {
				known = true
				break
			}
		}
		if !known {
			return Group{}, fmt.Errorf("parent group %q does not exist; create it first", parent)
		}
	}
	resolved := ""
	if strings.TrimSpace(directory) != "" {
		resolved, err = resolveTerminalDirectory(directory)
		if err != nil {
			return Group{}, err
		}
	}
	if err := runtime.store.CreateGroup(path, resolved); err != nil {
		return Group{}, err
	}
	if pin {
		if err := runtime.store.SetGroupPinPath(path, true); err != nil {
			return Group{}, err
		}
	}
	return Group{Path: path, Directory: resolved, Pinned: pin}, nil
}

// PinGroup turns an existing group's path pin on or off: pinned, every
// session spawned into its subtree starts in its directory, whatever
// directory it was asked to work in, so that directory's project settings
// load. A group with no directory has nothing to pin.
func (s *Sessions) PinGroup(sessionID, path string, pinned bool) (Group, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	if path == "" {
		return Group{}, errors.New("group path is empty")
	}
	groups, err := s.Groups(sessionID)
	if err != nil {
		return Group{}, err
	}
	for _, group := range groups {
		if group.Path != path {
			continue
		}
		if pinned && group.Directory == "" {
			return Group{}, fmt.Errorf("group %q has no directory to pin; give it one first", path)
		}
		runtime, err := s.open()
		if err != nil {
			return Group{}, err
		}
		defer runtime.store.Close()
		if err := runtime.store.SetGroupPinPath(path, pinned); err != nil {
			return Group{}, err
		}
		group.Pinned = pinned
		return group, nil
	}
	return Group{}, fmt.Errorf("group %q does not exist", path)
}

// GroupRemoval is what deleting a group did, since a fleet that filed work
// under one wants to know where its sessions went.
type GroupRemoval struct {
	Removed []string `json:"removed" jsonschema:"group paths that no longer exist, the named group and anything nested under it"`
	Moved   []string `json:"moved,omitempty" jsonschema:"ids of sessions that were filed under those groups and now sit in the root group"`
}

// DeleteGroup removes a group and the groups nested under it. Sessions
// filed there move to the root rather than going with it: an agent
// tidying up the group it opened for a finished fleet is not asking to
// destroy whatever is still running in it.
func (s *Sessions) DeleteGroup(sessionID, path string) (GroupRemoval, error) {
	path = strings.Trim(strings.TrimSpace(path), "/")
	if path == "" {
		return GroupRemoval{}, errors.New("group path is empty; the root group cannot be deleted")
	}
	runtime, err := s.open()
	if err != nil {
		return GroupRemoval{}, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return GroupRemoval{}, err
	}
	removed, moved, err := runtime.store.RemoveGroup(path)
	if errors.Is(err, store.ErrGroupNotFound) {
		return GroupRemoval{}, fmt.Errorf("group %q does not exist; call %s for current paths", path, runtime.words.ListGroups)
	}
	if err != nil {
		return GroupRemoval{}, err
	}
	return GroupRemoval{Removed: removed, Moved: moved}, nil
}

// trackedFor is the workload a spawn of caller is tracked under: the one
// asked for, "" when asked to drop it, else the caller's own. A spawn from
// outside any session (operator) has no caller row, and carries the workload
// of the process launching it instead, as a nested `gate-inbox fanout-run`
// does. An inherited value is checked as an asked one is, so a bad variable
// fails the launch rather than reaching the proxy.
func trackedFor(caller store.Session, operator bool, asked *string) (string, error) {
	if asked != nil {
		return trackusage.Normalize(*asked)
	}
	if !operator {
		return caller.TrackUsageAs, nil
	}
	tracked, err := trackusage.Normalize(os.Getenv(trackusage.Env))
	if err != nil {
		return "", fmt.Errorf("the %s this launch carries: %w", trackusage.Env, err)
	}
	return tracked, nil
}

// childSkipPermissions is whether a child of caller launches with permissions
// skipped: what the call asked for, else the caller's setting for its
// children. Asking for it where the operator has not allowed it is refused
// rather than downgraded, so the caller is not left believing it got it. The
// inherited setting is dropped for a CLI with no flag to honour it (supported
// false): a child that keeps its prompts is the safe way to be wrong, and
// refusing would make the parent's setting block every spawn onto that CLI.
func childSkipPermissions(caller store.Session, asked *bool, supported bool) (bool, error) {
	if asked == nil {
		return caller.AllowsChildPermissionBypass() && supported, nil
	}
	if *asked && !caller.AllowsChildPermissionBypass() {
		return false, errors.New("skip_permissions true is refused: the operator has not allowed this session's " +
			"children to skip permissions; leave it unset or false")
	}
	return *asked, nil
}

func (s *Sessions) Create(sessionID string, opts CreateSessionOptions) (created Session, err error) {
	// The most expensive thing this package does, and the one a fan-out
	// repeats: a pane, a CLI process behind it, and the row filed for both.
	// The tool and the caller are on the span because a spawn that is slow is
	// usually slow for one CLI rather than for all of them; the prompt handed
	// to the new agent is not, and must not be.
	op := start("sessioncmd.create", sessionAttr(sessionID))
	defer func() {
		op.done(&err,
			tracing.Attr{Key: "tool", Value: opts.Tool},
			tracing.Attr{Key: "created", Value: created.ID})
	}()
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	caller, operator, err := runtime.spawner(sessionID, opts)
	if err != nil {
		return Session{}, err
	}
	release := func() {}
	if !operator {
		release, err = s.confirmLaunch(runtime, caller, opts, time.Now())
	}
	if err != nil {
		return Session{}, err
	}
	// The user's go is for one session that starts, so a launch refused or
	// failed from here on hands it back for the retry.
	defer func() {
		if err != nil {
			release()
		}
	}()
	toolName := strings.TrimSpace(opts.Tool)
	var routeSource store.Session
	if source := strings.TrimSpace(opts.RouteFrom); source != "" {
		if toolName != "" || strings.TrimSpace(opts.Provider) != "" || strings.TrimSpace(opts.Model) != "" || strings.TrimSpace(opts.Account) != "" {
			return Session{}, errors.New("route-from supplies the tool, provider, model and account; omit those launch options")
		}
		routeSource, err = runtime.agent(source)
		if err != nil {
			return Session{}, err
		}
		toolName = routeSource.Tool
	}
	if toolName == "" && operator {
		return Session{}, fmt.Errorf("a spawn from outside any session has no CLI to inherit; name one with %s (configured tools are %s)", runtime.words.SpawnTool, strings.Join(agentToolNames(runtime), ", "))
	}
	if toolName == "" {
		// A spawn with no tool named runs whatever the caller runs, which a
		// terminal cannot supply: its tool is the user's shell. Guessing an
		// agent for it would start a CLI nobody asked for.
		if runtime.cfg.Tools[caller.Tool].Shell {
			return Session{}, fmt.Errorf("a terminal runs a shell, not an agent CLI, so there is none to inherit; name one with %s (configured tools are %s)", runtime.words.SpawnTool, strings.Join(agentToolNames(runtime), ", "))
		}
		toolName = caller.Tool
	}
	tool, known := runtime.cfg.Tools[toolName]
	if !known {
		return Session{}, fmt.Errorf("tool %q is not configured; configured tools are %s", toolName, strings.Join(agentToolNames(runtime), ", "))
	}
	if tool.Shell {
		return Session{}, fmt.Errorf("tool %q opens a shell, not an agent; use %s for that", toolName, runtime.words.CreateTerminal)
	}
	if len(opts.Args) > 0 && !operator && !runtime.cfg.Tools[caller.Tool].Shell {
		return Session{}, errors.New("extra CLI arguments are the operator's to pass, from their own shell or a terminal, not an agent's")
	}
	for _, arg := range opts.Args {
		tool.Command += " " + tmux.ShellQuote(arg)
	}
	nest := opts.Nest == nil || *opts.Nest
	// createTarget first, so a group that does not exist is reported as
	// missing rather than as a nesting conflict.
	group, dir, err := runtime.createTarget(caller, opts.Group, opts.Directory)
	if err != nil {
		return Session{}, err
	}
	// A child is forced into its parent's group by the store, so a group
	// asked for here would be silently dropped -- and the cwd resolved from
	// it dropped with it. Refuse instead, and say what nest false costs: told
	// only "set nest false to place in another group", agents that wanted a
	// group took that as the fix and detached children they then never heard
	// finish.
	if nest && group != caller.Group {
		return Session{}, errors.New("a child always joins your group: leave group out to keep it your child, " +
			"or set nest false to hand it off as a standalone session whose finishes and questions you will not hear")
	}
	// An agent spawning an agent is a fan-out, and the row belongs to the
	// session that asked for it, the way create_terminal records a shell.
	//
	// The store carries one level of parenthood, which is why a grandchild is
	// filed against the caller's own parent rather than under the caller, the
	// same flattening create_terminal does for a shell.
	//
	// That flattening is placement and nothing else. Who owns the row --
	// who answers its dialogs, who send_children reaches, who hears that it
	// stopped -- is spawned_by, set below to the caller at whatever depth,
	// because the caller is the session that wanted the work done. See
	// store/spawner.go for what reading both off parent_id cost.
	//
	// A detached spawn has nothing to flatten: it is a top-level row in the
	// group asked for, whatever depth the caller sits at. Filing it under the
	// caller's parent would put it back into that parent's fan-out and group,
	// which is the one thing nest false asks for not to happen. It keeps
	// spawned_by, as a record of who made it, but with no parent nobody
	// tracks it: store.TrackerOf is empty for it, so the caller hears none
	// of its rests or questions and cannot answer its dialogs.
	parentID := ""
	anchorID := ""
	if nest {
		if caller.ParentID == "" {
			parentID = caller.ID
		} else {
			parentID = caller.ParentID
			anchorID = caller.ID
		}
	}
	name := strings.TrimSpace(opts.Name)
	autoNamed := name == "" || opts.Placeholder
	id := uuid.NewString()[:8]
	if name == "" {
		name = toolName + "-" + id[:4]
	}
	nameSource := store.SourceUser
	if autoNamed && !runtime.cfg.Naming.Asks() {
		nameSource = store.SourceDerived
	}
	requestedProvider, requestedModel := opts.Provider, opts.Model
	if routeSource.ID == "" && !operator && strings.TrimSpace(opts.Provider) == "" && strings.TrimSpace(opts.Model) == "" && strings.TrimSpace(opts.Account) == "" {
		requestedProvider, requestedModel = inheritedLaunch(runtime.cfg, caller, toolName, tool, id)
	}
	tier := priority.Unset
	if opts.Priority != "" {
		var ok bool
		tier, ok = priority.Parse(opts.Priority)
		if !ok {
			return Session{}, fmt.Errorf("unknown priority %q", opts.Priority)
		}
	}
	sess := store.Session{
		Priority:   tier,
		ID:         id,
		Name:       name,
		NameSource: nameSource,
		Tool:       toolName,
		Cwd:        dir,
		Group:      group,
		Status:     status.Starting,
		ParentID:   parentID,
		SpawnedBy:  caller.ID,
		Model:      strings.TrimSpace(requestedModel),
		// The operator's choice for the caller's children holds for the
		// whole subtree it spawns.
		ChildrenSkipPermissions: caller.AllowsChildPermissionBypass(),
	}
	if sess.TrackUsageAs, err = trackedFor(caller, operator, opts.TrackUsageAs); err != nil {
		return Session{}, err
	}
	if operator {
		// The operator decides for their own session, as on the board.
		sess.SkipPermissions = opts.SkipPermissions != nil && *opts.SkipPermissions
	} else if sess.SkipPermissions, err = childSkipPermissions(caller, opts.SkipPermissions, launch.SkipsPermissions(toolName, tool)); err != nil {
		return Session{}, err
	}
	// Shaped and then put to the policies before an account is chosen or a
	// file written, so a refusal costs nothing to undo, and a policy is
	// asked about the session that will actually launch.
	var shape extension.SpawnShape
	if !operator {
		shape, err = sessionhooks.Shape(sess, extension.LaunchSpawn, "")
		if err != nil {
			return Session{}, err
		}
	}
	if shape.KeepUnderSpawner && !nest {
		// Filed exactly where a nested spawn would have been.
		sess.Group = caller.Group
		sess.ParentID = caller.ID
		if caller.ParentID != "" {
			sess.ParentID = caller.ParentID
			anchorID = caller.ID
		}
	}
	prompt := shape.Shaped(strings.TrimSpace(opts.Prompt))
	if strings.HasPrefix(prompt, "-") && tool.PromptFlag == "" {
		return Session{}, fmt.Errorf(`prompt cannot start with "-" for %s, which takes its prompt as a bare argument and would read it as a flag`, toolName)
	}
	handed, err := runtime.spawnTasks(caller, operator, opts.Tasks)
	if err != nil {
		return Session{}, err
	}
	prompt = handed.appendTo(prompt, VocabularyFor(toolName, tool))
	by := extension.SpawnBySession
	if operator {
		by = extension.SpawnByOperator
	}
	sessionHooks, err := sessionhooks.CheckSpawn(sess, by)
	if err != nil {
		return Session{}, err
	}

	providerNote, accountNote := "", ""
	var provider, model, account, fallbackFrom string
	req := extension.ProviderRequest{SessionID: id, ToolName: toolName, Reason: extension.LaunchSpawn}
	if routeSource.ID != "" {
		provider, model, account, err = sourceLaunch(runtime.cfg, tool, routeSource, req)
	} else {
		provider, model, fallbackFrom, err = providers.ForLaunch(runtime.cfg, toolName, tool, requestedProvider, requestedModel, opts.Account,
			req, func(why string) { providerNote = why })
		if err == nil && provider == "" {
			account, accountNote, err = runtime.accountOr(opts.Account, toolName, tool, id, extension.LaunchSpawn)
		}
	}
	if err != nil {
		return Session{}, err
	}
	// The pane may have to open somewhere else to get past the CLI's trust
	// dialog; the agent is told to change into dir either way, and the row
	// below records dir, which is what work and git discovery read.
	launchDir := spawnLaunchDirectory(tool, caller.Cwd, dir, sess.SkipPermissions)
	reason := strings.TrimSpace(opts.DirectoryReason)
	if reason == "" {
		pinned, err := runtime.pinnedDirectory(sess.Group)
		if err != nil {
			return Session{}, err
		}
		launchDir = pinnedLaunch(launchDir, dir, pinned, strings.TrimSpace(opts.Directory) != "")
	}
	workdir := ""
	if launchDir != dir {
		workdir = dir
	}
	if tool.SessionStore == "codex" && !runtime.store.LaunchOverlapSince().IsZero() {
		// The board delivers typed launch prompts. Keep the normal command-line
		// prompt for CLI launches made while it is closed.
		awake, _ := runtime.managerAwake(time.Now())
		tool = launch.WithLaunchOverlap(tool, awake)
	}
	tool = runtime.cfg.Naming.LaunchTool(tool)
	assembleTool := tool
	if workdir != "" && gitroot.Within(resolvedPath(dir), resolvedPath(launchDir)) {
		// The pane opens above dir, so dir is already in reach; granting it
		// again would only raise the add-directory dialog for it.
		assembleTool.AddDirFlag = ""
	}
	plan, err := launch.Assemble(toolName, assembleTool, prompt, workdir, autoNamed, model, account)
	if err != nil {
		return Session{}, err
	}
	sess.AgentSessionID = plan.AgentSessionID
	sess.PendingInputs = plan.PendingInputs
	sess.LaunchPrompt = plan.LaunchPrompt
	sess.Model = plan.Model
	sess.Account = plan.Account
	sess.Provider, sess.FallbackFrom = provider, fallbackFrom
	contributed, err := sessionhooks.Env(sessionHooks, sess, extension.LaunchSpawn, "", nil)
	if err != nil {
		return Session{}, err
	}
	manager := hooks.NewManager(s.configDir)
	if err := writeSpawnCompactWindow(runtime.store, manager, tool, sess); err != nil {
		logging.Warn("compact window not written at spawn", "session", id, logging.Err(err))
	}
	base := launch.WithEffort(toolName, tool, plan.Command, sess.Effort)
	base, err = launch.WithSkipPermissions(toolName, tool, base, launchDir, sess.SkipPermissions)
	if err != nil {
		return Session{}, err
	}
	if flag := trustFlagFor(tool, caller.Cwd, dir); flag != "" && launchDir == dir {
		base += " " + flag
	}
	command, env, err := launch.EnvironmentWithProfile(manager, toolName, tool, base, id, plan.Model, plan.Account, sess.Provider, sess.SkipPermissions, contributed, mcpProfile(sess))
	if err != nil {
		return Session{}, err
	}
	// Assigned before the pane starts, so the agent's first claim finds
	// what its prompt lists; taken back if the launch fails.
	withdraw, err := runtime.handTasks(id, caller.ID, handed)
	if err != nil {
		return Session{}, err
	}
	// Recorded before the pane starts too: the child's SessionStart hook
	// reads it to learn it has a parent on the controller.
	if opts.RemoteLaunch != nil {
		record := *opts.RemoteLaunch
		record.SessionID, record.CreatedAt = id, time.Now()
		if err := runtime.store.RecordRemoteLaunch(record); err != nil {
			withdraw()
			return Session{}, err
		}
		undoTasks := withdraw
		withdraw = func() {
			undoTasks()
			_ = runtime.store.ForgetRemoteLaunch(id)
		}
	}
	launched := false
	startPane := func() error {
		err := runtime.createPane(sess.ID, launchDir, command, env)
		launched = err == nil
		return err
	}
	if sess.ParentID == "" && !operator {
		// A detached spawn, such as a handoff's continuation, is the user's
		// to pick up, so it is filed next to the session that made it rather
		// than at the end of the group.
		err = runtime.store.LaunchSessionAfter(sess, caller.ID, startPane)
	} else {
		err = runtime.store.LaunchSessionBeside(sess, anchorID, startPane)
	}
	if err != nil {
		if launched {
			_ = runtime.driver.Kill(sess.ID)
		}
		withdraw()
		return Session{}, err
	}
	release = func() {}
	accounts.RecordLaunch(sess.ID, sess.Tool, sess.Account)
	if opts.Keep {
		if err := runtime.store.SetKeepChild(sess.ID, true); err != nil {
			return Session{}, err
		}
	}
	sessionhooks.Spawned(sessionHooks, sess, by)
	logging.Info("session created by "+string(by),
		"caller", caller.ID, "callerTool", caller.Tool,
		"session", sess.ID, "parent", sess.ParentID,
		"tool", sess.Tool, "group", sess.Group, "nest", nest,
		"launchDir", launchDir, "directoryReason", reason)
	_ = runtime.driver.SetLabel(sess.ID, sessionLabel(sess.Group, sess.Name))
	info := runtime.sessionInfo(sess, true, false)
	// sessionInfo prefers the live pane path, which is where a session has
	// got to. A diverted pane has not got anywhere yet -- the agent changes
	// directory on its first turn -- so the caller is told the directory it
	// asked for rather than the one the pane opened in.
	info.Directory = sess.Cwd
	info.AccountNote = strings.Join(slices.DeleteFunc([]string{providerNote, accountNote}, func(note string) bool { return note == "" }), "; ")
	return info, nil
}

// Withdraw undoes a spawn its caller no longer wants: the pane, the row and
// the status file go, as if the session had never been made. It is for a
// create_session the caller's CLI abandoned mid-launch -- the user pressed
// Esc while it ran -- which must not leave a live agent working on a task
// the user turned down. Only the spawner can withdraw a session, so this is
// never a way to delete someone else's.
func (s *Sessions) Withdraw(sessionID, targetID string) (err error) {
	defer start("sessioncmd.withdraw", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return err
	}
	defer runtime.store.Close()
	target, err := runtime.store.Get(targetID)
	if err != nil {
		return err
	}
	if target.SpawnedBy != sessionID {
		return fmt.Errorf("session %s was not spawned by %s", targetID, sessionID)
	}
	if runtime.driver.Exists(target.ID) {
		if err := runtime.driver.Kill(target.ID); err != nil {
			return err
		}
	}
	if err := runtime.store.Delete(target.ID); err != nil {
		return err
	}
	if err := hooks.NewManager(s.configDir).Remove(target.ID); err != nil {
		logging.Warn("could not clear a withdrawn spawn's status file", "session", target.ID, logging.Err(err))
	}
	// Create already told the extensions of the spawn; they hear it ended.
	sessionhooks.Killed(target, extension.KillByMCP, sessionID)
	logging.Info("spawn withdrawn after its call was cancelled", "caller", sessionID, "session", target.ID)
	return nil
}

// ErrRouteUnavailable distinguishes a held fan-out from a failed launch.
var ErrRouteUnavailable = errors.New("source route is unavailable")

func sourceLaunch(cfg config.Config, tool config.Tool, source store.Session, req extension.ProviderRequest) (provider, model, account string, err error) {
	// A routed fan-out asks the build's chooser before using a saved route.
	defaultTool := tool
	defaultTool.Provider = ""
	provider, model, fallbackFrom, err := providers.ForLaunch(cfg, source.Tool, defaultTool, "", "", "", req, nil)
	if err != nil || provider != "" {
		return provider, model, "", err
	}
	if fallbackFrom != "" {
		return "", "", "", fmt.Errorf("%w: %s", ErrRouteUnavailable, fallbackFrom)
	}
	if source.Provider == "" {
		return "", source.Model, source.Account, nil
	}
	if providers.Kept(source.Provider, req) == "" {
		return "", "", "", fmt.Errorf("%w: %s", ErrRouteUnavailable, source.Provider)
	}
	provider, model, _, err = providers.ForLaunch(cfg, source.Tool, tool, source.Provider, source.Model, "", req, nil)
	return provider, model, "", err
}

// inheritedLaunch is the provider and model a spawn that names no provider,
// model or account runs on: its caller's, when the child runs the caller's
// CLI, so a fan-out lands where its parent runs rather than on whatever the
// default would pick. The model is bare, as a replacement's is
// (prepareReplace), and a caller on the own login hands down provider None.
// It hands down nothing, leaving the default to decide, for another CLI
// (the caller's model and provider name things only its CLI knows), for a
// caller a ProviderKeeper took off its provider (FallbackFrom) or one its
// keeper no longer keeps, and for a provider the child's tool cannot run on.
func inheritedLaunch(cfg config.Config, caller store.Session, toolName string, tool config.Tool, id string) (provider, model string) {
	if toolName != caller.Tool {
		return "", ""
	}
	switch {
	case caller.Provider != "":
		req := extension.ProviderRequest{SessionID: id, ToolName: toolName, Reason: extension.LaunchSpawn}
		if providers.Kept(caller.Provider, req) == "" {
			return "", ""
		}
		if _, err := providers.Compatible(cfg, caller.Provider, toolName, tool); err != nil {
			return "", ""
		}
		return caller.Provider, strings.TrimPrefix(caller.Model, caller.Provider+"/")
	case caller.FallbackFrom != "":
		return "", ""
	}
	return providers.None, caller.Model
}

// spawner is the session a spawn is made for. A detached spawn with no
// calling session is the operator's own, made from their shell the way the
// board's new-session form makes one: a top-level row with nobody above it,
// so it needs no caller to file under, inherit from or answer to. It is told
// apart by the zero row and operator true, and has to name its tool and
// directory, since there is no caller to take either from.
func (r *runtime) spawner(sessionID string, opts CreateSessionOptions) (store.Session, bool, error) {
	if strings.TrimSpace(sessionID) == "" && opts.Nest != nil && !*opts.Nest {
		if strings.TrimSpace(opts.Directory) == "" {
			return store.Session{}, false, errors.New("a spawn from outside any session has no directory to inherit; name one")
		}
		return store.Session{}, true, nil
	}
	caller, err := r.caller(sessionID)
	return caller, false, err
}

// pinnedLaunch is where a spawn opens once its group's pin is applied to the
// launchDir it would otherwise open in. A directory asked for at or under the
// pin is already where the operator said work begins; starting it at the pin
// instead only leaves the agent to reach down into it, which is what raises
// the add-directory dialog. So only a defaulted directory (asked false) or
// one outside the pin is moved to the pin. No pin changes nothing.
func pinnedLaunch(launchDir, dir, pinned string, asked bool) string {
	if pinned == "" || (asked && insidePin(dir, pinned)) {
		return launchDir
	}
	// A worktree of the pinned repository is the same project the pin names,
	// checked out elsewhere; moving a spawn asked for inside it back to the
	// pin only leaves the agent to reach over, which is what raises the
	// add-directory dialog.
	if asked && insidePin(dir, launchDir) && sameRepository(launchDir, pinned) {
		return launchDir
	}
	return pinned
}

// sameRepository reports whether a and b are working trees of one repository,
// which share a git common directory.
func sameRepository(a, b string) bool {
	common := gitCommonDir(a)
	return common != "" && common == gitCommonDir(b)
}

// insidePin reports whether dir is pinned or lies beneath it, compared with
// symlinks resolved on both sides so a link into the pinned tree counts as
// the place it opens and a link out of it does not. A path that will not
// resolve is compared as written.
func insidePin(dir, pinned string) bool {
	return gitroot.Within(resolvedPath(dir), resolvedPath(pinned))
}

func resolvedPath(dir string) string {
	clean := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

// pinnedDirectory is where a session spawned into group has to start because
// a group at or above it pins its path: the operator's own word for where
// work under that heading begins, which is a directory they trust and whose
// project settings they want loaded. Empty when nothing is pinned, or when
// the pinned directory has gone, since opening no pane is worse than opening
// in the one that was asked for.
func (r *runtime) pinnedDirectory(group string) (string, error) {
	groups, err := r.store.Groups()
	if err != nil {
		return "", err
	}
	pinned := store.PinnedPath(groups, group)
	if pinned == "" {
		return "", nil
	}
	resolved, err := resolveTerminalDirectory(pinned)
	if err != nil {
		return "", nil
	}
	return resolved, nil
}

func agentToolNames(r *runtime) []string {
	names := make([]string, 0, len(r.cfg.Tools))
	for _, name := range r.cfg.ToolNames() {
		if !r.cfg.Tools[name].Shell {
			names = append(names, name)
		}
	}
	return names
}

type SendResult struct {
	MessageID     int64 `json:"message_id" jsonschema:"pass to message_status to check delivery or wait_for_session to wait on this receipt"`
	QueuePosition int   `json:"queue_position" jsonschema:"this message's place in the recipient's queue; 1 means it is next"`
	ManagerAwake  bool  `json:"manager_awake" jsonschema:"whether Gate Inbox is running to deliver it; a message queued while it is closed waits until it opens again"`
	// Held is why nothing will type this message in as things stand.
	// message_status computes the same sentence, but only for a sender that
	// thought to ask, and a send to a child on a dialog gives it no reason
	// to: it comes back with an id and a queue position like any other.
	Held string `json:"held,omitempty" jsonschema:"why nothing will type this message into the recipient as things stand, and what to do about it; empty means it is simply waiting for the agent to be at rest"`
	// Superseded counts the sender's own earlier messages this one replaced
	// in the queue: those on its subject, or all of them for an interrupt.
	Superseded int  `json:"superseded,omitempty" jsonschema:"how many earlier queued messages from this sender this one replaced: those on the same subject, or all of them for an interrupt"`
	Interrupt  bool `json:"interrupt,omitempty" jsonschema:"whether the recipient's running turn is stopped before the message is typed in"`
	// Relayed is a send the sender's role relays as the operator's words.
	// With no MessageID, the extension that launched the sender took it and
	// nothing was queued.
	Relayed bool `json:"relayed,omitempty" jsonschema:"whether this was relayed as the operator's words; with no message_id, nothing was queued and there is nothing to track"`
	// Handled is what the build's extensions made of an operator's send,
	// told in the sending process so the sender learns it with no board
	// running. The message is queued and delivered all the same.
	Handled []extension.OperatorSendResult `json:"handled,omitempty" jsonschema:"what the build's extensions made of an operator's send, each under its extension's id; the message is queued and delivered either way"`
	// Attestation is the nonce of the relay attestation attached to the
	// message, set only for a send with relay_question.
	// Restored is what the send did to bring the sender's archived or dead
	// child back so it could take the message.
	Restored    string `json:"restored,omitempty" jsonschema:"what the send did first to reach your own child: restored it from the archive, revived it on its conversation, or both; empty when it was already running"`
	Attestation string `json:"attestation,omitempty" jsonschema:"nonce of the relay attestation attached to this message: your user's answer, verified in your own transcript, which the child's hook spends once"`
}

// maxMessageBytes bounds one message. An instruction to another agent is
// prose; the queue and rate caps count messages, and this is what keeps one
// of them from being a file paste that fills the recipient's prompt.
const maxMessageBytes = 8000

// maxBoardMessageBytes bounds one message from a board extension. An
// extension is no agent writing prose, and what it hands a session -- what
// a board extension gathered for a session to act on -- has to arrive whole,
// where a pointer to a file would be a second step the agent may not take.
// It is extension.MaxMessageBytes.
const maxBoardMessageBytes = extension.MaxMessageBytes

// maxSubjectBytes bounds the supersession key. It names what a message is
// about so a later one can replace it; a sender that puts the message in it
// supersedes nothing, since no second send would ever match.
const maxSubjectBytes = 200

// Send queues a message for another agent. It is deliberately not typed
// into the pane here: several tools keep their input line drawn under an
// approval dialog, so a message sent the moment it is written would answer
// that dialog. The manager's poller types it in once the target can read it:
// at rest, or mid-turn for a tool that queues typed input (config.TypeAhead).
// With interrupt, the poller first stops the recipient's running turn with
// its tool's interrupt_keys, so the message is the next turn rather than
// something read after the step in hand.
func (s *Sessions) Send(sessionID, targetID, message, subject string, interrupt bool) (SendResult, error) {
	return s.send(sessionID, targetID, message, subject, false, interrupt, 0)
}

// SendReply queues an agent reply linked to one message it received from targetID.
func (s *Sessions) SendReply(sessionID, targetID, message, subject string, interrupt bool, inReplyTo int64) (SendResult, error) {
	if inReplyTo <= 0 {
		return SendResult{}, store.ErrInvalidReplyTo
	}
	return s.send(sessionID, targetID, message, subject, false, interrupt, inReplyTo)
}

// SendAsHuman queues a message as the operator's own words, delivered without
// the cross-session envelope, which is what the TUI's send has always done and
// the CLI's could not say.
//
// The caller session is optional here: a person sends from their own terminal,
// which carries no session id, and requiring one is what made a human's message
// arrive under whatever worker's id their shell happened to hold.
func (s *Sessions) SendAsHuman(sessionID, targetID, message, subject string, interrupt bool) (SendResult, error) {
	return s.send(sessionID, targetID, message, subject, true, interrupt, 0)
}

func (s *Sessions) send(sessionID, targetID, message, subject string, asHuman, interrupt bool, inReplyTo int64) (result SendResult, err error) {
	// The message is queued rather than typed, so what this costs is the
	// store and the checks around it. Its length is on the span because a
	// large one is a real cost here; its text is not, because it is one
	// agent's words to another.
	op := start("sessioncmd.send", sessionAttr(targetID))
	defer func() {
		op.done(&err,
			tracing.Attr{Key: "message.bytes", Value: len(message)},
			tracing.Attr{Key: "as_human", Value: asHuman})
	}()
	message, subject, err = checkMessage(message, subject, maxMessageBytes)
	if err != nil {
		return SendResult{}, err
	}
	runtime, err := s.open()
	if err != nil {
		return SendResult{}, err
	}
	defer runtime.store.Close()
	var caller store.Session
	if !asHuman || sessionID != "" {
		if caller, err = runtime.caller(sessionID); err != nil {
			return SendResult{}, err
		}
	}
	from := sender{callerID: caller.ID, id: caller.ID, name: caller.Name}
	// Refuse retired recipients before a send can wake or restore them.
	target, err := runtime.addressee(from, targetID, interrupt)
	if err != nil {
		return SendResult{}, err
	}
	// The row id from here on: the wake and restore paths look the target up
	// by it, and a conversation id would find no hibernated row to wake.
	targetID = target.ID
	if inReplyTo != 0 {
		if err := runtime.store.CheckReplyTo(inReplyTo, from.id, target.ID); err != nil {
			return SendResult{}, err
		}
	}
	// A helper an extension launched to speak for the operator -- one
	// holding a question for them, say -- writing to the session it was
	// filed under. What it sends is the operator's answer, not its own
	// words, so it goes as the operator's, once the extension has vetted
	// it; an answer that was for the extension alone queues nothing. The
	// target is resolved here behind the checks enqueue runs, so a send
	// refused there is refused before the extension sees it. Such a helper
	// claiming the operator's words outright is relayed the same way: its
	// flag does not get it past the extension's vetting.
	isRelay := false
	if sessionhooks.Role(caller.Role).RelayToParent {
		var spec extension.RoleSpec
		if spec, isRelay = relayed(caller, target); isRelay {
			if inReplyTo != 0 {
				return SendResult{}, errors.New("in_reply_to_message_id requires a reply in your own session's voice")
			}
			deliver, err := s.relay(runtime, spec, caller, target, message)
			if err != nil {
				return SendResult{}, err
			}
			if deliver == "" {
				return SendResult{Relayed: true}, nil
			}
			message, asHuman = deliver, true
		}
	}
	switch {
	case isRelay:
		from.id, from.name = store.RelayedHumanSenderID, ""
	case asHuman:
		from.id, from.name = store.HumanSenderID, ""
	}
	// A hibernated target wakes for any sender, the operator included: the
	// message is what it was resting until.
	restored, err := s.wakeForSend(runtime, targetID)
	if err != nil {
		return SendResult{}, err
	}
	if !asHuman && restored == "" {
		if restored, err = s.restoreForSend(runtime, caller, targetID); err != nil {
			return SendResult{}, err
		}
	}
	result, err = runtime.enqueue(from, targetID, message, subject, interrupt, inReplyTo)
	if err != nil {
		return SendResult{}, err
	}
	result.Restored = restored
	result.Relayed = isRelay
	if !asHuman || isRelay {
		return result, nil
	}
	// The extensions hear the operator's line here, where the sender is
	// still waiting, as well as from a running board once it is typed in:
	// this is the half that works with no board, and the only one that can
	// answer the sender.
	target, err = runtime.agent(targetID)
	if err != nil {
		logging.Info("could not tell the extensions of an operator's send",
			"session", targetID, "message", result.MessageID, logging.Err(err))
		return result, nil
	}
	result.Handled = sessionhooks.OperatorSent(target, result.MessageID, message, subject, interrupt, time.Now())
	return result, nil
}

// checkMessage trims a message and its subject and holds the message to
// limit bytes, and the subject to the size every sender is held to.
func checkMessage(message, subject string, limit int) (string, string, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return "", "", errors.New("message is empty")
	}
	if len(message) > limit {
		return "", "", tooLarge(fmt.Sprintf("message is %d bytes, over the %d byte limit; shorten it to the instruction and point the agent at a file or a task for the detail", len(message), limit))
	}
	subject = strings.TrimSpace(subject)
	if err := checkSubject(subject); err != nil {
		return "", "", err
	}
	return message, subject, nil
}

// checkSubject validates the label on an agent's message. Only the board can
// use child-rest labels because reading a finished child can retire those notices.
func checkSubject(subject string) error {
	if len(subject) > maxSubjectBytes {
		return fmt.Errorf("subject is %d bytes, over the %d byte limit; it is a label for what the message is about, not the message", len(subject), maxSubjectBytes)
	}
	if store.ChildRestNotice(subject) {
		return fmt.Errorf("subject %q is reserved for the board's own child-rest notices; pick another label", subject)
	}
	return nil
}

// tooLarge is a message over its sender's limit. It reads as its own text,
// which a session's tool call shows as it always has, and is
// extension.ErrMessageTooLarge to a caller that asks.
type tooLarge string

func (e tooLarge) Error() string { return string(e) }

func (e tooLarge) Is(target error) bool { return target == extension.ErrMessageTooLarge }

// sender is who a queued message is from. callerID is the session sending,
// empty for a person at a shell or for the board; id and name are what the
// message is queued under.
type sender struct {
	callerID string
	id, name string
}

// enqueue queues message for targetID from from, behind the checks every
// sender's message passes.
func (r *runtime) enqueue(from sender, targetID, message, subject string, interrupt bool, inReplyTo int64) (SendResult, error) {
	target, err := r.addressee(from, targetID, interrupt)
	if err != nil {
		return SendResult{}, err
	}
	if err := r.reach(target); err != nil {
		return SendResult{}, err
	}
	now := time.Now()
	if err := r.deliverable(target); err != nil {
		return SendResult{}, err
	}
	id, superseded, err := r.store.Enqueue(store.InboxMessage{
		SessionID:          target.ID,
		SenderID:           from.id,
		SenderName:         from.name,
		Body:               message,
		Fingerprint:        textfmt.Fingerprint(message),
		Subject:            subject,
		Interrupt:          interrupt,
		ReplacesQueue:      interrupt,
		SentAt:             now,
		InReplyToMessageID: inReplyTo,
	}, store.DefaultInboxLimits)
	if err != nil {
		return SendResult{}, err
	}
	// Keep the sender-wide acknowledgement used by message_status. A person
	// sending from their own terminal has no inbox of their own to clear.
	if from.callerID != "" {
		if err := r.store.MarkRead(from.callerID, target.ID, now); err != nil {
			return SendResult{}, err
		}
	}
	// An interrupt goes in ahead of what was queued before it, so its place
	// is not the queue's length.
	queued, err := r.store.QueuePosition(target.ID, id)
	if err != nil {
		return SendResult{}, err
	}
	awake, err := r.managerAwake(now)
	if err != nil {
		return SendResult{}, err
	}
	// The same gate the poller runs, run once here so the sender learns from
	// the send itself. A hold is not a failure -- the message stays queued
	// and lands when the recipient is at rest -- so it rides the result
	// rather than an error, and a capture that will not read leaves the
	// send reported rather than failed.
	held, heldErr := r.heldReason(target.ID)
	if heldErr != nil {
		logging.Info("could not tell a sender why its message is held",
			"session", target.ID, "message", id, logging.Err(heldErr))
	}
	return SendResult{
		MessageID:     id,
		QueuePosition: queued,
		ManagerAwake:  awake,
		Held:          held,
		Superseded:    superseded,
		Interrupt:     interrupt,
	}, nil
}

// addressee resolves targetID for a message from from, refusing the sends
// no sender may make whatever the message says.
func (r *runtime) addressee(from sender, targetID string, interrupt bool) (store.Session, error) {
	target, err := r.agent(targetID)
	if err != nil {
		return store.Session{}, err
	}
	if target.ReplacedBy != "" {
		return store.Session{}, fmt.Errorf("session %s was replaced by %s; send to its successor", target.ID, target.ReplacedBy)
	}
	if from.callerID != "" && target.ID == from.callerID {
		return store.Session{}, errors.New("a session cannot message itself")
	}
	// Refused up front rather than queued: without keys the poller has no way
	// to stop the turn, and a message that silently arrived late would be the
	// very thing the sender asked to avoid.
	if interrupt && len(r.cfg.Tools[target.Tool].InterruptKeys) == 0 {
		return store.Session{}, fmt.Errorf("session %s runs %s, which has no interrupt_keys configured, so there is no safe way to stop its turn; send without interrupt and it is typed in as soon as the session can read it", target.ID, target.Tool)
	}
	return target, nil
}

// MessageStatus reports what happened to a message this session sent, or one
// sent to a session it spawned.
func (s *Sessions) MessageStatus(sessionID string, messageID int64) (MessageState, error) {
	runtime, err := s.open()
	if err != nil {
		return MessageState{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return MessageState{}, err
	}
	msg, err := runtime.store.Message(messageID, caller.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return MessageState{}, fmt.Errorf("message %d was not sent by this session or to a session it spawned, or has aged out of the log", messageID)
	}
	if err != nil {
		return MessageState{}, err
	}
	state, err := runtime.messageState(msg, caller.ID, runtime.heldReason)
	if err == nil && state.State == "delivered" && !msg.ReadAt.IsZero() {
		state.State = "answered"
	}
	// The sender wrote the body and holds it already; handing it back cost
	// a status check about 1.5 KB. A spawner checking a message someone
	// else sent its child has not seen it, so it still gets the text.
	if msg.SenderID == caller.ID {
		state.Body = ""
	}
	return state, err
}

// held reads why a queued message's recipient is holding it; see heldReason.
func (runtime *runtime) messageState(msg store.InboxMessage, callerID string, held func(string) (string, error)) (MessageState, error) {
	state := MessageState{
		MessageID: msg.ID,
		SessionID: msg.SessionID,
		Body:      msg.Body,
		Interrupt: msg.Interrupt,
	}
	switch {
	// Supersession stamps the delivery column too, so it is read before it,
	// and before the drop it is not: this message left the queue because the
	// sender replaced it, which is the one exit that is not a loss.
	case msg.SupersededBy != 0:
		state.State = "superseded"
		replacer := "you"
		if msg.SenderID != callerID {
			replacer = "its sender"
		}
		state.Reason = fmt.Sprintf("%s replaced it with message %d (same subject, or an interrupt) before it was typed in; that message is the one the agent reads", replacer, msg.SupersededBy)
	// A drop stamps the delivery column as well, so that a message nothing
	// will ever type leaves the queue, and is read first for that reason.
	case !msg.DroppedAt.IsZero() && msg.DropReason == store.DropRecipientEnded:
		state.State = "dropped"
		state.Reason = fmt.Sprintf("%s: session %s ended before it was typed in, and nothing will deliver it now; revive it with %s and send it again if it is still needed",
			store.DropRecipientEnded, msg.SessionID, runtime.words.Revive)
	case !msg.DroppedAt.IsZero():
		state.State = "dropped"
		state.Reason = "Gate Inbox could not type it into the pane, and never retries a message; send it again"
	case !msg.DeliveredAt.IsZero():
		state.State = "delivered"
		state.DeliveredAt = msg.DeliveredAt.Format(time.RFC3339)
	default:
		state.State = "queued"
		reason, err := held(msg.SessionID)
		if err != nil {
			return MessageState{}, err
		}
		if reason != "" {
			state.State = "held"
			state.Reason = reason
		}
	}
	return state, nil
}

// heldReason names why a queued message is not moving when the recipient is
// what stops it: a session the manager no longer visits, or a screen the
// delivery gate refuses. The gate is the poller's own, run here against the
// recipient's current pane, so a sender is never promised a hold the manager
// does not keep. A recipient merely mid-turn is not held: that clears itself.
func (r *runtime) heldReason(sessionID string) (string, error) {
	target, err := r.store.Get(sessionID)
	if err != nil {
		return "", err
	}
	if target.Archived {
		return fmt.Sprintf("session %s is archived, so Gate Inbox no longer polls it and nothing will type this in; restore it with %s", sessionID, r.words.Restore), nil
	}
	if err := r.reach(target); err != nil {
		return "", err
	}
	if !r.driver.Exists(target.ID) {
		return fmt.Sprintf("session %s is not running, so nothing will type this in; revive it with %s", sessionID, r.words.Revive), nil
	}
	// A tool block deleted after the message was queued leaves the reader
	// with nothing to judge readiness by, so the poller never types it in.
	if r.cfg.Tools[target.Tool].ActivityCutoff == "" {
		return fmt.Sprintf("tool %q declares no activity_cutoff, so Gate Inbox cannot tell when %s is ready and nothing will type this in; add one to config.toml", target.Tool, sessionID), nil
	}
	// The poller types into a resting session, and an errored one is not
	// resting: it is showing whatever stopped it, often a limit its agent
	// cannot clear on its own.
	if target.Status == status.Errored {
		return fmt.Sprintf("session %s is errored, so nothing will type this in until it recovers; read its screen with %s", sessionID, r.words.Read), nil
	}
	pane, err := r.driver.CapturePane(target.ID)
	if err != nil {
		return "", err
	}
	engine, err := status.NewEngine(r.cfg)
	if err != nil {
		return "", err
	}
	clean := ansi.Strip(pane)
	if engine.TypingHold(target.Tool, clean) == status.Waiting || r.hookDialog(target) {
		return fmt.Sprintf("session %s is sitting on a dialog, and nothing is typed into a session while one is on its screen; read that screen and answer it, or %s cancels it without answering", sessionID, r.words.Dismiss), nil
	}
	// The same two reads the poller makes before it pastes. A person's
	// draft is a hold that clears when they submit or clear it, which can
	// be a while; a keystroke a moment ago clears on its own.
	if at, err := r.driver.SessionInputAt(target.ID); err == nil && !at.IsZero() && time.Since(at) < status.OperatorQuiet {
		return fmt.Sprintf("someone is typing in session %s right now; it is typed in once they have paused", sessionID), nil
	}
	if caretX, caretY, err := r.driver.Cursor(target.ID); err == nil && engine.DraftInComposer(target.Tool, clean, caretX, caretY) {
		return fmt.Sprintf("someone has text written at session %s's prompt, and delivery would submit it with this message; it is typed in once that prompt is empty", sessionID), nil
	}
	return "", nil
}

type MessageState struct {
	MessageID   int64  `json:"message_id"`
	SessionID   string `json:"session_id" jsonschema:"session the message was addressed to"`
	Body        string `json:"body,omitempty" jsonschema:"omitted when you sent it"`
	State       string `json:"state" jsonschema:"queued (waiting for the agent to be at rest), superseded (a later message from you on the same subject, or an interrupt, replaced it), held (nothing will type it in as things stand: the recipient is sitting on a dialog, has a person typing or a draft at its prompt, is archived or not running, and reason says which), delivered (typed into its prompt), dropped (it never reached the prompt and is not retried; reason starts 'recipient ended' when the session it was sent to ended first), or answered (it has since messaged back)"`
	DeliveredAt string `json:"delivered_at,omitempty" jsonschema:"RFC3339 time the message reached the prompt"`
	Reason      string `json:"reason,omitempty" jsonschema:"why the message is in that state, and what to do about it"`
	Interrupt   bool   `json:"interrupt,omitempty" jsonschema:"sent with interrupt: the recipient's running turn is stopped before it is typed in, unless a dialog is showing"`
}

// managerAwake reports whether a manager has polled recently enough to
// still be delivering. Queued messages only move while it runs.
func (r *runtime) managerAwake(now time.Time) (bool, error) {
	return r.store.ManagerAwake(now, r.cfg.PollInterval.Duration)
}

const (
	ReadPaneView   = "pane"
	ReadDeltaView  = "delta"
	ReadDigestView = "digest"
)

type ReadOptions struct {
	View        string
	Since       string
	ApprovalRef string
}

// Read preserves the cursor-driven view used by the CLI: a pane on the
// first read, then a delta when the caller supplies a cursor.
func (s *Sessions) Read(sessionID, targetID, since string) (SessionScreen, error) {
	return s.ReadWithOptions(sessionID, targetID, ReadOptions{Since: since})
}

func (s *Sessions) ReadWithApproval(sessionID, targetID, since, approvalRef string) (SessionScreen, error) {
	return s.ReadWithOptions(sessionID, targetID, ReadOptions{Since: since, ApprovalRef: approvalRef})
}

// ReadWithOptions reads a session's digest and the requested view. A delta
// falls back to a pane when the transcript is unavailable. A digest uses
// the live pane for dialog detection, and also works without a saved pane.
func (s *Sessions) ReadWithOptions(sessionID, targetID string, opts ReadOptions) (screen SessionScreen, err error) {
	defer start("sessioncmd.read", sessionAttr(targetID)).done(&err)
	if opts, err = readView(opts); err != nil {
		return SessionScreen{}, err
	}
	runtime, err := s.open()
	if err != nil {
		return SessionScreen{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return SessionScreen{}, err
	}
	target, err := runtime.agent(targetID)
	if err != nil {
		return SessionScreen{}, err
	}
	if err := runtime.reach(target); err != nil {
		return SessionScreen{}, err
	}
	info := runtime.sessionInfo(target, runtime.driver.Exists(target.ID), target.ID == sessionID)
	info.Status = runtime.restingStatus(target.ID, target.Status)
	screen, err = s.readScreen(runtime, caller, target, info, opts)
	if err == nil {
		noteSpawnerRead(runtime, caller.ID, target)
	}
	return screen, err
}

// readView settles which view a read asked for: a pane unless it passed a
// cursor, and never a cursor with a view that takes none.
func readView(opts ReadOptions) (ReadOptions, error) {
	switch opts.View {
	case "":
		opts.View = ReadPaneView
		if opts.Since != "" {
			opts.View = ReadDeltaView
		}
	case ReadPaneView, ReadDigestView:
		opts.Since = ""
	case ReadDeltaView:
		if opts.Since == "" {
			return ReadOptions{}, errors.New("view delta requires since, a cursor from a previous read")
		}
	default:
		return ReadOptions{}, fmt.Errorf("unknown read view %q; valid views are pane, delta and digest", opts.View)
	}
	return opts, nil
}

// readScreen gathers the output and digest without recording that the
// caller saw it. A wait uses this only for the session that decided it.
func (s *Sessions) readScreen(r *runtime, caller, target store.Session, info Session, opts ReadOptions) (SessionScreen, error) {
	var raw string
	var err error
	captureAt := time.Now()
	switch {
	case info.Running:
		raw, err = r.driver.CapturePane(target.ID)
	case opts.View != ReadDigestView:
		raw, err = r.store.Snapshot(target.ID)
	}
	if err != nil && opts.ApprovalRef == "" {
		return SessionScreen{}, err
	}
	captured := info.Running && err == nil
	pane := strings.TrimRight(ansi.Strip(raw), "\r\n")
	cursor, delta, note, readable := s.readDelta(target, opts.Since, r.cfg.Tools)
	screen := SessionScreen{
		Session: info,
		Cursor:  cursor,
		Digest:  r.digest(target, pane, info.Running, delta),
	}
	onBoard := operatorAnswers(r.cfg.Delivery, caller, target)
	if captured {
		if reading, ok := dialog.ReadQuestions(target.Tool, raw, s.asked(target)); ok {
			screen.Digest.withQuestions(reading.Questions)
		}
		screen.Digest.RelayAsk = s.relayAskOn(target, caller.Tool, raw)
		if next, onReview := s.submitPageNext(target, raw); onReview {
			screen.Digest.Next = next
		} else if onBoard && (screen.Digest.RelayAsk != nil || target.Status == status.Waiting) {
			// The board queues every waiting child, including one whose dialog
			// yields no relay input.
			screen.Digest.RelayAsk = nil
			screen.Digest.Next = operatorAnswersNext(target.ID)
		}
	}
	var native *relayask.NativeApproval
	if captured && !target.Archived && target.Tool == "codex" {
		engine, err := status.NewEngine(r.cfg)
		if err != nil {
			return SessionScreen{}, err
		}
		native, err = relayask.ObserveNative(r.store, target, engine, raw, captureAt)
		if err != nil {
			return SessionScreen{}, err
		}
	}
	// A three-choice prompt is observed too, so the board can open it, but a
	// Codex parent still relays that one through relay_ask: handing it the
	// operator action as well would ask for the same approval twice.
	if _, operatorOnly := relayask.NativeScreen(target.Tool, raw); caller.Tool == "codex" && operatorOnly && !onBoard {
		screen.Digest.NativeApproval = native
	}
	if _, isApproval := relayask.ApprovalScreen(target.Tool, raw); isApproval {
		pane = logging.ScrubWrapped(pane)
		screen.Digest.Question = logging.ScrubWrapped(screen.Digest.Question)
	}
	if opts.ApprovalRef != "" {
		outcome, err := relayask.NativeResult(r.store, target, opts.ApprovalRef, native)
		if err != nil {
			return SessionScreen{}, err
		}
		screen.Digest.ApprovalOutcome = &outcome
	}
	screen.Digest.AutoAllowed = piauto.Recent(hooks.NewManager(s.configDir).StatusFile(target.ID), autoAllowedShown)
	switch {
	case opts.View == ReadDigestView:
		screen.Mode = ReadDigestView
		if !readable {
			screen.Degraded = note
		}
	case opts.View == ReadDeltaView && readable:
		screen.Mode, screen.Output, screen.Degraded = ReadDeltaView, renderDelta(delta), note
	default:
		if !info.Running && pane == "" && opts.ApprovalRef == "" {
			return SessionScreen{}, fmt.Errorf("session %s is not running and has no captured screen", target.ID)
		}
		screen.Mode, screen.Output = ReadPaneView, pane
		if opts.View == ReadDeltaView {
			screen.Degraded = note
		}
	}
	return screen, nil
}

// Get reports one agent session the way List reports it, without reading
// its pane.
func (s *Sessions) Get(sessionID, targetID string) (got Session, err error) {
	defer start("sessioncmd.get", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return Session{}, err
	}
	target, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if err := runtime.reach(target); err != nil {
		return Session{}, err
	}
	got = runtime.currentInfo(target, target.ID == sessionID)
	got.Status = runtime.restingStatus(target.ID, got.Status)
	return got, nil
}

// Kill stops a session's pane and leaves its row dead, keeping the last
// screen so the manager can still show it and a revive can resume the
// conversation it held. via is the path the kill came through; once the
// pane is gone the build's kill observers hear of it, here in the killing
// process.
func (s *Sessions) Kill(sessionID, targetID string, via extension.KillSource) (Session, error) {
	return s.kill(sessionID, targetID, false, via)
}

// KillOrEndTerminal is Kill that also ends a terminal nested under an agent
// session: the caller's own, or one it could kill, which Kill allows for any
// agent but itself. The terminal's row is left dead as Kill leaves an
// agent's. It is for an extension ending a tree of sessions, terminals among
// them, from whichever session asked; kill_session keeps refusing
// terminals, whose tool is close_terminal. A terminal's end is not told
// to the kill observers, which hear of agent sessions.
func (s *Sessions) KillOrEndTerminal(sessionID, targetID string, via extension.KillSource) (Session, error) {
	return s.kill(sessionID, targetID, true, via)
}

func (s *Sessions) kill(sessionID, targetID string, terminals bool, via extension.KillSource) (killed Session, err error) {
	defer start("sessioncmd.kill", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return Session{}, err
	}
	var target store.Session
	if terminals {
		target, err = runtime.killable(targetID, runtime.nestedUnderAgent)
	} else {
		target, err = runtime.agent(targetID)
	}
	if err != nil {
		return Session{}, err
	}
	if target.ID == sessionID {
		return Session{}, errors.New("a session cannot kill itself")
	}
	// A kill names its session, so an adopted pane ends here as a started
	// one does, the agent in it included.
	if err := runtime.reach(target); err != nil {
		return Session{}, err
	}
	return s.stopSession(runtime, target, via, sessionID, killFor(runtime, target.ID))
}

// sessionClosed runs the operator's close command for a session closed for
// good; tests replace it.
var sessionClosed = closecmd.Closed

func (s *Sessions) stopSession(runtime *runtime, target store.Session, via extension.KillSource, by string, kill func(string) error) (Session, error) {
	// A kill is an end the operator chose, so a hibernated row stops being
	// one and its held queue is resolved like any ended session's.
	if err := runtime.store.RemoveHibernated([]string{target.ID}); err != nil {
		return Session{}, err
	}
	pane, _ := runtime.driver.CapturePane(target.ID)
	released, err := s.killSessionBy(runtime, target, pane, kill)
	if err != nil {
		return Session{}, err
	}
	if _, err := runtime.store.ResolveEndedRecipient(target.ID, time.Now(), runtime.cfg.Delivery.ReportsDeliveryFailures()); err != nil {
		return Session{}, err
	}
	target.Status = status.Dead
	if !runtime.cfg.Tools[target.Tool].Shell {
		sessionhooks.Killed(target, via, by)
	}
	// Every caller here is a close: kill_session, the board's kill, and a
	// stop. A restart or a migration ends its pane through endSession.
	sessionClosed(runtime.cfg, closecmd.ReasonKilled, target)
	info := runtime.sessionInfo(target, false, false)
	info.ReleasedTasks = released
	return info, nil
}

// Revive relaunches a dead session under its old id, keeping its name,
// group and history, and resuming the conversation it held where the tool
// can.
func (s *Sessions) Revive(sessionID, targetID string) (revived Session, err error) {
	// Relaunches a CLI and resumes its conversation, which is a process and
	// whatever that CLI does to read its own history back.
	defer start("sessioncmd.revive", sessionAttr(targetID)).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	if _, err := runtime.caller(sessionID); err != nil {
		return Session{}, err
	}
	target, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	return s.reviveRow(runtime, target)
}

// reviveRow is Revive for a row already resolved, on a runtime the caller
// holds open.
func (s *Sessions) reviveRow(runtime *runtime, target store.Session) (Session, error) {
	// A live adopted pane is not gi_<id>, so without reaching it this would
	// launch a second agent on the conversation the first is still holding.
	if err := runtime.reach(target); err != nil {
		return Session{}, err
	}
	if runtime.driver.Exists(target.ID) {
		return Session{}, fmt.Errorf("session %s is still running; revive only applies to dead sessions", target.ID)
	}
	slot, err := s.pace(runtime, target.ID, true)
	if err != nil {
		return Session{}, err
	}
	var notes relaunchNotes
	tool, err := s.relaunchWarning(runtime, target, "", slot, notes.add)
	if err != nil {
		return Session{}, err
	}
	target.Status = tool.DefaultStatus
	// The relaunch may have moved the session (off its provider, off an
	// account its CLI no longer takes or whose credential cannot be had) and
	// saved that to the row: report where it now runs, not where it ran.
	target = notes.where(runtime, target)
	info := runtime.sessionInfo(target, true, false)
	info.AccountNote = notes.String()
	return info, nil
}

// Archive files a session out of the active list, or restores it. Archiving
// a running session ends it, the way the board's own archive does: the last
// screen is captured first so an archived row still shows one, and the row
// comes back with revive_session.
//
// It ends the agent because the alternative leaked one. Archiving is the
// documented way an agent files its own finished spawns away, so a
// non-destructive archive left a process per spawn running against a row
// nobody was watching -- a fleet's worth of them, holding their memory for
// days, invisible on the active list. The board path has always killed;
// only this one did not, so the same verb meant two different things
// depending on who called it.
//
// Archiving takes the target's fan-out with it, every session it spawned at
// any depth, for the same reason: a parent filed away leaves nobody to steer
// the children still under it. Restoring brings back the target alone.
func (s *Sessions) Archive(sessionID, targetID string, archived bool) (filed Session, err error) {
	// Archiving a running session also ends it, so this is two commands wide
	// depending on the flag; the flag is on the span for that reason.
	defer start("sessioncmd.archive", sessionAttr(targetID),
		tracing.Attr{Key: "archived", Value: archived}).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return Session{}, err
	}
	runtime.archiveWhy = "archived by session " + whoLabel(caller) + " through archive_session"
	return s.archive(runtime, sessionID, targetID, archived)
}

// OperatorArchive is Archive run from the operator's own shell, the
// command-line form of the board's archive key, so there is no calling
// session to spare. Only the CLI calls it, and only from a shell no agent
// runs in (see runArchive). The MCP server and the extension host call
// Archive instead, so a caller they cannot name is refused rather than
// treated as the operator.
func (s *Sessions) OperatorArchive(targetID string, archived bool) (filed Session, err error) {
	defer start("sessioncmd.operator.archive", sessionAttr(targetID),
		tracing.Attr{Key: "archived", Value: archived}).done(&err)
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	runtime.archiveWhy = "archived from the operator's shell with gate-inbox archive"
	return s.archive(runtime, "", targetID, archived)
}

// archive files targetID away, or restores it, for callerID: the calling
// session, or "" for the operator, who has no session to spare.
func (s *Sessions) archive(runtime *runtime, callerID, targetID string, archived bool) (Session, error) {
	target, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if target.ID == callerID && archived {
		return Session{}, errors.New("a session cannot archive itself")
	}
	// Archiving by id is how a pane the manager adopted is ended, so the one
	// named is reached and its pane ends with it, as Kill ends it. Only the
	// row named: a descendant filed with it is never reached here, so an
	// adopted pane is not ended on the strength of somebody else's id.
	if err := runtime.reach(target); err != nil {
		return Session{}, err
	}
	below := 0
	if archived {
		if below, err = s.fileDescendants(runtime, target, callerID); err != nil {
			return Session{}, err
		}
	}
	filed, err := s.file(runtime, target, archived)
	if err != nil {
		return Session{}, err
	}
	filed.ReleasedTasks += below
	return filed, nil
}

// file archives or restores target, ending it first when an archive finds it
// running. An archive hands back the target's task claims, counted in the
// result's ReleasedTasks; a restore leaves them released.
func (s *Sessions) file(runtime *runtime, target store.Session, archived bool) (Session, error) {
	running := runtime.driver.Exists(target.ID)
	ended := false
	if archived && running {
		// endSessionWith is what kill and park share: it snapshots the screen,
		// ends the pane, and clears the hook status file a revived session
		// would otherwise read its status from.
		pane, _ := runtime.driver.CapturePane(target.ID)
		if err := s.endSessionWith(runtime, target, pane, store.EndArchived); err != nil {
			return Session{}, err
		}
		if _, err := runtime.store.ResolveEndedRecipient(target.ID, time.Now(), runtime.cfg.Delivery.ReportsDeliveryFailures()); err != nil {
			return Session{}, err
		}
		target.Status = status.Dead
		running, ended = false, true
	}
	released := 0
	if archived {
		var err error
		if err = runtime.store.RemoveHibernated([]string{target.ID}); err != nil {
			return Session{}, err
		}
		if released, err = runtime.store.ArchiveSession(target.ID); err != nil {
			return Session{}, err
		}
		recordArchiveWhy(runtime, target.ID, runtime.archiveWhy)
		// A row filed away already dead (hibernated, or a pane that went
		// earlier) was still holding its queue for a revive nobody will now
		// ask for. Its senders read the drop in message_status; a notice
		// would wake them for news they did not wait on.
		if !ended {
			if _, err := runtime.store.ResolveEndedRecipient(target.ID, time.Now(), false); err != nil {
				return Session{}, err
			}
		}
		sessionClosed(runtime.cfg, closecmd.ReasonArchived, target)
	} else if err := runtime.store.SetArchived(target.ID, false); err != nil {
		return Session{}, err
	}
	target.Archived = archived
	info := runtime.sessionInfo(target, running, false)
	info.ReleasedTasks = released
	return info, nil
}

// whoLabel names sess for a reason a person reads: its name and id, or
// the id alone when it has no name.
func whoLabel(sess store.Session) string {
	if sess.Name == "" {
		return sess.ID
	}
	return sess.Name + " (" + sess.ID + ")"
}

// recordArchiveWhy records why id was just archived, when there is a reason
// to record. The archive stands without it, so a failure here only costs the
// board its explanation and is logged rather than returned.
func recordArchiveWhy(runtime *runtime, id, why string) {
	if why == "" {
		return
	}
	if err := runtime.store.RecordArchiveReason([]string{id}, why); err != nil {
		logging.Warn("archive reason not recorded", "session", id, logging.Err(err))
	}
}
