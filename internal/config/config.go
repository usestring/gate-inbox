// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/inbox"
	"github.com/usestring/gate-inbox/internal/mergegate"
	"github.com/usestring/gate-inbox/internal/netwatch"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/sessioncost"
	"github.com/usestring/gate-inbox/internal/tracing"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// defaultNameSweepPace paces the bulk rename sweep. Slow enough that a
// board of ninety agents wakes up over minutes rather than all at once.
const defaultNameSweepPace = 3 * time.Second

// defaultStaleStatusAfter is how long a working or starting label may sit
// over a screen that has not changed before the board calls it stale. Far
// past any turn that is actually running: a turn that long still paints.
const defaultStaleStatusAfter = 2 * time.Hour

// defaultChildAutoArchive is how long a finished child that never reported
// back stays on the list.
const defaultChildAutoArchive = 30 * time.Minute

// defaultFinishedChildGrace is how long a finished child whose spawner has
// taken in the finish stays on the list, so the spawner can still send it a
// follow-up.
const defaultFinishedChildGrace = 10 * time.Minute

type Rule struct {
	State   string `toml:"state"`
	Pattern string `toml:"pattern"`
}

type Tool struct {
	Command string `toml:"command"`
	// Shell marks a block that opens a plain shell rather than an agent
	// CLI: it is what T spawns, it stays out of the CLI pickers, and the
	// keys that write into a pane refuse it, since a sentence typed at a
	// shell is a command. Never inferred, so a tool block only means this
	// when its author said so.
	Shell         bool   `toml:"shell"`
	ReviveCommand string `toml:"revive_command"`
	PromptFlag    string `toml:"prompt_flag"`
	PromptMode    string `toml:"prompt_mode"`
	// TypedPromptPrefixes are openings the CLI reads as something other than
	// a prompt when they lead an argument: pi takes "@file" as an attachment
	// and "-x" as an option. A launch prompt starting with one is typed into
	// the pane, as prompt_mode "send" does, instead of riding the command line.
	TypedPromptPrefixes []string `toml:"typed_prompt_prefixes"`
	InterruptKeys       []string `toml:"interrupt_keys"`
	// DismissKeys cancel a dialog the CLI is holding without answering it:
	// they decline a permission prompt and close a question. dismiss_dialog
	// sends them, and only while such a dialog is on the screen. Left unset,
	// the tool's dialogs are refused rather than sent a guess.
	DismissKeys []string `toml:"dismiss_keys"`
	// ClearInputKeys empty the tool's composer. With them, a draft nobody
	// is typing into is lifted out of the way of a queued message and typed
	// back afterwards; without them it holds the queue for as long as it
	// stands.
	ClearInputKeys []string `toml:"clear_input_keys"`
	// StashInputKeys set the composer's draft aside inside the tool, which
	// puts it back by itself once the next prompt is submitted. A tool that
	// has them gets a draft someone left set aside this way rather than
	// cleared and typed back: typing back reads the draft off the screen, and
	// a pasted block the tool shows as a placeholder comes back as the
	// placeholder's text, its contents gone. The queued message's own text
	// is still cleared, since the tool would put that back too.
	StashInputKeys []string `toml:"stash_input_keys"`
	// StashedLine is what the tool draws while its stash already holds a
	// draft. A stash has one slot and stashing again overwrites it, so then
	// the draft is cleared and typed back instead.
	StashedLine string `toml:"stashed_line"`
	// EchoBudget bounds the after-keystroke chase on this tool's panes: how
	// long the focused view keeps looking for the repaint a key caused before
	// leaving it to the tick. It is per tool because agent TUIs differ by
	// more than one number covers -- codex repaints a typed character in
	// 27-45ms where Claude Code takes 10-25ms (measured on a development host), so a
	// budget that fits one gives up on the other mid-repaint and the
	// character waits for the next tick. Unset takes the default.
	EchoBudget Duration `toml:"echo_budget"`
	// SessionIDFlag makes a new session launch with an id we choose (e.g.
	// claude "--session-id <uuid>"), so revive can later resume that
	// exact conversation deterministically.
	SessionIDFlag string `toml:"session_id_flag"`
	// AddDirFlag grants a session access to one more directory than the one
	// it starts in (claude/codex "--add-dir <dir>"). It is only used when a
	// spawn's pane has to open somewhere other than the directory it asked
	// for: the agent is told to change into that directory, but a CLI that
	// scopes its permissions to where it started would still deny or ask
	// about the first write there. Left unset, such a launch carries only
	// the change-directory note, which is all a tool without the flag gets.
	AddDirFlag string `toml:"add_dir_flag"`
	// SkipPermissionsFlag launches a session with no permission prompts at
	// all (claude "--dangerously-skip-permissions", codex
	// "--dangerously-bypass-approvals-and-sandbox"), for a session the operator
	// chose to run that way. Left unset, the tool cannot be launched so, and
	// a launch asking for it is refused rather than run with prompts the
	// operator thought were off.
	SkipPermissionsFlag string `toml:"skip_permissions_flag"`
	// LaunchInPlace opens a spawn's pane in the directory it asked for even
	// when that lies outside the caller's tree. Set it for a CLI whose
	// first-run trust dialog defaults to continuing: diverting such a CLI
	// buys nothing, and Codex in a directory it does not trust runs read-only
	// and exits on the add_dir_flag the divert hands it. Its trust dialog is
	// then a waiting dialog like any other, relayed to the spawner.
	LaunchInPlace bool `toml:"launch_in_place"`
	// TrustFlag is the flag that settles the CLI's project-trust question
	// for one launch (pi "--approve"). A spawn carries it when the spawning
	// session vouches for the directory: the directory lies in the caller's
	// own tree, or is a worktree of the caller's repository, such as one a
	// manager made for its child. The pane then opens there, past the
	// dialog. Any other launch gets the dialog, read as waiting.
	TrustFlag string `toml:"trust_flag"`
	// SkipPermissionsTrustOption is the literal label of the choice on the
	// CLI's startup workspace-trust dialog that a session launched with
	// skip_permissions_flag takes without asking anyone (claude "Yes, I
	// trust this folder"). The skip flag does not settle that dialog --
	// Claude Code 2.1.326 draws it, cursor on "No, exit", under
	// --dangerously-skip-permissions -- and the CLI has no per-launch flag
	// that does. An operator who chose to run a session with no prompts
	// chose not to be asked this either, so such a spawn opens in the
	// directory it asked for and the board picks this choice while the
	// dialog is up shortly after the launch. The CLI records that answer
	// for that directory only, as it would for a person. Left unset, the
	// dialog waits for an answer like any other.
	SkipPermissionsTrustOption string `toml:"skip_permissions_trust_option"`
	// SkipPermissionsTrustsDir marks the directory a session launched with
	// skip_permissions_flag opens in as trusted for that launch alone, through
	// a config override on its command line (codex: -c projects={...}; agy:
	// --settings '{"trustedWorkspaces":[...]}'), so codex-cli 0.169's "Folder
	// access / Trust this folder?" screen, or agy's "Do you trust the contents
	// of this project?", which their bypass flags do not settle, does not stop
	// it. Nothing is saved to the
	// CLI's own config. See launch.WithSkipPermissions.
	SkipPermissionsTrustsDir bool `toml:"skip_permissions_trusts_dir"`
	// ModelFlag launches a session on a chosen model rather than the CLI's
	// own default (claude/codex/opencode "--model <name>"). Left unset, this
	// tool has no way to be told, and a session asking for a model on it is
	// refused rather than launched on whatever the default happens to be:
	// silently ignoring it is how somebody ends up paying opus rates for a
	// run they asked to be cheap, or reading a haiku answer as an opus one.
	ModelFlag string `toml:"model_flag"`
	// ModelsCommand prints the names ModelFlag accepts, one per line or in
	// whatever shape the CLI prints them ("opencode models"). It exists so a
	// caller can find a model rather than guess one: the names are the CLI's
	// own and change under us, and a guess that misses launches nothing.
	ModelsCommand string `toml:"models_command"`
	// Models is the same answer for a CLI that has no command to ask. It is
	// written here rather than discovered, so keep it to names the CLI
	// documents and expect it to lag; ModelsCommand is preferred wherever
	// the CLI offers one.
	Models []string `toml:"models"`
	// AccountEnv is the variable this CLI reads a subscription token from
	// (claude: CLAUDE_CODE_OAUTH_TOKEN), which is what lets a session be
	// launched on a named account rather than on whichever login the CLI
	// finds for itself. Left unset, a session asking for an account on this
	// tool is refused rather than launched on the default login: the
	// difference is whose usage window the run spends, and it only shows up
	// when that person hits their limit.
	AccountEnv string `toml:"account_env"`
	// DefaultModel and DefaultEffort are what the board's new-session form
	// preselects for this tool; without them it preselects nothing and the
	// CLI runs on its own default. DefaultEffort is also the level every
	// other launch of a session nobody picked one for runs at: a spawn from
	// an agent or the command line, a revive, a restart, a wake. The form
	// drops a model the session's provider does not serve, and every launch
	// drops an effort the CLI has no level for, so neither can stop a
	// launch. See docs/providers.md.
	DefaultModel  string `toml:"default_model"`
	DefaultEffort string `toml:"default_effort"`
	// HoldEffort keeps a Claude Code turn at the effort it began at when a
	// skill it loads names a lower one, which Claude Code would otherwise run
	// the rest of the turn at. A skill naming a higher level still raises the
	// turn, and /effort still sets the level later turns begin at. A pointer
	// so that absent means on; false lets skills lower a turn. Only
	// claude-hooks tools carry it, as envname.EffortHold, which the board's
	// plugin reads.
	HoldEffort *bool `toml:"hold_effort"`
	// HorizontalScroll keeps Claude Code's sideways scrolling of wide tables
	// and code blocks in fullscreen. Left false, the default, every session
	// launches with CLAUDE_CODE_HORIZONTAL_SCROLL=0 in its --settings env, so
	// they wrap instead; true leaves the variable to Claude Code and the
	// operator's own settings. Only claude-hooks tools carry it.
	HorizontalScroll bool `toml:"horizontal_scroll"`
	// Provider is the [providers.<name>] profile a session of this tool runs
	// on when its launch names none. "none", like leaving it empty, launches
	// on the CLI's own login; an operator writes provider = "" in their own
	// file to turn off a provider the build's defaults set. See
	// docs/providers.md.
	Provider string `toml:"provider"`
	// AccountSecret is the name of the secret holding one account's token,
	// with {account} standing for the account name in upper case
	// ("CLAUDE_OAUTH_TOKEN_{account}").
	AccountSecret string `toml:"account_secret"`
	// AccountCommand prints one secret's value, with {secret} standing for
	// the name AccountSecret produced. It runs at launch; the token goes into
	// the session's environment and is never written to a row.
	AccountCommand string `toml:"account_command"`
	// AccountsCommand prints the secret names that exist, one per line, so a
	// caller can find an account rather than guess one.
	AccountsCommand string `toml:"accounts_command"`
	// CompactWindow is the auto-compact window, in tokens, a session of this
	// tool gets at each priority tier ("urgent", "high", "medium", "low"),
	// read off the same tier the board sorts by. A tier left out, and a
	// session with no tier, take DefaultCompactWindow. Only claude-hooks
	// tools carry it: it travels as autoCompactWindow in the session's own
	// settings file. Empty, which is the default, changes nothing.
	CompactWindow map[string]int `toml:"compact_window"`
	// DefaultCompactWindow is the auto-compact window, in tokens, of a
	// session whose tier compact_window does not name, a session with no
	// tier included. 0, the default, keeps the CLI's own window.
	DefaultCompactWindow int `toml:"default_compact_window"`
	// CompactDowngradeDelay is how long a session's tier has to stay lowered
	// before its smaller window is written, so a tier dropped by mistake can
	// be put back first. A larger window is written on the next pass. A tool
	// that sets none waits DefaultCompactDowngradeDelay.
	CompactDowngradeDelay Duration `toml:"compact_downgrade_delay"`
	// ResumeByIDCommand resumes a specific conversation; "{id}" is replaced
	// with the session's agent id. Preferred over ReviveCommand, which only
	// resumes the working directory's most recent conversation.
	ResumeByIDCommand string `toml:"resume_by_id_command"`
	// ResumePickerCommand launches the tool's own session picker when revive
	// has no captured conversation id, instead of the blind revive_command
	// fallback, which resumes the directory's newest conversation.
	ResumePickerCommand string `toml:"resume_picker_command"`
	// ForkCommand creates a new conversation from an existing one. Templates
	// can use {id}, {new_id}, and {name}; Gate Inbox quotes each value.
	ForkCommand string `toml:"fork_command"`
	// ForkDialogOption is the literal label of the option a fork wants from
	// a dialog its own resume raises before the conversation loads, and
	// ForkDialogKeys are the tmux key names that select that option from
	// where the dialog opens. Both are needed for either to do anything, and
	// the label is matched against the pane as plain text: no dialog on
	// screen, no keys. Left unset, a fork that raises a dialog waits for the
	// operator to answer it, which is what every tool did before this.
	ForkDialogOption string   `toml:"fork_dialog_option"`
	ForkDialogKeys   []string `toml:"fork_dialog_keys"`
	// SessionStore names the built-in capturer that reads back the id a tool
	// minted itself when it has no SessionIDFlag ("codex", "opencode" or
	// "antigravity").
	SessionStore string `toml:"session_store"`
	// TrustStore names the built-in reader of the directories the tool's own
	// first-run trust dialog has already been accepted for ("claude"). A
	// spawn into one of them opens there even outside the caller's tree,
	// since there is no dialog to divert around, and so loads that
	// directory's project settings. Left unset, only the caller's own tree
	// counts as trusted.
	TrustStore string `toml:"trust_store"`
	// RenameCommand is the slash command r types into a live pane to ask the
	// agent to name its own session. The agent reads its own conversation and
	// runs `gate-inbox rename`, which is a better name than anything derived
	// from the outside and is the tool's own job.
	//
	// Left unset, r asks in prose instead: every agent CLI can read a sentence
	// and run one shell command, and only some of them have anywhere to install
	// a command in. This names the shortcut where one exists, not whether the
	// tool can be asked at all.
	RenameCommand string `toml:"rename_command"`
	// SkipRenameDirective leaves a launch's first prompt untouched: no rename
	// directive is prepended to it and none is queued behind it. The session
	// is named from the outside instead -- the title its own CLI writes, read
	// by the naming pass -- on demand with r, and silently through the
	// per-session instructions its launch registers. Unset keeps the old
	// behaviour, which asks the agent to rename itself as its first act.
	SkipRenameDirective bool `toml:"skip_rename_directive"`
	// TypeAhead says this tool keeps what is typed into its composer mid-turn
	// and reads it at the next point it can (Claude Code queues it and hands
	// it over after the running tool call). A message to such a session is
	// typed in while it works, as long as its input line is drawn and no
	// dialog is on screen. Without it, a message to an agent that stays busy
	// waits for a rest that may not come for an hour, and a correction meant
	// to stop the work in hand lands only once that work is done.
	TypeAhead bool `toml:"type_ahead"`
	// MCP picks how the Gate Inbox MCP server is registered into this
	// tool's sessions: "claude", "codex", "opencode" or "none".
	// Empty uses the tool's config key when it names a known style.
	MCP          string `toml:"mcp"`
	StatusSource string `toml:"status_source"`
	// AutoMode = "off" stops a pi-hooks tool's undecided calls going to the
	// classifier (package piauto), whatever the board setting says;
	// they ask instead.
	AutoMode string `toml:"auto_mode"`
	// Gate is what a pi-hooks tool's gate does with a call no rule, grant
	// or gate settled and the danger list or the classifier denies: "" or
	// "auto" refuses it back to the agent, as Claude Code's auto mode does;
	// "ask" asks the user. Any other value is read as "ask", so a typo
	// never loosens the gate.
	Gate string `toml:"gate"`
	// Sandbox is "off" to run a pi session's bash tool outside the sandbox
	// the board's pi extension wraps it in; "" and "on" keep it. Any other
	// value keeps it too and makes every command ask. Only read for a tool
	// whose status_source is pi's (see internal/piext).
	Sandbox string `toml:"sandbox"`
	// MCPServers picks the MCP servers a pi-hooks tool's sessions get beside
	// the board's own: "" or "claude" gives them the servers a Claude Code
	// session in the same directory would connect to (package claudemcp),
	// "off" gives them none.
	MCPServers     string `toml:"mcp_servers"`
	DefaultStatus  string `toml:"default_status"`
	ActivityCutoff string `toml:"activity_cutoff"`
	// InputLine is the marker a tool draws at the start of the row its
	// composer is typed on, when that is not the same thing as
	// ActivityCutoff. The two coincide for a tool whose prompt marker is
	// also the line dividing its transcript from its input box (claude's
	// "\u276f"), and they do not for a tool that boxes the composer: opencode
	// draws "\u2503" down the left of every composer row and closes the box
	// underneath with "\u2579", so the cutoff sits BELOW the row the caret is
	// on and no composer row is ever recognised as an input line. Left then
	// has no head of a prompt to find and is forwarded to the pane forever,
	// which is what kept Left from leaving an opencode session. Left unset,
	// the cutoff is used, so tools that need no distinction say nothing.
	InputLine string `toml:"input_line"`
	// ProviderModelLine is the row a tool draws once it is on the model a
	// session on a provider was launched with: a pattern in which {model}
	// stands for that model's id and {provider} for the provider's name,
	// both matched literally. Until the pane shows it, nothing is typed into
	// a session on a provider, for up to ProviderModelHold after launch. A
	// tool that settles its model only after its composer is up (opencode
	// first draws the last model it used, then the configured one) would
	// otherwise send the first prompt on the model it started with. Left
	// unset, a session is typed into as soon as its composer is up.
	ProviderModelLine string `toml:"provider_model_line"`
	// InputBetweenRules says the composer is the rows between the last two
	// chrome_line rules on screen, for a tool that draws no prompt marker at
	// all. pi frames its editor with a rule above and below and leaves an
	// empty one a bare blank row with the caret in column 0, so nothing
	// input_line could match is there. Without this, Left never finds the
	// head of a prompt and stays with the pane.
	InputBetweenRules bool   `toml:"input_between_rules"`
	TurnEnd           string `toml:"turn_end"`
	ChromeLine        string `toml:"chrome_line"`
	BlockedLine       string `toml:"blocked_line"`
	TrailingNote      string `toml:"trailing_note"`
	// IdleCompactionLine is the notice a tool draws once it has compacted a
	// conversation that sat idle after its turn ended. Claude Code redraws
	// file references, surviving background tasks and restored skills
	// between the turn-end summary and this notice; none of that is a newer
	// turn, so the turn it closes reads as it did before the compaction.
	IdleCompactionLine string `toml:"idle_compaction_line"`
	// BusyLine marks work that outlives the turn which started it, such as
	// background agents and shells. Matching it in the newest turn keeps a
	// turn-end summary from resolving to finished while that work runs.
	BusyLine string `toml:"busy_line"`
	// LimitLine is a usage or rate-limit banner. Matching it in the newest
	// turn is errored even when a turn-end summary or a limit dialog would
	// otherwise settle the turn.
	LimitLine string `toml:"limit_line"`
	// LimitMenu is what a tool draws for a usage limit when no limit_line
	// banner of the current turn is on screen: Claude Code's "What do you want
	// to do?" limit menu, which it can open on submit with no new banner, and
	// the "continuing automatically" wait line that option leaves behind. It
	// counts only where a current banner would, and only once no banner does.
	LimitMenu string `toml:"limit_menu"`
	// ErrorLine is a banner of the newest turn that ends it on an error that
	// is not a usage limit: a lost login, or a transient overload the tool
	// gave up retrying. It is placed the way limit_line is and reads errored,
	// but it is never a limit, so nothing moves the session to another
	// account for it.
	ErrorLine string `toml:"error_line"`
	// RetryLine is the row that opens a tool's own retry banner. The banner
	// names the error it is retrying, which can carry a limit's wording, and
	// a narrow pane wraps that wording onto rows of its own; a limit_line
	// match inside a paragraph that holds this row is not a limit.
	RetryLine string `toml:"retry_line"`
	// ArrowDialogLine is the keybinding legend of a dialog that navigates
	// with the horizontal arrows, which is what decides whether Right still
	// belongs to the pane once a dialog has parked the caret on its own
	// selection marker. A dialog that only advertises "↑/↓ to navigate" does
	// nothing with Right, so Right is free to mean "back to the list" there --
	// and being able to step out of a session while it is asking something is
	// the case that matters, since that is when the operator most wants to
	// leave it and come back. With it unset, no dialog claims the arrows.
	//
	// Write it against the legend line itself, never against a bare glyph:
	// it is matched over the whole pane, and an arrow there is ordinary
	// prose more often than not ("85% → 60%", "repo#1430 → 95844f0").
	// A pattern that reads a loose ← or → pins the operator in every
	// session whose scrollback happens to carry one.
	ArrowDialogLine string `toml:"arrow_dialog_line"`
	// DialogStepRow is the question stepper a dialog draws above its options
	// ("←  ☐ Shape  ☐ Scope  ✔ Submit  →"), and DialogStepEntry one entry on
	// it. Together they answer the question the legend cannot: which step is
	// live. Right is the next question everywhere but the last entry, and on
	// the last entry it does nothing at all, so that is the one place it is
	// free to mean "back to the list". Matched against the raw capture,
	// since the active entry is marked by the background colour it is drawn
	// on. With it unset, no dialog has a stepper and the legend decides alone.
	DialogStepRow   string `toml:"dialog_step_row"`
	DialogStepEntry string `toml:"dialog_step_entry"`
	// ScrolledLine is the affordance a tool draws while its own viewport is
	// parked above the live bottom ("Jump to bottom (ctrl+End)"). The pane
	// then shows history, so nothing read off it describes the session now
	// and status holds until the viewport comes back. Left unset, only a
	// forwarded mouse report suggests the operator is scrolling.
	ScrolledLine string `toml:"scrolled_line"`
	// JumpToBottomKey is the key, in tmux's own key syntax, that the tool's
	// jump-back affordance names -- ctrl+End for Claude Code. It is what
	// brings a parked viewport back to the live bottom, and it is here so
	// that a parked pane is something the board can fix rather than a
	// question for a person: a pane showing history cannot be read, and
	// nobody should have to go and scroll it by hand.
	// Only meaningful with scrolled_line, which is what says a pane is parked
	// in the first place.
	JumpToBottomKey string `toml:"jump_to_bottom_key"`
	Rules           []Rule `toml:"rules"`
}

// Log configures the diagnostic file log. The TUI owns the terminal, so
// this file is the only account of what the program did; every field left
// unset takes the built-in default.
type Log struct {
	// Level is off, error, warn, info, debug or trace. Trace is the only
	// level at which captured pane text is written at all, and it is
	// scrubbed even there.
	Level string `toml:"level"`
	// File overrides where the log is written. A directory is accepted as
	// well as a file.
	File       string `toml:"file"`
	MaxSizeMB  int    `toml:"max_size_mb"`
	MaxBackups int    `toml:"max_backups"`
	MaxTotalMB int    `toml:"max_total_mb"`
	// NoCompress keeps rotated files as plain text.
	NoCompress bool `toml:"no_compress"`
}

// Tracing configures what the board's spans say once tracing is on
// (GATE_INBOX_TRACES). Every path a span carries is hashed under this
// install's key unless it lies inside one of ReadableRepos.
type Tracing struct {
	// ReadableRepos are GitHub "owner/name" globs, "acme/*" for all of an
	// owner's repositories, matched without regard to case against a
	// checkout's origin remote on github.com. A path inside such a checkout,
	// linked worktree or submodule is sent as "owner/name:path/in/repo",
	// and nothing above the checkout is sent. Empty, the default, hashes
	// every path.
	ReadableRepos []string `toml:"readable_repos"`
}

// Children configures what the list does with sessions another session
// spawned. They arrive in bursts and go quiet in bursts, so the list would
// rather stop drawing the ones that are over than make a person sweep them.
type Children struct {
	// AutoArchiveAfter is how long a child whose pane has exited is kept on
	// the list when it never reported back to its parent, or when its pane
	// went in the middle of a turn (a reboot, a crash), since what it sent
	// before then may have been an interim update. A child that reported and
	// came to rest before it exited is archived as soon as the report lands,
	// whatever this says. A child with a live pane is never swept, whatever
	// its status.
	AutoArchiveAfter Duration `toml:"auto_archive_after"`
	// FinishedGrace is how long a finished child is kept after its spawner
	// took the finish in -- the rest notice was delivered, or the spawner
	// read or waited on it -- before the board archives it. A child that is
	// waiting, working, errored, spawned with keep, or has live children of
	// its own is never archived this way.
	FinishedGrace Duration `toml:"finished_grace"`
	// KeepFinished turns that off board-wide: finished children stay until
	// someone archives them.
	KeepFinished bool `toml:"keep_finished"`
	// DryRun records proposed child archives so the closure policy can be reviewed safely.
	DryRun bool `toml:"dry_run"`
	// QuietBackgroundRest keeps a child that ended its turn with background
	// work still running from waking its spawner. The notice is still queued,
	// and goes in beside the next message the spawner is given; a later
	// finish, error or exit from that child replaces it and wakes the spawner
	// as before. With [delivery] coalesce off there is nothing for it to
	// ride along with, so it is not sent. Off unless the file sets it true:
	// a spawner idle with no other mail would otherwise not hear of the rest
	// until the child's work ends.
	QuietBackgroundRest bool `toml:"quiet_background_rest"`
}

// Work configures how the board follows its sessions' pull requests and tickets.
type Work struct {
	// PRFeedback is a pointer so that absent means on: human review
	// requests, unresolved threads and merge conflicts on a session's pull
	// request go back to that session. It reads nothing without the GitHub
	// integration.
	PRFeedback *bool `toml:"pr_feedback"`

	// SettleAfter is how long a merged or closed pull request, or a completed
	// or cancelled ticket, stays on the board after the operator first had it
	// on screen in that state. Unset, a day.
	SettleAfter Duration `toml:"settle_after"`

	// ArtifactHosts are the operator's own page hosts: a page a session
	// publishes to one from a shell is read from its transcript and listed
	// on its row. Empty, only Claude artifacts and extension pages are.
	ArtifactHosts []ArtifactHost `toml:"artifact_hosts"`
}

// ArtifactHost is one [[work.artifact_hosts]] entry: regular expressions for
// the shell command that publishes a page and for the page's address in what
// that command prints. See workspec.PageHost.
type ArtifactHost struct {
	// Name labels the host; it is the namespace of the id group's values.
	Name string `toml:"name"`
	// Publish matches the command of a shell call that publishes a page.
	Publish string `toml:"publish"`
	// URL matches a page's address in that call's result. A group named id
	// makes the capture the page's identity, so a new version's address
	// replaces the old one on the row.
	URL string `toml:"url"`
	// Title, optional, captures the page's title from the result in its
	// first group. Without it, or with no match, the page is named after
	// its address.
	Title string `toml:"title"`
	// ID, optional, captures the page's identity from the result in its
	// first group, in place of url's id group: for a host whose page link
	// changes with every version and names the page nowhere in itself. A
	// result it does not match falls back to url's id group, then to the
	// address.
	ID string `toml:"id"`
}

// PageHosts compiles the configured artifact hosts. validate has already
// checked them, so a config that loaded does not fail here.
func (w Work) PageHosts() ([]workspec.PageHost, error) {
	hosts := make([]workspec.PageHost, 0, len(w.ArtifactHosts))
	names := make(map[string]bool, len(w.ArtifactHosts))
	for i, h := range w.ArtifactHosts {
		host, err := workspec.NewPageHost(h.Name, h.Publish, h.URL, h.Title, h.ID)
		if err != nil {
			return nil, fmt.Errorf("work.artifact_hosts[%d] (%s).%w", i, h.Name, err)
		}
		if names[h.Name] {
			return nil, fmt.Errorf("work.artifact_hosts[%d].name: %q is already used by another host", i, h.Name)
		}
		names[h.Name] = true
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// Integrations switches the built-in work providers, the sources the board
// reads pull request and ticket state from.
type Integrations struct {
	GitHub Integration `toml:"github"`
	Linear Integration `toml:"linear"`
	// Reviews is the review queue: pull requests someone asked the operator
	// to review from GitHub, fetched on the ingest key.
	Reviews Reviews `toml:"reviews"`
}

// Reviews configures what counts as a request for the operator's review, and
// how a review session starts.
type Reviews struct {
	// Enabled is a pointer so that absent means on; it is still inert until
	// the ingest key is pressed or FetchEvery is set.
	Enabled *bool `toml:"enabled"`
	// Triggers is which asks count: requested (named as a reviewer), label,
	// and comment. Empty is all three. mine, never on unless named, also
	// queues every open pull request the operator authored.
	Triggers []string `toml:"triggers"`
	// Label and Command are searched only within Orgs, so with no orgs only
	// review requests are found.
	Label   string   `toml:"label"`
	Command string   `toml:"command"`
	Orgs    []string `toml:"orgs"`
	// Commenters, when set, is who may ask by comment.
	Commenters []string `toml:"commenters"`
	// Ack is the reaction left on each new ask: "eyes", or "none" for none.
	Ack string `toml:"ack"`
	// FetchEvery, when set, fetches on its own this long after the last fetch, so the queue
	// keeps up without the ingest key. Unset leaves fetching to the key.
	FetchEvery Duration `toml:"fetch_every"`
	// Prompt starts a review session; {repo}, {number}, {head} and {url}
	// are filled in.
	Prompt string `toml:"prompt"`
	// Prepare is a pointer so that absent means on: each pull request in the
	// active batch gets a review session in the background, so its briefing is
	// ready before the operator opens it.
	Prepare *bool `toml:"prepare"`
	// Batch is how many pull requests the active review batch holds; unset is
	// DefaultReviewBatch, or DefaultReviewBatchReviewsOnly while triage walks
	// reviews alone. A triage of sessions alone keeps no batch whatever it
	// says. The rest of the queue waits as a backlog.
	Batch int `toml:"batch"`
	// LookAhead is the older name for Batch, read when Batch is unset.
	LookAhead int `toml:"look_ahead"`
	// ResolveConflicts is a pointer so that absent means on: a review session
	// started on a pull request GitHub reads as conflicting merges the base
	// into the head and pushes the resolution before it briefs.
	ResolveConflicts *bool `toml:"resolve_conflicts"`
	// Tool pins one CLI. It is ignored when Tools is set.
	Tool string `toml:"tool"`
	// Tools is an ordered preference of CLIs. A review session runs on the
	// first one whose pool has quota, so a cheap CLI can be preferred and a
	// more expensive one kept as the fallback. Empty uses Tool.
	Tools []string `toml:"tools"`
	// Model is the model for whichever CLI the review runs on, and Models
	// overrides it per CLI. A CLI left out of Models with Model empty runs
	// on the CLI's own default.
	Model     string            `toml:"model"`
	Models    map[string]string `toml:"models"`
	Directory string            `toml:"directory"`
}

// On reports whether the review queue is switched on.
func (r Reviews) On() bool { return r.Enabled == nil || *r.Enabled }

// Prepares reports whether a fetch starts review sessions ahead of the operator.
func (r Reviews) Prepares() bool { return r.Prepare == nil || *r.Prepare }

// DefaultReviewBatch is the active review batch's size when none is set and
// triage walks sessions and reviews together; DefaultReviewBatchReviewsOnly
// when it walks reviews alone, where every handover is a review and a deeper
// batch keeps a prepared one waiting at each.
const (
	DefaultReviewBatch            = 2
	DefaultReviewBatchReviewsOnly = 10
)

// BatchSize is how many pull requests the active review batch holds, for a
// triage that walks reviews alone or not. A set batch is the size either way.
func (r Reviews) BatchSize(reviewsOnly bool) int {
	switch {
	case r.Batch > 0:
		return r.Batch
	case r.LookAhead > 0:
		return r.LookAhead
	case reviewsOnly:
		return DefaultReviewBatchReviewsOnly
	}
	return DefaultReviewBatch
}

// ResolvesConflicts reports whether a review session resolves the conflicts
// of a pull request GitHub reads as conflicting.
func (r Reviews) ResolvesConflicts() bool { return r.ResolveConflicts == nil || *r.ResolveConflicts }

// Default review settings, for any field left unset.
const (
	DefaultReviewLabel   = "gate-review"
	DefaultReviewCommand = "/gate review"
	DefaultReviewPrompt  = "Read {repo}#{number} at {head} ({url}) with gh. " +
		"Start with the PR description, diff, unresolved review threads, checks, and merge status. " +
		"Brief me on what changed, each open thread, what is blocking the checks, and whether it is ready to merge. " +
		"Use read-only commands for the briefing, then wait. Inspect the repository as needed for my questions. " +
		"Only post, edit, push, or merge when I ask."
	// BriefPrompt is added to every review prompt, a configured one included, so the briefing
	// is also stored where the queue and the pull request page can show it.
	BriefPrompt = " When the briefing is ready, also record it with the pr_brief tool for {repo}#{number}: " +
		"why the change exists (the problem or goal it answers, from the description, linked issue or commits), " +
		"a short summary, its relevance (live, superseded, stale or obsolete) with the evidence, " +
		"risks, conflicts, whether to split it, reviews and checks, and the one next step for me."
	// ConflictPrompt is added to the review prompt when GitHub reads the pull
	// request as conflicting and ResolveConflicts is on. Its push is the one
	// the operator approved in advance; {base} is the base branch.
	ConflictPrompt = " GitHub reports {repo}#{number} conflicts with {base}. Before the briefing, resolve it: " +
		"check out the PR branch in a fresh worktree or clone outside this directory's checkout, confirm its head is still {head}, " +
		"merge the latest {base} into it (never rebase), resolve every conflict keeping both sides' intent, " +
		"run the repository's build and tests for the files you touched, commit the merge, and push it to the PR branch. " +
		"That push is approved; never force-push. If you cannot push, the head moved, or a conflict needs the author's judgment, " +
		"stop and tell me which files and why. Brief me on how each conflict was resolved."
)

// TriggerList is the configured triggers, or all three when none are named.
func (r Reviews) TriggerList() []string {
	if len(r.Triggers) == 0 {
		return []string{"requested", "label", "comment"}
	}
	return r.Triggers
}

// LabelOrDefault is the review label, or the default when unset.
func (r Reviews) LabelOrDefault() string {
	if r.Label == "" {
		return DefaultReviewLabel
	}
	return r.Label
}

// CommandOrDefault is the review command, or the default when unset.
func (r Reviews) CommandOrDefault() string {
	if r.Command == "" {
		return DefaultReviewCommand
	}
	return r.Command
}

// PromptOrDefault is the review session's prompt template, or the default.
func (r Reviews) PromptOrDefault() string {
	if r.Prompt == "" {
		return DefaultReviewPrompt
	}
	return r.Prompt
}

// ToolList is the ordered CLIs a review session may run on, or nil when the
// config names only the default tool. Tools wins over Tool when both are set.
func (r Reviews) ToolList() []string {
	if len(r.Tools) > 0 {
		return r.Tools
	}
	if r.Tool != "" {
		return []string{r.Tool}
	}
	return nil
}

// ModelFor is the model a review on tool runs on: its Models entry, then the
// shared Model, then the CLI's own default.
func (r Reviews) ModelFor(tool string) string {
	if model := strings.TrimSpace(r.Models[tool]); model != "" {
		return model
	}
	return strings.TrimSpace(r.Model)
}

// Acks reports whether new asks get a reaction.
func (r Reviews) Acks() bool { return r.Ack != "none" }

// Integration is one provider's switch. Linear also needs LINEAR_API_KEY in
// the environment to read ticket state; without it ticket rows are still drawn,
// with no state, and only switching it off here removes them.
type Integration struct {
	// Enabled is a pointer so that absent means on: a config written before
	// this section existed keeps the providers it had.
	Enabled *bool `toml:"enabled"`
}

// On reports whether the provider is switched on.
func (i Integration) On() bool { return i.Enabled == nil || *i.Enabled }

// Relaunch paces relaunches of sessions already on the board -- an account
// switch, a stale-sandbox restart, a revive -- so a burst of them does not
// pile up on a busy machine (see launchpace). Zero fields take its defaults.
type Relaunch struct {
	// MaxInFlight is how many relaunches may be starting at once.
	MaxInFlight int `toml:"max_in_flight"`
	// MinGap is the least time between two relaunches starting.
	MinGap Duration `toml:"min_gap"`
	// MaxGap is the most the gap stretches to while the host is loaded.
	MaxGap Duration `toml:"max_gap"`
	// Settle is how long one relaunch is waited on to reach its prompt
	// before the next is let go anyway.
	Settle Duration `toml:"settle"`
	// LoadPerCPU is the one-minute load average per CPU above which the gap
	// stretches in proportion.
	LoadPerCPU float64 `toml:"load_per_cpu"`
	// ConfirmAbove is how many sessions one key on the board may bring back
	// before it asks first; more than this and the board waits for a y.
	ConfirmAbove int `toml:"confirm_above"`
}

// DefaultConfirmAbove is Relaunch.ConfirmAbove when the config leaves it
// zero.
const DefaultConfirmAbove = 3

// ConfirmAboveOrDefault is ConfirmAbove, or DefaultConfirmAbove when unset.
func (r Relaunch) ConfirmAboveOrDefault() int {
	if r.ConfirmAbove > 0 {
		return r.ConfirmAbove
	}
	return DefaultConfirmAbove
}

// Hogs configures how the board watches each session's process tree for
// sustained CPU and memory use, and how firmly it tells the session. Gate
// Inbox never stops a process itself: the session that started the work is
// told what is running, how much and for how long, and decides.
type Hogs struct {
	// Enabled is a pointer so that absent means on.
	Enabled *bool `toml:"enabled"`
	// SampleEvery is how often the trees are read. The windows are minutes
	// long, so this is far coarser than the poll.
	SampleEvery Duration `toml:"sample_every"`
	// ResetAfter is how long every rule of a kind must stay below its
	// threshold before that kind's episode ends; a shorter dip keeps each
	// rule's window open.
	ResetAfter Duration `toml:"reset_after"`
	// Cooldown is the least time between two notices of the same tier to one
	// session.
	Cooldown Duration `toml:"cooldown"`
	CPU      HogTiers `toml:"cpu"`
	Memory   HogTiers `toml:"memory"`
}

// On reports whether hog detection is switched on.
func (h Hogs) On() bool { return h.Enabled == nil || *h.Enabled }

// HogTiers is one resource's rules by tier. A tier's rules are alternatives:
// any one of them held for its duration puts the session at that tier. A tier
// left out of the file takes the built-in rules; one written as an empty
// array is switched off.
type HogTiers struct {
	Notice []HogRule `toml:"notice"`
	Warn   []HogRule `toml:"warn"`
	Stop   []HogRule `toml:"stop"`
}

// HogRule is one condition. A CPU rule sets Percent (100 is one full core,
// summed over the session's whole process tree). A memory rule sets GiB, the
// tree's resident memory; GrowthGiBPerMin, its growth over the last minute;
// AvailableBelow, a ceiling on the host's MemAvailable as a percentage of its
// RAM; or several, all of which must hold. For is how long the condition must
// hold; zero means the first sample that finds it.
type HogRule struct {
	Percent         float64  `toml:"percent"`
	GiB             float64  `toml:"gib"`
	GrowthGiBPerMin float64  `toml:"growth_gib_per_min"`
	AvailableBelow  float64  `toml:"available_below"`
	For             Duration `toml:"for"`
}

// Cost configures the spend the details panel shows for the selected session:
// its tokens at API list price and, for Claude models, that spend as a share
// of a subscription seat's 7-day quota.
type Cost struct {
	// Enabled is a pointer so that absent means on.
	Enabled *bool `toml:"enabled"`
	// SeatWeekUSD replaces the built-in estimate of the list-price dollars
	// one Claude seat's 7-day quota holds, for each family it names (opus,
	// fable, sonnet, haiku, other). A seat on another plan holds a different
	// amount, and this is where a measured value goes.
	SeatWeekUSD map[string]float64 `toml:"seat_week_usd"`
}

// On reports whether the board reads sessions' spend.
func (c Cost) On() bool { return c.Enabled == nil || *c.Enabled }

// ClaudeCode configures what the board keeps in the operator's own Claude Code
// config, and which MCP server the per-session config a launch passes names.
type ClaudeCode struct {
	// Setup keeps Gate Inbox's hooks and MCP relay registered in the Claude
	// Code user config, which is what gives a claude started outside the
	// board status and tools once it is adopted. A pointer so that absent
	// means on: nobody has to find a command to get it. false takes the
	// entries back out.
	Setup *bool `toml:"setup"`
	// SharedMCP points every claude the board launches at one shared Gate
	// Inbox MCP server (`gate-inbox mcp-serve`) instead of starting a
	// server process per session, which on a large board is the bulk of
	// the helpers' memory. Absent means off for now: an extension built
	// against an older Gate Inbox reads its session from its registration,
	// which in the shared server names none.
	SharedMCP *bool `toml:"shared_mcp"`
}

// SetupOn reports whether the board keeps its Claude Code entries registered.
func (c ClaudeCode) SetupOn() bool { return c.Setup == nil || *c.Setup }

// SharedMCPOn reports whether launched claudes use the shared MCP server.
func (c ClaudeCode) SharedMCPOn() bool { return c.SharedMCP != nil && *c.SharedMCP }

// Codex configures what the board keeps in the operator's own Codex config.
type Codex struct {
	// Setup keeps Gate Inbox's hooks in the Codex user config
	// (config.toml under CODEX_HOME or ~/.codex), which is what gives a
	// codex started outside the board status and steering once it is
	// adopted. Absent means on; false takes the entries back out.
	Setup *bool `toml:"setup"`
}

// SetupOn reports whether the board keeps its Codex hooks registered.
func (c Codex) SetupOn() bool { return c.Setup == nil || *c.Setup }

// OpenCode configures what the board keeps in the operator's own OpenCode
// config, as opposed to the config a launch generates.
type OpenCode struct {
	// Setup keeps Gate Inbox's plugin in OpenCode's global plugins
	// directory, which is what gives an opencode started outside the board
	// its row, steering and conversation binding once it is adopted. Absent
	// means on; false takes the plugin back out.
	Setup *bool `toml:"setup"`
	// Server is how a launched session gets its opencode server: "shared"
	// (the default) attaches every session to one server per board, which
	// costs each one its TUI alone; "standalone" gives each session a
	// private server of its own, which costs it about 300 MB more. A shared
	// server needs the plugin above to tell the board's tools which session
	// called them, so with setup off every session runs standalone.
	Server string `toml:"server"`
}

// ReadyAgent is [ready_agent]: keeping one Claude Code and one Codex agent
// started ahead of the next launch from the new-session form, while the
// machine has memory to spare (package readyagent).
type ReadyAgent struct {
	// Enabled turns it on or off. Absent means on. The Settings screen's
	// choice, once made, wins over this.
	Enabled *bool `toml:"enabled"`
	// MemoryLimit is the memory use, in percent, at or above which no ready
	// agent is kept. 0, the default, is five points under where hibernation
	// starts trimming at the board's hibernate_sensitivity (65 on balanced);
	// a value above that is held to it, so a ready agent never costs a real
	// session its place.
	MemoryLimit int `toml:"memory_limit"`
}

// OpenCode server modes, as [opencode] server names them.
const (
	OpenCodeServerShared     = "shared"
	OpenCodeServerStandalone = "standalone"
)

// SetupOn reports whether the board keeps its OpenCode plugin registered.
func (c OpenCode) SetupOn() bool { return c.Setup == nil || *c.Setup }

// SharedServer reports whether launched sessions attach to the board's one
// shared opencode server.
func (c OpenCode) SharedServer() bool {
	return c.SetupOn() && c.Server != OpenCodeServerStandalone
}

// Naming configures how sessions get their names.
type Naming struct {
	// Ask controls whether an agent is asked to name its own session. Unset
	// or false, the board names sessions from conversation titles and adds
	// no naming text to session prompts. True asks every session at launch.
	Ask *bool `toml:"ask"`
}

// Asks reports whether every session is asked to name itself at launch.
func (n Naming) Asks() bool { return n.Ask != nil && *n.Ask }

func (n Naming) LaunchTool(tool Tool) Tool {
	tool.SkipRenameDirective = tool.SkipRenameDirective || !n.Asks()
	return tool
}

// The sides the board's sidebar -- the sessions rail -- can sit on.
const (
	SidebarRight = "right"
	SidebarLeft  = "left"
)

// Host is a Gate Inbox worker reached through the operator's OpenSSH configuration.
type Host struct {
	SSH             string `toml:"ssh"`
	Binary          string `toml:"binary"`
	Home            string `toml:"home"`
	LaunchTokenFile string `toml:"launch_token_file"`
	// Repo is this machine's checkout of the project the worker's launch
	// grant starts its agents in. The worker starts every session in that
	// grant's directory, so an agent's create_session goes there only when
	// it names Repo itself or names no directory from somewhere inside
	// Repo; any other directory would silently be ignored on the worker.
	// A host with no Repo takes no automatically placed spawn.
	Repo string `toml:"repo"`
	// Rail draws this host's sessions in the sessions rail -- tinted, and
	// tagged with the host -- so both machines' work reads as one list.
	// Unset, it follows LaunchTokenFile; see ShowsInRail.
	Rail *bool `toml:"rail"`
}

// ShowsInRail reports whether the board polls this host and draws its
// sessions in the rail. An explicit rail setting wins. Without one, a host
// this board can launch sessions on is shown: work sent there is work the
// operator expects to see, while a host that is only browsed from Remote
// sessions is not polled every few seconds for nothing.
func (h Host) ShowsInRail() bool {
	if h.Rail != nil {
		return *h.Rail
	}
	return h.LaunchTokenFile != ""
}

// ValidLaunchTokenFile checks the name before joining it to the protected directory.
func ValidLaunchTokenFile(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

// RemoteLaunchGrant authorizes one controller to start agents on this board.
type RemoteLaunchGrant struct {
	TokenSHA256 string `toml:"token_sha256"`
	Directory   string `toml:"directory"`
	// MoveOut lets the controller holding this grant's token move any of
	// this board's sessions to another machine (gate-inbox move), not only
	// the ones it launched here. A move hands the controller the session's
	// whole transcript and ends the session here, so it is off unless set.
	MoveOut bool `toml:"move_out"`
}

// Board configures how the board frame is laid out.
type Board struct {
	// Sidebar is the side of the frame the sessions list sits on, "right"
	// or "left", with the session's pane taking the other side. Unset, it
	// is right. The settings screen can pick the other side on one
	// machine; choosing this value there again goes back to following the
	// file.
	Sidebar string `toml:"sidebar"`
	// OfferCLIOnLimit has the usage-limit card offer to continue the
	// conversation on another CLI as well as on another subscription. On
	// unless the file sets it false; another subscription of the same CLI
	// stays the card's default either way. Read it through OffersCLIOnLimit.
	OfferCLIOnLimit *bool `toml:"offer_cli_on_limit"`
}

// OffersCLIOnLimit reports whether the usage-limit card lists the other
// CLIs after another subscription: unset means yes.
func (b Board) OffersCLIOnLimit() bool {
	return b.OfferCLIOnLimit == nil || *b.OfferCLIOnLimit
}

// Delivery configures how queued messages are typed into a session.
type Delivery struct {
	// Coalesce types every message queued for a session into the turn the
	// first of them starts, one sealed part per message in the order they
	// were sent, instead of one turn each. Nothing waits longer than it did:
	// the head goes in when it always would, and what follows it goes in
	// with it rather than at the rests after. The operator's own words,
	// interrupts, dialog relays, approvals and a spawner's instructions are
	// never put in a batch. On unless the file sets it false; read it
	// through Coalesces.
	Coalesce *bool `toml:"coalesce"`

	AutomaticAgentMessages *bool `toml:"automatic_agent_messages"`
	ChildDialogs           *bool `toml:"child_dialogs"`
	ChildRests             *bool `toml:"child_rests"`
	TaskCompletions        *bool `toml:"task_completions"`
	DeliveryFailures       *bool `toml:"delivery_failures"`

	// IdleCompactions sends one continuation to a Claude session that
	// Claude Code compacted while it rested on background tasks or live
	// children. On unless the file sets it false; read it through
	// ContinuesIdleCompactions. It is not an agent message, so
	// automatic_agent_messages does not turn it off.
	IdleCompactions *bool `toml:"idle_compactions"`
}

// Coalesces reports whether queued messages share a turn: unset means yes.
func (d Delivery) Coalesces() bool { return d.Coalesce == nil || *d.Coalesce }

func (d Delivery) sendsAutomatic(enabled *bool) bool {
	return (d.AutomaticAgentMessages == nil || *d.AutomaticAgentMessages) &&
		(enabled == nil || *enabled)
}

func (d Delivery) RelaysChildDialogs() bool      { return d.sendsAutomatic(d.ChildDialogs) }
func (d Delivery) RelaysChildRests() bool        { return d.sendsAutomatic(d.ChildRests) }
func (d Delivery) ReportsTaskCompletions() bool  { return d.sendsAutomatic(d.TaskCompletions) }
func (d Delivery) ReportsDeliveryFailures() bool { return d.sendsAutomatic(d.DeliveryFailures) }

// ContinuesIdleCompactions reports whether an idle compaction that left work
// pending is followed by a continuation: unset means yes.
func (d Delivery) ContinuesIdleCompactions() bool {
	return d.IdleCompactions == nil || *d.IdleCompactions
}

// FinishCheck configures collection when the experimental Finish check is enabled.
type FinishCheck struct {
	CollectOnly bool `toml:"collect_only"`
	// Closeout extends the check to Codex rows and sorts each finished
	// session by whether it waits on the user: one that looks complete is
	// named in the notice bar, one that may still have work gets the
	// close-out prompt, and one that waits on the user is left alone. It
	// never closes a session. With CollectOnly it only logs the tier. Unset
	// means on (ClosesOut).
	Closeout *bool `toml:"closeout"`
}

// ClosesOut reports whether the finish check sorts finished sessions and
// prompts them (Closeout): unset means yes.
func (f FinishCheck) ClosesOut() bool { return f.Closeout == nil || *f.Closeout }

// FeedsBackPRs reports whether review requests, threads and conflicts on a
// session's pull request go back to it (PRFeedback).
func (w Work) FeedsBackPRs() bool { return w.PRFeedback == nil || *w.PRFeedback }

// PiOperationRules names operator-trusted commands for routine creates and
// the exact GitHub repositories where a checked PR command can also push.
type PiOperationRules struct {
	LinearIssueCreate CommandPaths `toml:"linear_issue_create"`
	PullRequestCreate CommandPaths `toml:"pull_request_create"`
	PushRepositories  []string     `toml:"push_repositories"`
}

// PiAutoMode tunes how pi's auto mode reads a call nothing else settled.
type PiAutoMode struct {
	// OwnHosts are the user's own machines, as an ssh call names them: a
	// host name or ssh config alias, or user@host to cover one login only.
	// The danger list refuses every ssh, scp, sftp and mosh call to any other
	// host. One to a host listed here, with plain options, is judged by the
	// classifier on what it runs there, told the host is the user's own.
	OwnHosts []string `toml:"own_hosts"`
	// Warn adds patterns, in the settings' rule syntax, to the gate's built-in
	// warn list: no wildcard allow rule settles a call they match, only a
	// grant or approval naming it exactly, an operation rule or the
	// classifier.
	Warn []string `toml:"warn"`
}

// CommandPaths lists the spellings of one trusted command. A call must name
// one of them exactly, and an agent can reach the same wrapper through a
// symlinked directory, so one command may need several. A single string
// still reads as one path, and an empty one as none.
type CommandPaths []string

// UnmarshalTOML accepts a path or an array of paths.
func (p *CommandPaths) UnmarshalTOML(value any) error {
	switch value := value.(type) {
	case string:
		*p = nil
		if value != "" {
			*p = CommandPaths{value}
		}
	case []any:
		paths := make(CommandPaths, 0, len(value))
		for _, item := range value {
			path, ok := item.(string)
			if !ok {
				return fmt.Errorf("expected a path, got %T", item)
			}
			paths = append(paths, path)
		}
		*p = paths
	default:
		return fmt.Errorf("expected a path or an array of paths, got %T", value)
	}
	return nil
}

type Config struct {
	PollInterval       Duration `toml:"poll_interval"`
	OutboxProbeTargets []string `toml:"outbox_probe_targets"`
	// AdoptSockets names extra tmux servers to scan for agent panes the
	// manager did not start. The default server is always scanned; this is
	// for sessions kept on a named socket.
	AdoptSockets []string `toml:"adopt_sockets"`
	// TmuxSocket is the tmux server the manager runs its own sessions on.
	// Empty takes GATE_INBOX_TMUX_SOCKET, then tmux's own default server,
	// where a managed session can be attached and driven by hand like any
	// other. Naming a socket here puts them back on a server of their own,
	// which nothing else on the machine shares.
	TmuxSocket string `toml:"tmux_socket"`
	// Editor is the command Settings opens the snippets file in, arguments
	// included. Empty falls back to $GATE_INBOX_EDITOR, then a GUI
	// editor found on PATH, then $VISUAL / $EDITOR, and last to a
	// terminal editor on PATH -- so this is an override rather than
	// something that has to be set before the file can be opened.
	Editor string `toml:"editor"`
	// NameSweepPace is how long the bulk rename sweep waits between panes.
	// Every message it sends starts a turn in somebody's live agent, so the
	// sweep is paced rather than fired at once; a slower machine or a larger
	// board wants a longer gap.
	NameSweepPace Duration `toml:"name_sweep_pace"`
	// StaleStatusAfter is how long a session may read working or starting
	// with nothing on its screen changing before its row is flagged stale:
	// the label has outlived any turn it could describe, so it is more
	// likely a misread than a long turn.
	StaleStatusAfter Duration `toml:"stale_status_after"`
	// HibernateAfter retains the age cutoff for manual parking; automatic
	// hibernation uses HibernateSensitivity instead.
	HibernateAfter       Duration     `toml:"hibernate_after"`
	HibernateSensitivity string       `toml:"hibernate_sensitivity"`
	Board                Board        `toml:"board"`
	Naming               Naming       `toml:"naming"`
	Log                  Log          `toml:"log"`
	Tracing              Tracing      `toml:"tracing"`
	Children             Children     `toml:"children"`
	Delivery             Delivery     `toml:"delivery"`
	FinishCheck          FinishCheck  `toml:"finish_check"`
	Work                 Work         `toml:"work"`
	Integrations         Integrations `toml:"integrations"`
	Hogs                 Hogs         `toml:"hogs"`
	Cost                 Cost         `toml:"cost"`
	AutoGroup            AutoGroup    `toml:"auto_group"`
	ClaudeCode           ClaudeCode   `toml:"claude_code"`
	Codex                Codex        `toml:"codex"`
	OpenCode             OpenCode     `toml:"opencode"`
	ReadyAgent           ReadyAgent   `toml:"ready_agent"`
	Relaunch             Relaunch     `toml:"relaunch"`

	// CloseCommand is a shell command run, detached, in a session's working
	// directory after the board closes it for good: a kill, a stop, an
	// archive, or a child filed away. A hibernate, restart or migration is
	// not a close and never runs it. The board ends an agent by killing its
	// window, so the agent's own session-end hooks never run; this is where
	// that work goes. Stdin carries JSON shaped like Claude Code's SessionEnd
	// hook input, with session_id set to the agent's conversation id, so an
	// existing session-end script can be named here unchanged. Its output is
	// appended to logs/close-command.log. Empty, the default, runs nothing.
	CloseCommand string `toml:"close_command"`
	// AgentNice is how much lower than the tmux server's own CPU priority
	// every launched agent runs, with everything it spawns: builds and tests
	// from agent sessions then yield to the board, the tmux server and the
	// operator's own panes on a loaded machine. Unset takes
	// DefaultAgentNice; 0 launches agents at the server's priority. See
	// LaunchNice.
	AgentNice *int `toml:"agent_nice"`
	// Extensions holds each extension's section, keyed by extension ID
	// ([extensions.<id>]). The config package does not know what is in
	// one: the extension that owns a section decodes and validates it (see
	// the public extension package), so adding an extension never means
	// editing this file.
	Extensions   map[string]map[string]any    `toml:"extensions"`
	Hosts        map[string]Host              `toml:"hosts"`
	RemoteLaunch map[string]RemoteLaunchGrant `toml:"remote_launch"`
	// MergeGate is the standing merge authority the merge-gate mod enforces
	// ([merge_gate]). Empty owners or authors turns the gate off, and the
	// mod is not loaded into launched sessions then.
	MergeGate        mergegate.Config `toml:"merge_gate"`
	PiOperationRules PiOperationRules `toml:"pi_operation_rules"`
	PiAutoMode       PiAutoMode       `toml:"pi_auto_mode"`
	// PiGateProposals is the trial in which Pi's gate proposes fixes for
	// blocks it keeps repeating ([pi_gate_proposals]). Off by default.
	PiGateProposals PiGateProposals `toml:"pi_gate_proposals"`
	// Inbox configures `gate-inbox inbox serve` ([inbox]). Its tokens are
	// never kept here: see inbox.LoadTokens.
	Inbox inbox.Config    `toml:"inbox"`
	Tools map[string]Tool `toml:"tools"`
	// Providers are the model endpoints a session can be pointed at instead
	// of its CLI's own login ([providers.<name>]). The core ships none: a
	// build or the operator names them. See docs/providers.md.
	Providers map[string]Provider `toml:"providers"`
}

// Provider is one [providers.<name>] profile: an endpoint speaking one wire
// format, the key it takes and the models it serves. A session launched on
// it has its CLI pointed there by the CLI's wiring (package providers), with
// the key read fresh at launch and never written to a row.
type Provider struct {
	// Description is shown beside the name in list_providers and the board's
	// form.
	Description string `toml:"description"`
	// Label is the name the board's new-session form shows for it, the
	// profile's name when unset. Profiles sharing a label are one choice: a
	// CLI is offered the one it can run on, so one endpoint split into a
	// profile per wire reads as the one thing it is.
	Label string `toml:"label"`
	// Wire is the protocol the CLI speaks to the endpoint: "anthropic"
	// (Messages), "responses" (OpenAI Responses) or "chat" (OpenAI Chat
	// Completions). A CLI that cannot speak it is refused this provider.
	Wire string `toml:"wire"`
	// BaseURL is the endpoint's root, without a trailing /v1: each CLI's
	// wiring adds the path its own client expects.
	BaseURL string `toml:"base_url"`
	// KeyEnv names a variable in the board's environment holding the key,
	// and KeyCommand a shell command printing it. KeyCommand wins when both
	// are set. With neither, the session gets no key.
	KeyEnv     string `toml:"key_env"`
	KeyCommand string `toml:"key_command"`
	// Models are the model names the endpoint serves. The first is the one a
	// launch that names no model runs on.
	Models []string `toml:"models"`
	// ModelPrefix is a prefix under which the endpoint routes any model
	// ("opencode-go/" for a proxy that forwards every opencode-go/<id>).
	// With it, an opencode session on the profile may run any model, not
	// only those Models lists, and opencode asks the endpoint for each as
	// ModelPrefix+name. Models are then only what the form offers, and the
	// endpoint refuses a name it does not serve. A launch may spell a model
	// with the prefix ("opencode-go/glm-5" is the profile's glm-5). Other
	// CLIs still need the model listed.
	ModelPrefix string `toml:"model_prefix"`
	// Headers are sent with every request the CLI makes to the endpoint.
	Headers map[string]string `toml:"headers"`
	// ModelInfo describes models to the CLIs that need more than a name
	// ([providers.<name>.model_info."<model>"]); unset, the wiring guesses
	// from the wire.
	ModelInfo map[string]ModelInfo `toml:"model_info"`
}

type ModelInfo = extension.ModelInfo

type Duration = extension.Duration

// HomeEnv moves everything this program keeps -- its config and its sqlite --
// somewhere else.
//
// It exists because the obvious way to do that is XDG_CONFIG_HOME, and that
// moves every other program's config too. Pointing it at a scratch directory
// to keep a trial off real state also hides gh's credentials, so the manager
// reports "gh is not authenticated" while the same shell is logged in.
const HomeEnv = "GATE_INBOX_HOME"

func Dir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(HomeEnv)); dir != "" {
		return dir, nil
	}
	return DefaultDir()
}

// DirName is the config directory's name under the user config dir.
const DirName = "gate-inbox"

// DefaultDir is the config directory when HomeEnv is unset.
func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, DirName), nil
}

func Load() (Config, error) {
	dir, err := Dir()
	if err != nil {
		return Config{}, err
	}
	return LoadDir(dir)
}

// LoadDir loads the configuration kept in dir. Session-scoped commands
// already receive the manager's config directory, so they must not resolve
// it again from a possibly different process environment.
//
// The config is the operator's overrides, kept in dir's state.db, over the
// distribution's defaults and the built-in ones. It is resolved once per
// revision of the overrides and then handed out from memory, reading the
// revision at most every revisionEvery. Until the board's
// first start imports a config.toml into the store, the config is that file,
// read as it always was.
func LoadDir(dir string) (Config, error) {
	if cfg, ok := loaded.fresh(dir, defaultsIdentity(), time.Now()); ok {
		applyTracing(cfg)
		return cfg, nil
	}
	src, err := sourceFor(dir)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", dir, err)
	}
	revision, err := src.Revision()
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", src.Name(), err)
	}
	key := loadKey{dir: dir, revision: revision, defaults: defaultsIdentity()}
	if cfg, ok := loaded.get(key); ok {
		applyTracing(cfg)
		return cfg, nil
	}
	var cfg Config
	if revision.File != "" {
		data, err := os.ReadFile(revision.File)
		if err != nil {
			return Config{}, fmt.Errorf("parse config %s: %w", revision.File, err)
		}
		if cfg, err = loadLegacy(revision.File, data); err != nil {
			return Config{}, err
		}
		revision = fileRevision(revision.File, data)
	} else {
		var overrides Overrides
		if overrides, revision, err = src.Overrides(); err != nil {
			return Config{}, err
		}
		if cfg, _, err = Resolve(overrides); err != nil {
			return Config{}, fmt.Errorf("config %s: %w", src.Name(), err)
		}
	}
	key.revision = revision
	loaded.put(key, cfg)
	applyTracing(cfg)
	return cfg, nil
}

// applyTracing hands the tracing section to the span filter. Every process
// that loads the config -- the board, a session's MCP server, a hook, a CLI
// command -- may send spans or hide paths for an extension, and this is the
// one place they all pass. validate has already checked the patterns.
func applyTracing(cfg Config) {
	_ = tracing.SetReadableRepos(cfg.Tracing.ReadableRepos)
}

// validate refuses values the board has no reading for, so a misspelt
// choice is named at startup rather than quietly drawn as the default.
func (c Config) validate() error {
	if _, err := c.Work.PageHosts(); err != nil {
		return err
	}
	if err := tracing.CheckReadableRepos(c.Tracing.ReadableRepos); err != nil {
		return fmt.Errorf("tracing.%w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Cost.SeatWeekUSD)) {
		if _, ok := sessioncost.FamilyNamed(name); !ok {
			return fmt.Errorf("cost.seat_week_usd.%s: name a model family: opus, fable, sonnet, haiku or other", name)
		}
		if v := c.Cost.SeatWeekUSD[name]; !(v > 0) || math.IsInf(v, 1) {
			return fmt.Errorf("cost.seat_week_usd.%s: use a dollar amount above 0", name)
		}
	}
	for _, target := range c.OutboxProbeTargets {
		u, err := url.Parse(target)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("outbox_probe_targets: each target must be an HTTP or HTTPS URL")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Hosts)) {
		host := c.Hosts[name]
		if name == "" || strings.ContainsFunc(name, unicode.IsControl) {
			return fmt.Errorf("hosts: invalid host name %q", name)
		}
		if host.SSH == "" || strings.HasPrefix(host.SSH, "-") ||
			strings.ContainsFunc(host.SSH, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return fmt.Errorf("hosts.%s.ssh: use an SSH alias or user@hostname", name)
		}
		if strings.HasPrefix(host.Binary, "-") || strings.ContainsFunc(host.Binary+host.Home, unicode.IsControl) {
			return fmt.Errorf("hosts.%s: invalid binary or home", name)
		}
		if host.LaunchTokenFile != "" && !ValidLaunchTokenFile(host.LaunchTokenFile) {
			return fmt.Errorf("hosts.%s.launch_token_file: use a filename under channel-keys/remote-launch", name)
		}
		if host.Repo != "" && (!filepath.IsAbs(host.Repo) || strings.ContainsFunc(host.Repo, unicode.IsControl)) {
			return fmt.Errorf("hosts.%s.repo: use an absolute path", name)
		}
	}
	digests := make(map[[sha256.Size]byte]string, len(c.RemoteLaunch))
	for _, name := range slices.Sorted(maps.Keys(c.RemoteLaunch)) {
		grant := c.RemoteLaunch[name]
		digest, err := hex.DecodeString(grant.TokenSHA256)
		if err != nil || len(digest) != sha256.Size {
			return fmt.Errorf("remote_launch.%s.token_sha256: use a 64-digit hex digest", name)
		}
		key := [sha256.Size]byte(digest)
		if other, exists := digests[key]; exists {
			return fmt.Errorf("remote_launch.%s: use a different token from %s", name, other)
		}
		digests[key] = name
		if !filepath.IsAbs(grant.Directory) {
			return fmt.Errorf("remote_launch.%s.directory: use an absolute path on this host", name)
		}
	}
	switch c.Board.Sidebar {
	case SidebarRight, SidebarLeft:
	default:
		return fmt.Errorf("board.sidebar = %q: want %q or %q", c.Board.Sidebar, SidebarRight, SidebarLeft)
	}
	names := make([]string, 0, len(c.Tools))
	for name := range c.Tools {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := checkCompactWindow(name, c.Tools[name].CompactWindow); err != nil {
			return err
		}
		if window := c.Tools[name].DefaultCompactWindow; window != 0 && (window < MinCompactWindow || window > MaxCompactWindow) {
			return fmt.Errorf("tools.%s.default_compact_window = %d: want 0 or %d to %d tokens", name, window, MinCompactWindow, MaxCompactWindow)
		}
	}
	return nil
}

// MinCompactWindow and MaxCompactWindow are the range Claude Code 2.1.304
// accepts for autoCompactWindow. A value outside it is refused here rather
// than handed to a settings file the CLI would reject.
const (
	MinCompactWindow = 100_000
	MaxCompactWindow = 1_000_000
)

func checkCompactWindow(name string, windows map[string]int) error {
	tiers := make([]string, 0, len(windows))
	for tier := range windows {
		tiers = append(tiers, tier)
	}
	slices.Sort(tiers)
	for _, tier := range tiers {
		if t := priority.Tier(tier); t == priority.Unset || !t.Valid() {
			return fmt.Errorf("tools.%s.compact_window: %q is not a tier (want urgent, high, medium, low, lower or lowest)", name, tier)
		}
		if window := windows[tier]; window < MinCompactWindow || window > MaxCompactWindow {
			return fmt.Errorf("tools.%s.compact_window.%s = %d: want %d to %d tokens", name, tier, window, MinCompactWindow, MaxCompactWindow)
		}
	}
	return nil
}

// DefaultCompactDowngradeDelay is how long a smaller window waits when
// compact_downgrade_delay is not set.
const DefaultCompactDowngradeDelay = 10 * time.Minute

// HoldsEffort reports whether a session of this tool keeps a turn's effort
// through the skills it loads.
func (t Tool) HoldsEffort() bool { return t.HoldEffort == nil || *t.HoldEffort }

// CompactDowngradeDelayOrDefault is how long a smaller window waits before
// it is written.
func (t Tool) CompactDowngradeDelayOrDefault() time.Duration {
	if t.CompactDowngradeDelay.Duration > 0 {
		return t.CompactDowngradeDelay.Duration
	}
	return DefaultCompactDowngradeDelay
}

// CompactWindowFor is the auto-compact window a session at tier gets: its
// tier's compact_window, else default_compact_window, 0 being the CLI's own.
func (t Tool) CompactWindowFor(tier priority.Tier) int {
	if window, ok := t.CompactWindow[string(tier)]; ok {
		return window
	}
	return t.DefaultCompactWindow
}

// DefaultAccountSwitchCutoff is the context, in tokens, above which a
// session moved to another account starts a new conversation rather than
// resuming its own. The cutoff is pricing, not a limit: the new account
// re-reads the whole context uncached.
const DefaultAccountSwitchCutoff = 200_000

// AccountSwitchCutoff is the context a session at tier may carry onto
// another account and still resume in place. Urgent and high sessions are
// given big windows on purpose, so they take their compact_window and pay
// to re-read that much context uncached; every other tier keeps
// DefaultAccountSwitchCutoff.
func (t Tool) AccountSwitchCutoff(tier priority.Tier) int {
	if tier == priority.Urgent || tier == priority.High {
		return max(DefaultAccountSwitchCutoff, t.CompactWindowFor(tier))
	}
	return DefaultAccountSwitchCutoff
}

// backfillToolDefaults fills fields the built-in tools gained after a
// user's config.toml was written: existing tools keep their values, but
// any field left at its zero value inherits the built-in default, and
// tools absent from the file are added. This lets older configs pick up
// new capabilities (a new prompt_flag, extra rules) without a rewrite.
func (c *Config) backfillToolDefaults() error {
	if c.Tools == nil {
		c.Tools = map[string]Tool{}
	}
	builtin, err := Default()
	if err != nil {
		return err
	}
	for name, def := range builtin.Tools {
		user, ok := c.Tools[name]
		if !ok {
			c.Tools[name] = def
			continue
		}
		c.Tools[name] = mergeTool(name, user, def)
	}
	return nil
}

// busyLineAgentsOnly, busyLineShellsOnly, busyLineEveryKind and
// busyLineWaitOnly are the busy_line patterns claude shipped with before the
// still-running tail kept a turn busy. The first is the agent wait line
// without dynamic workflows; the second added the bare "N shells still
// running" tail to it; the third read every kind of work named in that tail
// but predated dynamic workflows; the fourth is the wait line with dynamic
// workflows but without the tail. A config carrying any of them verbatim was
// written by an older release and takes the current pattern; one edited by
// hand keeps what its author wrote.
const busyLineAgentsOnly = `^[✻✳✶✽✢·✦✧+*] Waiting for \d+ background agents? to finish`

const busyLineShellsOnly = `^[✻✳✶✽✢·✦✧+*] (?:Waiting for \d+ background agents? to finish|.*· \d+ shells? still running)`

const busyLineEveryKind = `^[✻✳✶✽✢·✦✧+*] (?:Waiting for \d+ background agents? to finish|\S+ for \d.*· \d+ [^·]*still running)`

const busyLineWaitOnly = `^[✻✳✶✽✢·✦✧+*] Waiting for \d+ (?:background agents?|dynamic workflows?)`

// claudeClearCtrlL is the clear_input_keys claude shipped with before Claude
// Code 2.1.322 bound ctrl+l to clearing the screen, which leaves the composer
// as it was. A first run writes the whole default block into the operator's
// file, so a config carrying it verbatim was written by an older release and
// takes the current keys; one edited by hand keeps what its author wrote.
var claudeClearCtrlL = []string{"C-l"}

// waitingEnterToConfirmBare is the waiting pattern claude shipped with before
// the anchored one: the bare phrase, matching it anywhere in the turn. A
// config carrying it verbatim was written by an older release and takes the
// current pattern; one edited by hand keeps what its author wrote.
const waitingEnterToConfirmBare = `Enter to confirm`

// waitingEnterToConfirmCapital and limitMenuCapitalConfirm are the anchored
// legend rule and limit menu claude shipped with before Claude Code 2.1.358
// lowercased the legend to "enter to confirm · esc to exit". A config
// carrying either verbatim takes the current one; one edited by hand keeps
// what its author wrote.
const (
	waitingEnterToConfirmCapital = `(?m)^[ \x{A0}\x{2502}|]*(?:[^\n]*[,\x{B7}][ \x{A0}]*)?Enter to confirm(?:[ \x{A0}]*[,\x{B7}][^\n]*)?[ \x{A0}\x{2502}|]*$`
	limitMenuCapitalConfirm      = `(?m)^[ \t]{0,6}(?:❯[ \t]+)?\d+\.[ \t]+(?:Stop and wait for limit to reset|Wait here, then continue automatically\b[^\n]*)[ \t]*\n(?:[ \t]{0,6}(?:❯[ \t]+)?\d+\.[ \t]+[^W\n][^\n]*\n|[ \t]*\n){0,6}[ \t]*Enter to confirm ·|^[●⏺] Usage limit reached(?: again)? · continuing automatically\b[^\n]*· esc to cancel[ \t]*$`
)

// enterToConfirmLowercase is the legend a current default rule reads and
// both superseded ones above miss, which is how the upgrade finds it.
const enterToConfirmLowercase = " enter to confirm \u00b7 esc to exit"

// waitingAskLegendOneLine and waitingAskReviewOneLine are the AskUserQuestion
// patterns claude shipped with before they read a line the pane wraps. A
// config carrying either verbatim takes the current pattern, the way one
// carrying the bare phrase above does.
const (
	waitingAskLegendOneLine = `(?m)^[ \x{A0}]*Enter to select \x{B7} (?:[^\x{B7}\n]+\x{B7} )*Esc to cancel[ \x{A0}]*$`
	waitingAskReviewOneLine = `(?m)^[ \x{A0}]*Ready to submit your answers\?[ \x{A0}]*$`
)

// arrowDialogNavigateOnly is the arrow_dialog_line claude shipped with before
// the /model effort slider claimed the horizontal arrows. A config carrying it
// verbatim was written by an older release and takes the current pattern; one
// edited by hand keeps what its author wrote.
const arrowDialogNavigateOnly = `(?i)\x{B7} [^\x{B7}\n]*(?:Arrow keys|\x{2190}|\x{2192})[^\x{B7}\n]* to navigate\b`

// arrowDialogAdjust is the arrow_dialog_line claude shipped with before Claude
// Code 2.1.339's "←/→ to switch" between question tabs; it is upgraded the same
// way.
const arrowDialogAdjust = arrowDialogNavigateOnly + `|\x{2190}/\x{2192} to adjust\b`

// codexActivityCutoffWithoutQueue predates the follow-up preview above the composer.
const codexActivityCutoffWithoutQueue = `(?m)^(?:[ \t\x{2800}-\x{28ff}]*\n)*›`

// codexTurnEndRuleOnly, codexChromeLineMCPOnly and codexWorkingNoHints are
// the codex patterns shipped before codex 0.154 moved the turn end to a dim
// label under the reply and 0.157 parked hint rows above the composer. A
// config carrying any of them verbatim was written by an older release and
// takes the current pattern; one edited by hand keeps what its author wrote.
const codexTurnEndRuleOnly = `(?m)^(?:─+ Worked for [\dhms. ]+─.*|─{20,}\s*)$`

// claudeChromeLineUpdateOnly is the claude chrome_line shipped before the
// "/clear" hint under a turn-end summary was read as chrome; a config
// carrying it verbatim takes the current pattern.
const claudeChromeLineUpdateOnly = `^\s*[─q]{4,}.*$|^[\s─q]*$|^\s*✔ Update installed\b.*$`

// claudeChromeLineClearHint is the claude chrome_line shipped before the
// "8% until auto-compact" hint under a turn-end summary was read as chrome; a
// config carrying it verbatim takes the current pattern.
const claudeChromeLineClearHint = `^\s*[─q]{4,}.*$|^[\s─q]*$|^\s*✔ Update installed\b.*$|^\s*new task\? /clear to save\b.*$`

// codexTurnEndMiddot is the 0.154 turn_end, which read only a middle dot
// between the duration and the time ("Worked for 1m 5s · 02:41"). Later
// builds draw a bullet there.
const codexTurnEndMiddot = `(?m)^(?:─+ Worked for [\dhms. ]+─.*|─{20,}\s*|  (?:Worked for [\dhms ]+ · )?(?:done )?(?:[A-Z][a-z]{2} \d{1,2}(?:, \d{4})? at )?\d{1,2}:\d{2}(?: [AP]M)?(?: · (?:Local tools: |Inference: |WebSocket: |Streams?: |\d+ events received |Responses API |TTFT: |TBT: )[^\n]*)?)$`

const codexChromeLineMCPOnly = `^\s*─*\s*$|^⚠ (?:The \S+ MCP server is not logged in\. Run \x60codex mcp login \S+\x60\.|MCP startup incomplete \(failed: [^)]+\))$`

// opencodeTurnEndNoTTFT is the opencode turn_end shipped before 2.3 added the
// "· 5.1s ttft" segment to the finished-turn row. A config carrying it
// verbatim was written by an older release and takes the current pattern; one
// edited by hand keeps what its author wrote.
const opencodeTurnEndNoTTFT = `^ *[^ ┃].*· \d+(?:\.\d+)?[hms](?: \d+[hms])*(?: · [\d.]+ tok/s)?(?: {2,}.*)?$`

// codexErroredErrorOnly is the codex errored rule shipped before failed
// reconnects counted as errored. A config carrying it verbatim takes the
// current rule, so a dead session no longer reads as idle.
const codexErroredErrorOnly = `(?im)^\s*■.*\berror\b`

const codexErroredReconnectOnly = `(?im)^\s*■(?:.*\berror\b| (?:Automatic reconnect could not restore this session|app-server session could not be restored)\b)`

const codexWorkingNoHints = `(?m)^[ \t]*(?:• )?[^\n]*\([\dhms. ]+ [•·] esc to interrupt\)(?: · [^\n]*)?[ \t]*\n(?:[ \t]+└[^\n]*\n(?:[ \t]{4}[^\n]*\n)*)?[ \t\n]*\z`

// claudeErroredIndented is the Claude errored rule shipped before indented
// tool output stopped counting. A config carrying it verbatim takes the
// current rule.
const claudeErroredIndented = `(?im)^\s*error:`

// mergeTool returns user with any zero-value field filled from def.
//
// Shell is deliberately not among them. "terminal" is a plausible name for
// a hand-rolled agent block, and backfilling the flag onto one would take
// the user's own tool out of the pickers and refuse to prompt it, without
// saying so. A block is a shell only where its author wrote that.
func mergeTool(name string, user, def Tool) Tool {
	fill := func(dst *string, src string) {
		if *dst == "" {
			*dst = src
		}
	}
	fill(&user.Command, def.Command)
	fill(&user.ReviveCommand, def.ReviveCommand)
	fill(&user.ModelFlag, def.ModelFlag)
	fill(&user.DefaultModel, def.DefaultModel)
	fill(&user.DefaultEffort, def.DefaultEffort)
	if user.HoldEffort == nil {
		user.HoldEffort = def.HoldEffort
	}
	fill(&user.ModelsCommand, def.ModelsCommand)
	if len(user.Models) == 0 {
		user.Models = def.Models
	}
	fill(&user.AccountEnv, def.AccountEnv)
	fill(&user.AccountSecret, def.AccountSecret)
	fill(&user.AccountCommand, def.AccountCommand)
	fill(&user.AccountsCommand, def.AccountsCommand)
	fill(&user.PromptFlag, def.PromptFlag)
	fill(&user.PromptMode, def.PromptMode)
	if len(user.TypedPromptPrefixes) == 0 {
		user.TypedPromptPrefixes = def.TypedPromptPrefixes
	}
	if len(user.InterruptKeys) == 0 {
		user.InterruptKeys = def.InterruptKeys
	}
	if len(user.DismissKeys) == 0 {
		user.DismissKeys = def.DismissKeys
	}
	if len(user.ClearInputKeys) == 0 {
		user.ClearInputKeys = def.ClearInputKeys
	}
	if len(user.StashInputKeys) == 0 {
		user.StashInputKeys = def.StashInputKeys
	}
	fill(&user.StashedLine, def.StashedLine)
	if user.EchoBudget.Duration <= 0 {
		user.EchoBudget = def.EchoBudget
	}
	if user.CompactDowngradeDelay.Duration <= 0 {
		user.CompactDowngradeDelay = def.CompactDowngradeDelay
	}
	fill(&user.SessionIDFlag, def.SessionIDFlag)
	fill(&user.AddDirFlag, def.AddDirFlag)
	fill(&user.SkipPermissionsFlag, def.SkipPermissionsFlag)
	fill(&user.ResumeByIDCommand, def.ResumeByIDCommand)
	fill(&user.ResumePickerCommand, def.ResumePickerCommand)
	fill(&user.ForkCommand, def.ForkCommand)
	fill(&user.ForkDialogOption, def.ForkDialogOption)
	if len(user.ForkDialogKeys) == 0 {
		user.ForkDialogKeys = def.ForkDialogKeys
	}
	fill(&user.SessionStore, def.SessionStore)
	fill(&user.TrustStore, def.TrustStore)
	fill(&user.RenameCommand, def.RenameCommand)
	user.SkipRenameDirective = user.SkipRenameDirective || def.SkipRenameDirective
	user.TypeAhead = user.TypeAhead || def.TypeAhead
	user.LaunchInPlace = user.LaunchInPlace || def.LaunchInPlace
	user.SkipPermissionsTrustsDir = user.SkipPermissionsTrustsDir || def.SkipPermissionsTrustsDir
	user.InputBetweenRules = user.InputBetweenRules || def.InputBetweenRules
	fill(&user.TrustFlag, def.TrustFlag)
	fill(&user.SkipPermissionsTrustOption, def.SkipPermissionsTrustOption)
	fill(&user.MCP, def.MCP)
	fill(&user.StatusSource, def.StatusSource)
	fill(&user.DefaultStatus, def.DefaultStatus)
	fill(&user.ActivityCutoff, def.ActivityCutoff)
	fill(&user.InputLine, def.InputLine)
	fill(&user.ProviderModelLine, def.ProviderModelLine)
	fill(&user.TurnEnd, def.TurnEnd)
	fill(&user.ChromeLine, def.ChromeLine)
	fill(&user.BlockedLine, def.BlockedLine)
	fill(&user.TrailingNote, def.TrailingNote)
	fill(&user.IdleCompactionLine, def.IdleCompactionLine)
	fill(&user.BusyLine, def.BusyLine)
	fill(&user.LimitLine, def.LimitLine)
	fill(&user.LimitMenu, def.LimitMenu)
	fill(&user.ErrorLine, def.ErrorLine)
	fill(&user.RetryLine, def.RetryLine)
	fill(&user.ScrolledLine, def.ScrolledLine)
	fill(&user.JumpToBottomKey, def.JumpToBottomKey)
	fill(&user.ArrowDialogLine, def.ArrowDialogLine)
	fill(&user.DialogStepRow, def.DialogStepRow)
	fill(&user.DialogStepEntry, def.DialogStepEntry)
	if name == "codex" {
		if user.ActivityCutoff == `(?m)^›` || user.ActivityCutoff == codexActivityCutoffWithoutQueue {
			user.ActivityCutoff = def.ActivityCutoff
		}
		if user.ChromeLine == `^\s*─*\s*$` || user.ChromeLine == codexChromeLineMCPOnly {
			user.ChromeLine = def.ChromeLine
		}
		if user.TurnEnd == codexTurnEndRuleOnly || user.TurnEnd == codexTurnEndMiddot {
			user.TurnEnd = def.TurnEnd
		}
	}
	if name == "opencode" && user.TurnEnd == opencodeTurnEndNoTTFT {
		user.TurnEnd = def.TurnEnd
	}
	if name == "claude" && (user.BusyLine == busyLineAgentsOnly || user.BusyLine == busyLineShellsOnly || user.BusyLine == busyLineEveryKind || user.BusyLine == busyLineWaitOnly) {
		user.BusyLine = def.BusyLine
	}
	if name == "claude" && (user.ChromeLine == claudeChromeLineUpdateOnly || user.ChromeLine == claudeChromeLineClearHint) {
		user.ChromeLine = def.ChromeLine
	}
	if name == "claude" && (user.ArrowDialogLine == arrowDialogNavigateOnly || user.ArrowDialogLine == arrowDialogAdjust) {
		user.ArrowDialogLine = def.ArrowDialogLine
	}
	if name == "claude" && user.LimitMenu == limitMenuCapitalConfirm {
		user.LimitMenu = def.LimitMenu
	}
	if name == "claude" && slices.Equal(user.ClearInputKeys, claudeClearCtrlL) {
		user.ClearInputKeys = def.ClearInputKeys
	}
	if len(user.Rules) == 0 {
		user.Rules = def.Rules
	} else if name == "claude" {
		for i, rule := range user.Rules {
			if rule.State != "errored" || rule.Pattern != claudeErroredIndented {
				continue
			}
			for _, current := range def.Rules {
				if current.State == "errored" {
					user.Rules[i] = current
					break
				}
			}
		}
		upgradeBareEnterToConfirm(user.Rules, def.Rules)
		upgradeOneLineAskRules(user.Rules, def.Rules)
		user.Rules = withAskUserQuestionRules(user.Rules, def.Rules)
	} else if name == "opencode" {
		user.Rules = withDialogRules(user.Rules, def.Rules, opencodeDialogSamples)
		user.Rules = withRuleInState(opencodeLostServerSample, user.Rules, def.Rules, "errored")
	} else if name == "codex" {
		user.Rules = withDialogRules(user.Rules, def.Rules, codexDialogSamples)
		for i, rule := range user.Rules {
			if rule.State == "errored" && (rule.Pattern == codexErroredErrorOnly || rule.Pattern == codexErroredReconnectOnly) {
				for _, current := range def.Rules {
					if current.State == "errored" {
						user.Rules[i] = current
						break
					}
				}
				continue
			}
			if rule.State != "working" || (rule.Pattern != `(?m)esc to interrupt\b` && rule.Pattern != codexWorkingNoHints) {
				continue
			}
			for _, current := range def.Rules {
				if current.State == "working" {
					user.Rules[i] = current
					break
				}
			}
		}
	}
	return user
}

// askUserQuestionSamples are lines Claude Code draws on an AskUserQuestion
// dialog: the keybinding legend under a question, and the question the
// review page a stepper dialog ends on asks in place of a legend. They are
// the samples, not the rules: a config written before the dialog was
// recognized keeps its own rules forever, and one of them reading a line is
// what says that page is already covered. A user who wrote a different
// pattern that matches it keeps theirs.
const askUserQuestionLegend = "Enter to select \u00b7 \u2191/\u2193 to navigate \u00b7 Esc to cancel"
const askUserQuestionReview = "Ready to submit your answers?"

// The legend as a 40-column pane draws it, and the review question as a
// 24-column one does.
const (
	askUserQuestionLegendWrapped = "Enter to select \u00b7 \u2191/\u2193 to navigate \u00b7 Esc\nto cancel"
	askUserQuestionReviewWrapped = "Ready to submit your\nanswers?"
)

// oneLineAskRules maps each superseded one-line pattern to the wrapped line
// its replacement has to read.
var oneLineAskRules = map[string]string{
	waitingAskLegendOneLine: askUserQuestionLegendWrapped,
	waitingAskReviewOneLine: askUserQuestionReviewWrapped,
}

// The legends Claude Code 2.1.339 draws on a question and on its free-text row.
const (
	askUserQuestionLegend339   = "\u2191/\u2193 to navigate \u00b7 \u2190/\u2192 to switch \u00b7 Enter to select \u00b7 Esc to cancel"
	askUserQuestionFreeText339 = "Enter to submit \u00b7 ctrl+g to edit in \nnano \u00b7 Esc to cancel"
)

// The same legends as Claude Code 2.1.341 and later draw them, lowercased, at
// full width and at a width that drops the navigation segments. A config whose
// question rules read only the capitalised legend takes the current rule.
const (
	askUserQuestionLegendLower   = "\u2191/\u2193 to navigate \u00b7 \u2190/\u2192 to switch \u00b7 enter to select \u00b7 esc to cancel"
	askUserQuestionNarrowLower   = "enter to select \u00b7 esc to cancel"
	askUserQuestionFreeTextLower = "enter to submit \u00b7 ctrl+g to edit in \nnano \u00b7 esc to cancel"
)

var askUserQuestionSamples = []string{askUserQuestionLegend, askUserQuestionReview, askUserQuestionLegend339, askUserQuestionFreeText339,
	askUserQuestionLegendLower, askUserQuestionNarrowLower, askUserQuestionFreeTextLower}

// upgradeBareEnterToConfirm swaps the superseded bare phrase, and the
// anchored rule that read only "Enter to confirm", for whichever default rule
// reads the legend in either case, in place, so the rule keeps the position
// its author gave it and the rest of the block is left as written.
func upgradeBareEnterToConfirm(user, def []Rule) {
	for i, r := range user {
		if r.State != "waiting" || r.Pattern != waitingEnterToConfirmBare && r.Pattern != waitingEnterToConfirmCapital {
			continue
		}
		for _, d := range def {
			if d.State != "waiting" {
				continue
			}
			if re, err := regexp.Compile(d.Pattern); err == nil && re.MatchString(enterToConfirmLowercase) {
				user[i] = d
				break
			}
		}
	}
}

// upgradeOneLineAskRules swaps each superseded one-line pattern for the
// default rule that reads the same line wrapped, in place.
func upgradeOneLineAskRules(user, def []Rule) {
	for i, r := range user {
		wrapped, superseded := oneLineAskRules[r.Pattern]
		if r.State != "waiting" || !superseded {
			continue
		}
		for _, d := range def {
			if d.State != "waiting" {
				continue
			}
			if re, err := regexp.Compile(d.Pattern); err == nil && re.MatchString(wrapped) {
				user[i] = d
				break
			}
		}
	}
}

// codexDialogSamples are trust-dialog legends recognized after the tool block shipped.
var codexDialogSamples = []string{
	"enter continue \u00b7 esc quit",
	"enter continue \u00b7 esc back",
	"t trust \u00b7 esc back",
}

// opencodeDialogSamples are the rows of opencode's two blocking overlays: the
// banner and legend of a permission ask, and the legend of the select prompt an
// agent raises to ask its own question. Both dialogs were recognized after the
// tool block shipped, so a config written before either one carries a rules
// array with no waiting rule in it at all and reads a blocked session as
// working off the spinner row above the overlay.
var opencodeDialogSamples = []string{
	"\u25b3 Permission required",
	"ctrl+f fullscreen  \u21c6 select  enter confirm",
	"\u2191\u2193 select  enter submit  esc dismiss",
	"  \u2503  Questions",
}

// withAskUserQuestionRules adds the built-in rule for each page of that
// dialog to a user's claude rules when none of them recognize it, keeping it
// among the waiting rules that lead the list.
func withAskUserQuestionRules(user, def []Rule) []Rule {
	return withDialogRules(user, def, askUserQuestionSamples)
}

// withDialogRules adds the built-in waiting rule for each sample line a user's
// rules do not already read, keeping the additions among the waiting rules that
// lead the list.
func withDialogRules(user, def []Rule, samples []string) []Rule {
	for _, sample := range samples {
		user = withRuleFor(sample, user, def)
	}
	return user
}

// opencodeLostServerSample is the overlay an opencode TUI shows while it
// has lost its server, which a config written before the shared server
// existed reads as working off the spinner behind it.
const opencodeLostServerSample = "Reconnecting to the server automatically."

func withRuleFor(sample string, user, def []Rule) []Rule {
	return withRuleInState(sample, user, def, "waiting")
}

// withRuleInState adds the built-in rule in state that recognizes sample to
// user's rules when none of theirs in that state does, right after the
// waiting rules that lead the list.
func withRuleInState(sample string, user, def []Rule, state string) []Rule {
	for _, r := range user {
		if r.State != state {
			continue
		}
		re, err := regexp.Compile(r.Pattern)
		if err == nil && re.MatchString(sample) {
			return user
		}
	}
	for _, d := range def {
		if d.State != state {
			continue
		}
		re, err := regexp.Compile(d.Pattern)
		if err != nil || !re.MatchString(sample) {
			continue
		}
		at := 0
		for at < len(user) && user[at].State == "waiting" {
			at++
		}
		out := make([]Rule, 0, len(user)+1)
		out = append(out, user[:at]...)
		out = append(out, d)
		return append(out, user[at:]...)
	}
	return user
}

// retiredSections are sections an older build read and this one does not. A
// config that still has one loads as if it did not, with a warning, so an
// upgrade never costs anybody their board.
var retiredSections = []string{"supervisor"}

// Default returns the built-in configuration without touching the filesystem.
func Default() (Config, error) {
	cfg, err := builtinConfig()
	if err != nil {
		return Config{}, err
	}
	return cloneConfig(cfg), nil
}

// builtinConfig is the built-in configuration, decoded once: every resolve
// backfills tools from it, and decoding the text again each time was a fifth
// of a process's first load.
var builtinConfig = sync.OnceValues(func() (Config, error) {
	var cfg Config
	if _, err := toml.Decode(defaultConfig, &cfg); err != nil {
		return Config{}, err
	}
	cfg.applyDefaults()
	return cfg, nil
})

func (c *Config) applyDefaults() {
	if c.OutboxProbeTargets == nil {
		c.OutboxProbeTargets = slices.Clone(netwatch.DefaultTargets)
	}
	if c.PollInterval.Duration <= 0 {
		c.PollInterval.Duration = 2 * time.Second
	}
	if c.NameSweepPace.Duration <= 0 {
		c.NameSweepPace.Duration = defaultNameSweepPace
	}
	if c.StaleStatusAfter.Duration <= 0 {
		c.StaleStatusAfter.Duration = defaultStaleStatusAfter
	}
	if c.Children.AutoArchiveAfter.Duration <= 0 {
		c.Children.AutoArchiveAfter.Duration = defaultChildAutoArchive
	}
	if c.Children.FinishedGrace.Duration <= 0 {
		c.Children.FinishedGrace.Duration = defaultFinishedChildGrace
	}
	c.Hogs.applyDefaults()
	c.PiGateProposals.applyDefaults()
	c.Board.Sidebar = strings.ToLower(strings.TrimSpace(c.Board.Sidebar))
	if c.Board.Sidebar == "" {
		c.Board.Sidebar = SidebarRight
	}
	if c.Board.OfferCLIOnLimit == nil {
		offer := true
		c.Board.OfferCLIOnLimit = &offer
	}
	if c.Tools == nil {
		c.Tools = map[string]Tool{}
	}
	for name, tool := range c.Tools {
		if tool.DefaultStatus == "" {
			tool.DefaultStatus = "idle"
			c.Tools[name] = tool
		}
	}
}

// DefaultAgentNice is the nice increment agents launch at when agent_nice
// is unset.
const DefaultAgentNice = 10

// maxNice is the lowest priority a Unix process can be given.
const maxNice = 19

// LaunchNice is the nice increment agent launches take: agent_nice, or
// DefaultAgentNice when it is unset, held to 0..19. It is never negative, so
// an agent never runs above the priority of the server that starts it, and 0
// turns the lowering off. Only Linux and macOS lower a launch; elsewhere this
// is 0.
func (c Config) LaunchNice() int {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return 0
	}
	if c.AgentNice == nil {
		return DefaultAgentNice
	}
	return min(max(*c.AgentNice, 0), maxNice)
}

// ToolNames lists the configured tools by name, so a sentence naming them
// reads the same on every run.
func (c Config) ToolNames() []string {
	names := make([]string, 0, len(c.Tools))
	for name := range c.Tools {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// ShellTool returns the first shell block by name, making the choice stable
// when a user configures more than one.
func (c Config) ShellTool() (string, Tool, bool) {
	chosen := ""
	for name, tool := range c.Tools {
		if tool.Shell && (chosen == "" || name < chosen) {
			chosen = name
		}
	}
	if chosen == "" {
		return "", Tool{}, false
	}
	return chosen, c.Tools[chosen], true
}

const defaultConfig = `poll_interval = "2s"

# The tmux server sessions run on. Unset, they run on tmux's own default
# server, so "tmux ls" lists them and "tmux attach -t gi_<id>" reaches one.
# Naming a socket here gives them a server nothing else shares, reachable
# only as "tmux -L <socket>".
# tmux_socket = "gate-inbox"

# Sessions another session spawned. A child whose pane has exited is archived
# as soon as its report to the parent lands, if it was at rest when it exited;
# one that never reported, or whose pane went mid-turn, is kept this long
# after it exits, then archived too. A child with a live pane is
# never swept, whatever it reads as. The parent's badge goes on
# counting them as "(+N done)".
# [children]
# auto_archive_after = "30m"
# Opt in to keep a child that ends its turn with background work still
# running from waking its parent: the notice goes in with the parent's next
# message instead, and the child's finish, error or exit when that work ends
# still wakes it. A parent with no other mail then hears nothing until then.
# Needs [delivery] coalesce on.
# quiet_background_rest = false

# How queued messages reach a session. With coalesce on, a session that has
# several messages waiting when it comes to rest reads them all in one turn,
# oldest first, each under its own header and seal, instead of one turn per
# message. Nothing is held back to make a batch: the first goes in exactly
# when it would on its own. Your own messages, interrupts, dialog relays,
# approvals and a parent's instructions are always typed in on their own.
# Set it false to go back to one message per turn.
# [delivery]
# coalesce = true
# Set automatic_agent_messages false to turn off all four automatic notices,
# or set individual options false. Explicit sends and reads remain available.
# automatic_agent_messages = true
# child_dialogs = true
# child_rests = true
# task_completions = true
# delivery_failures = true
# After Claude Code compacts a resting session that still had background
# tasks or live child sessions, type it one prompt to check on them and
# carry on. Set it false to leave such sessions alone.
# idle_compactions = true

# Save Finish check candidates locally for review. closeout, on unless set
# false, also checks Codex rows and sorts each finished session: one that
# looks complete is named in the notice bar, one that may still have work
# gets a prompt to finish or hand it off, and one waiting on you is left
# alone. It never closes a session.
# [finish_check]
# collect_only = true
# closeout = false

# The board's layout. sidebar is the side of the frame the sessions list sits
# on, "right" or "left"; the session's pane takes the other side. Settings
# can pick the other side on one machine, and picking this value there again
# goes back to following this file. offer_cli_on_limit has the usage-limit
# card offer the other CLIs as well as another subscription of the same one;
# the subscription stays the default. Set it false to offer only that.
# [board]
# sidebar = "right"
# offer_cli_on_limit = true

# The board uses conversation titles for names and never asks a session to
# name itself. true asks every session at launch.
# [naming]
# ask = true

# The pull requests and tickets sessions are on. One that is over -- merged,
# closed, completed, cancelled -- stays on the board this long after you first
# see it that way, then leaves the rail and the counts for good.
# [work]
# settle_after = "24h"
# Return human review requests, unresolved current-commit threads and confirmed
# merge conflicts through the same guarded inbox, with two prompts per kind.
# Use one feedback source per PR; independent external watchers can duplicate it.
# On unless set false; it needs the GitHub integration.
# pr_feedback = false
#
# Your own page hosts. A shell command a session runs that matches publish is
# a publish, and every address in its output that matches url is a page the
# session published, listed on its row. A group named id in url is the page's
# identity, so a new version's address replaces the old one; title, optional,
# captures the page's title in its first group. id, optional, captures the
# page's identity from the result in its first group instead, for a link that
# changes with every version. Each pattern needs some plain
# text every match contains, such as the host or command name.
# [[work.artifact_hosts]]
# name = "pages"
# publish = 'pagectl publish'
# url = 'https://pages\.example\.com/p/(?P<id>[A-Za-z0-9_-]+)'
# title = '"title":\s*"([^"]+)"'

# Your own Claude Code config. While the board runs it keeps its hooks in
# ~/.claude/settings.json and an MCP server named gate-inbox in ~/.claude.json
# (or the ones under CLAUDE_CONFIG_DIR), so a claude started outside the board
# reports status and gets the board's tools once the board adopts it. Both
# stay silent in any session the board has not adopted. false removes them,
# and so does switching "claude code setup" off in Settings.
# [claude_code]
# setup = true
#
# true has every claude the board launches reach the board's tools through
# one shared server, gate-inbox mcp-serve, which the board starts, instead
# of a server process of its own.
# shared_mcp = false

# Your own Codex config. While the board runs, on a machine with codex
# installed, it keeps its hook entries in
# config.toml under CODEX_HOME or ~/.codex, so a codex started outside the
# board reports status and hears the board's steering once the board adopts
# it. The permission hook allows routine messages to a direct parent or child.
# They do nothing in any codex session the board does not hold. Codex
# asks you to trust new hooks once ("Hooks need review"). false removes them,
# and so does "gate-inbox codex-hooks uninstall".
# [codex]
# setup = true

# Your own OpenCode config. While the board runs it keeps a plugin in
# OpenCode's global plugins directory (~/.config/opencode/plugins, or the one
# under OPENCODE_CONFIG_DIR or XDG_CONFIG_HOME), so an opencode started
# outside the board speaks as its row and gets the board's steering once the
# board adopts it. It does nothing in any session the board has not adopted.
# false removes it.
#
# server is how a launched opencode session gets its server: "shared"
# attaches every session to one server per board, so each costs only its
# TUI; "standalone" gives each a private server, about 300 MB more apiece.
# The shared server needs the plugin, so setup = false means standalone.
# [opencode]
# setup = true
# server = "shared"

# The diagnostic log. It is a file log only -- this program owns the
# terminal, so nothing is ever printed to the screen. "gate-inbox
# --log-path" prints where it is written.
# [log]
# level = "info"          # off, error, warn, info, debug, trace
# file = ""               # default: <config dir>/logs/gate-inbox.log
# max_size_mb = 8         # rotate once the active file reaches this
# max_backups = 5         # rotated files kept, oldest deleted first
# max_total_mb = 48       # hard cap on everything this log holds
# no_compress = false     # rotated files are gzipped by default
#
# level = "trace" is the only setting under which captured pane text
# reaches the log, and secrets are scrubbed even then.

# What traces say once GATE_INBOX_TRACES is on. Every path a span carries
# is hashed under this install's key (trace.key), and a directory is not
# sent at all, unless it lies inside a checkout whose origin is a github.com
# repository matching one of these owner/name globs: then it is sent as
# "owner/name:path/in/repo", with nothing above the checkout.
# [tracing]
# readable_repos = []     # e.g. ["acme/*", "other/widgets"]

# The editor Settings opens the snippets file in, arguments allowed:
# "code -n", or "open -a 'Visual Studio Code'". Quotes group an argument
# that carries a space; the line is run directly, never through a shell.
# Left unset, Gate Inbox takes $GATE_INBOX_EDITOR, then the first GUI editor
# on PATH (code, cursor, windsurf, zed, subl, idea), then $VISUAL or $EDITOR,
# and last a terminal editor on PATH (nvim, vim, nano, vi). Setting this is
# how you override that order, not how you switch the editor on.
# editor = "code"

# Rules are matched top-down against the visible pane text (ANSI stripped);
# first match wins, except a matching waiting rule outranks a working match.
# A limit_line match is errored even when a turn-end summary or a limit
# dialog would otherwise settle the turn.
# When no rule matches, the newest turn decides:
# the content region is the text above the last activity_cutoff match
# (the tool's input box). If the region's last content line — skipping
# chrome_line matches (blanks, separators, input-box borders) — is a
# turn_end marker, the turn just ended: finished, even when its prose
# asks a question, because waiting is a dialog and only a rule sees one.
# A blocked_line there (e.g. an interrupt banner) derives waiting. Otherwise default_status
# applies, and a region whose newest content lines changed since the
# previous poll counts as working (streaming output often renders without
# any spinner). Only the newest lines count, so a prompt someone is writing
# -- which grows the input box and scrolls the oldest rows off the top of
# the pane -- is not mistaken for output. A turn
# that closes without any turn_end marker still resolves: when a working
# region stops changing and nothing matches, it is finished.
#
# None of that runs while a scrolled_line match says the tool has parked
# its own viewport above the live bottom: the visible screen is history
# then, and a session holds the status it already had until the viewport
# comes back.

[tools.claude]
command = "claude"
# text typed mid-turn is queued and read after the running tool call, so a
# message need not wait for the turn to end
type_ahead = true
# Escape stops a running turn; a second one opens the rewind menu, so
# Gate Inbox never sends it twice for one message
interrupt_keys = ["Escape"]
# Escape declines a permission prompt and cancels an AskUserQuestion; it is
# what dismiss_dialog sends, and only while such a dialog is showing
dismiss_keys = ["Escape"]
# claude 2.1.322: ctrl+s stashes the composer, pasted text included, and claude
# puts the stash back by itself once the next prompt is submitted, so a draft
# left standing is set aside while a queued message goes in. It draws
# "› stashed" while a stash is held; stashing then would overwrite it.
stash_input_keys = ["C-s"]
stashed_line = "› stashed"
# claude 2.1.322: ctrl+u deletes the composer row behind the caret, or the line
# break before it, and does nothing to an empty composer. After ctrl+e, one per
# row and line break of a draft thirteen rows tall empties it, pasted-text
# placeholders included, and the board types back no taller draft. These clear
# the queued message's own copy, and a draft when the stash is taken, which is
# then typed back. (ctrl+l is bound to clearing the screen and leaves the
# composer as it was.)
clear_input_keys = [
  "C-e",
  "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u",
  "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u", "C-u",
  "C-u", "C-u", "C-u", "C-u", "C-u",
]
# claude 2.1.263: --model <model>
model_flag = "--model"
# A spawn into a repository claude has already accepted the trust dialog for
# (its projects entry in ~/.claude.json, or under CLAUDE_CONFIG_DIR) opens
# there, rather than in the caller's directory with an instruction to change
# into it, so it loads that repository's settings and MCP servers.
trust_store = "claude"
# Named subscriptions are off: a session runs on claude's own stored login.
# To launch on a named account instead, say where its token comes from.
# claude reads a token from account_env ahead of its own login; {account} is
# the account name in upper case, and {secret} the name account_secret made.
#
# account_env = "CLAUDE_CODE_OAUTH_TOKEN"
# account_secret = "CLAUDE_OAUTH_TOKEN_{account}"
# account_command = "pass show claude/{secret}"
# accounts_command = "pass ls claude"
# Priority-scaled auto-compaction is off: every session compacts at claude's
# own window. To let the sessions that matter most keep more context, give a
# window in tokens (100000 to 1000000) per tier; the tier is the one the board
# sorts by, and a tier left out, like a session with no tier, takes
# default_compact_window, or claude's own when that is 0. It is written as
# autoCompactWindow into the session's own settings file, which claude 2.1.310
# reads at launch only: a tier changed mid-session applies at the next revive
# or restart. CLAUDE_CODE_AUTO_COMPACT_WINDOW in the environment overrides it.
# A raise in tier applies on the next poll; a drop waits
# compact_downgrade_delay and is dropped if the tier goes back up first, so a
# tier lowered by mistake costs nothing. Board extensions that compact by tier
# read the same held tier, live.
#
# compact_window = { urgent = 600000, high = 300000 }
# default_compact_window = 400000
compact_downgrade_delay = "10m"
# Wide tables and code blocks wrap in fullscreen rather than scroll sideways:
# every session launches with CLAUDE_CODE_HORIZONTAL_SCROLL=0 (claude 2.1.354).
# true keeps claude's sideways scrolling, or whatever your own settings.json
# says, from each session's next launch.
#
# horizontal_scroll = true
# claude has no command that prints these; they are the documented aliases.
# The 1M-context variants sit beside the bare ones because an explicit --model
# overrides the operator's settings.json default: picking "opus" for someone
# who defaults to "opus[1m]" drops that session to the standard window, and
# nothing says so until it compacts early.
models = ["sonnet", "sonnet[1m]", "opus", "opus[1m]", "haiku"]
# revive (v) launches a new session with this id, so it can later resume
# that exact conversation regardless of what else ran in the directory
session_id_flag = "--session-id"
# a spawn whose pane opens outside the directory it asked for is granted
# that directory too, so its first write there is not denied
add_dir_flag = "--add-dir"
# a session launched with "skip permissions" on runs with no permission prompts
skip_permissions_flag = "--dangerously-skip-permissions"
# that flag does not answer the startup workspace-trust dialog (2.1.326), so a
# skip-permissions session takes this choice on it, picked by the board
skip_permissions_trust_option = "Yes, I trust this folder"
resume_by_id_command = "claude --resume {id}"
resume_picker_command = "claude --resume"
fork_command = "claude --resume {id} --fork-session --session-id {new_id} --name {name}"
# Resuming a large conversation opens a dialog offering a summary instead,
# with the summary preselected -- and a fork answered that way keeps a
# summary rather than the responses it was made for. The manager picks the
# full-session option itself; the keys move one row down from where the
# dialog opens and confirm.
fork_dialog_option = "Resume full session as-is"
fork_dialog_keys = ["Down", "Enter"]
# fallback when a session predates id tracking: resumes the last conversation there
revive_command = "claude --continue"
# r asks the session to name itself with this instead of guessing from the
# transcript: /rename is a project command that runs gate-inbox rename
rename_command = "/rename"
# hooks report status events directly; the pane rules below stay as fallback
status_source = "claude-hooks"
default_status = "idle"
activity_cutoff = "(?m)^❯"
turn_end = "^[✻✳✶✽✢·✦✧+*] \\S+ for \\d.*$"
# Box borders, plus the right-aligned "✔ Update installed · Restart to
# update" banner claude draws above the composer once a CLI update has been
# staged. Unmatched it becomes the region's last content line and is not a
# turn_end marker, so every verdict collapses to default_status with
# matched=false -- and matched is what a claude-hooks session depends on:
# only a matched pane verdict talks a stale "working" hook file back down,
# and inbox delivery never fires while a session reads working.
#
# Chrome and not trailing_note on purpose. trailing_note is sticky -- the
# first match makes settledBelow skip everything after it, so a newer turn
# streaming below the banner would still read finished -- and only
# chrome_line is consulted by lastContentIndex, so only chrome_line keeps the
# banner from masking a blocked_line interrupt above it.
#
# The right-aligned "new task? /clear to save 177.6k tokens" and "8% until
# auto-compact" hints claude draws under a turn-end summary once the context
# is large are chrome for the same reason.
chrome_line = "^\\s*[─q]{4,}.*$|^[\\s─q]*$|^\\s*✔ Update installed\\b.*$|^\\s*new task\\? /clear to save\\b.*$|^\\s*\\d+% until auto-compact\\b.*$"
blocked_line = "Interrupted ·"
# recap blocks ("※ recap: …") render below the turn-end summary
trailing_note = "^※"
# Claude Code compacts a conversation left idle after its turn ended (about
# 55 minutes on, before the prompt cache expires) and redraws the summary,
# the files it read, background tasks still running ("● Task \"…\" still
# running in background") and restored skills under the turn-end summary,
# closed by this notice. Those rows are not a newer turn: the turn reads as
# it did before the compaction, background while a shell it left runs.
# Anchored at column 0, where only Claude draws it; a reply quoting it is
# indented under its bullet.
idle_compaction_line = "^\\S Compacted while idle\\b"
# Background work outlives the turn that started it, so the newest turn
# stays busy while any of it is pending. While background agents or dynamic
# workflows are pending, Claude replaces the turn-end summary with its own
# wait line ("✻ Waiting for 2 background agents to finish", "✻ Waiting for 1
# background agent and 1 dynamic workflow to finish"). Shells, monitors, MCP
# tasks and background tasks that keep running after the turn are named in a
# tail on the summary itself ("✻ Worked for 0s · done 4:28 AM · 8 shells, 2
# monitors still running"): the process is still running in the terminal, so
# the gate stays working rather than reading finished.
busy_line = "^[✻✳✶✽✢·✦✧+*] (?:Waiting for \\d+ (?:background agents?|dynamic workflows?)|\\S+ for \\d.*· \\d+ [^·]*still running)"
# A usage/rate-limit banner sits above the turn-end summary. Claude 2.1.326
# draws its API-error messages under the tool-result marker ("  ⎿  You're out
# of usage credits · ..."), and the wording past "You've hit your" is its own
# list of limit messages: out of usage credits or extra usage, the org out of
# usage or paused, an allocation disabled by an admin, a group limit of $0, a
# seat without usage, and a model that requires usage credits. Those match
# only under the marker at Claude's own two-column indent, so a reply bullet,
# a list, or an indented quote of the row (a code block in a reply) does not.
# "⚠ Usage limit reached · wrapping up" is the footer status Claude shows
# while it finishes the current step on a spent account before stopping. It
# counts only right below the input box's bottom rule, where the footer sits,
# so a reply ending on that text or a draft in the composer does not.
limit_line = "(?m)You've hit your .+limit|^  ⎿  (?:You've reached your .+limit|You're out of (?:usage credits|extra usage)|Your org(?:anization)? is out of usage|Your organization's usage credit cap is reached|Usage is paused for your organization|Your usage allocation has been disabled by your admin|Your group's usage limit is set to \\$0|Your seat type doesn't include (?:extra )?usage|(?:Fable|Haiku|Mythos|Opus|Sonnet)(?: [^·\\n]{1,40})? requires usage credits\\b)|^─{4,}[ \\t]*\\n[ \\t]*⚠[ \\t]+Usage limit reached · wrapping up\\b"
# Claude's limit menu ("What do you want to do?" with "1. Stop and wait for
# limit to reset" and "2. Wait here, then continue automatically at ...") is
# a limit, not a dialog for anybody to answer. Submitting a turn to an account
# already known to be spent opens it with no new banner, so the only banner on
# screen is an older one above the prompt, and the menu alone says the turn
# hit the limit. Choosing to wait leaves "Usage limit reached · continuing
# automatically at ... · esc to cancel" in its place ("Usage limit reached
# again · ..." once the wait is re-armed), which parks the session until the
# reset. Only the menu itself matches: an option row followed, past other
# option rows and blanks, by the menu's own "Enter to confirm ·" legend (in
# either case: 2.1.358 lowercases it), which a reply listing the same options
# does not draw. The wait line must be the whole row, through its "esc to
# cancel" tail.
limit_menu = "(?m)^[ \\t]{0,6}(?:❯[ \\t]+)?\\d+\\.[ \\t]+(?:Stop and wait for limit to reset|Wait here, then continue automatically\\b[^\\n]*)[ \\t]*\\n(?:[ \\t]{0,6}(?:❯[ \\t]+)?\\d+\\.[ \\t]+[^W\\n][^\\n]*\\n|[ \\t]*\\n){0,6}[ \\t]*[Ee]nter to confirm ·|^[●⏺] Usage limit reached(?: again)? · continuing automatically\\b[^\\n]*· esc to cancel[ \\t]*$"
# A turn that ended on an error that is not a usage limit: errored, but no
# account move. The login family ("Not logged in · Please run /login", "OAuth
# token revoked · Please run /login", "Please run /login · API Error: 401
# ..."), and transient capacity errors Claude prints only once its own retries
# are spent ("API Error: Repeated 529 Overloaded errors", "API Error: Server
# is temporarily limiting requests (not your usage limit)", the high-demand
# notice), and the network and 5xx failures that end a turn once those
# retries are spent ("API Error: Connection to the API was lost (ECONNRESET)",
# "API Error: Request timed out", "API Error: Internal server error. This is
# a server-side issue, usually temporary ...", "API Error: Request rejected
# (429) · this may be a temporary capacity issue."). A session stopped by a brief
# API outage is waiting on the API, not done, so it must not read finished
# and be hibernated. Those sit under the tool-result marker, at Claude's own
# indent.
# "Automatic continue stopped · your login changed or ended" is a system line
# of its own and must be the whole row.
error_line = "(?m)^  ⎿  (?:Not logged in · (?:Please run|Run) /login|Please run /login · |Authentication required · Sign in again|OAuth token revoked · Please run /login|Login expired · (?:Please run|Run) /login|Login reached its time limit · Please run /login|Failed to authenticate: (?:OAuth token revoked|this login reached its time limit)|API Error: (?:Repeated 529 Overloaded errors|Server is temporarily limiting requests \\(not your usage limit\\)|Request rejected \\(429\\)|Connection (?:to the API was lost|lost|closed before the response finished)|Request timed out|No response from API|The API is temporarily unavailable|Server error mid-response|Your computer went to sleep mid-response|The response st(?:alled|opped arriving)|Part of the response never arrived|[^\\n]*\\. This is a server-side issue, usually temporary)|We are experiencing high demand for |(?:Opus|Fable) is experiencing high load)|^[●⏺][ \\t]+Automatic continue stopped · your login changed or ended · send a prompt to continue[ \\t]*$"
# claude draws this over the last content row while its own viewport is
# parked above the live bottom
scrolled_line = "Jump to bottom \\(ctrl\\+End\\)"
# The key that affordance names, for the board to press itself rather than ask.
jump_to_bottom_key = "C-End"
# A dialog claims an arrow only where it says so: in the "… to navigate" segment of
# its own keybinding legend. Reading a loose ← or → anywhere in the pane is what
# pinned the operator, because a multi-question dialog draws a decorative
# "←  ☐ Shape  ☐ Scope  ✔ Submit  →" stepper above its options while its legend
# says "↑/↓ to navigate · n to add notes · Tab to switch questions" -- Tab is what
# steps between questions, not Right -- and because ordinary prose carries arrows
# too. So require the arrow wording inside that one segment: "Tab/Arrow keys to
# navigate" claims the arrows, "↑/↓ to navigate" leaves them alone, and a permission
# prompt ("Enter to confirm · Esc to cancel") has no such segment at all.
# The /model picker's effort slider ("◉ xHigh effort ←/→ to adjust") claims them too.
# Claude Code 2.1.339's question dialog says "←/→ to switch": its arrows step
# between question tabs (dialog_step_row is the finer reading, below).
arrow_dialog_line = "(?i)\\x{B7} [^\\x{B7}\\n]*(?:Arrow keys|\\x{2190}|\\x{2192})[^\\x{B7}\\n]* to navigate\\b|\\x{2190}/\\x{2192} to (?:adjust|switch)\\b"
# The question stepper, drawn above the options whenever the dialog has more
# than one step: "←  ☐ Shape  ☐ Scope  ✔ Submit  →" for three questions, and
# "←  ☐ Checks  ✔ Submit  →" for a single multi-select one, which has the
# question and Submit. Where it sits decides Right, because Right IS the
# stepper's way forward: short of the last entry, Right steps on to the next
# question; on the last entry it does nothing (measured live -- the pane comes
# back byte for byte identical), so only there is it free to leave. A dialog
# with no stepper falls back to the legend above.
#
# The entry glyph carries whether the step has been ANSWERED, so the class
# needs every state a step is drawn in: an answered question comes back ☒, and
# a class missing it leaves nothing visible to the left of the live entry, so a
# later question reads as the last and Right leaves instead of stepping on.
dialog_step_row = "^[ \\x{A0}]*\\x{2190}[ \\x{A0}].*[ \\x{A0}]\\x{2192}[ \\x{A0}]*$"
dialog_step_entry = "[\\x{2610}-\\x{2612}\\x{2714}]"
rules = [
  # Selection dialogs (trust prompt, permission asks, questions) block on the
  # user and close with "Enter to confirm" on their keybinding legend. The
  # phrase alone is not that legend, and this rule leads the list, so a turn
  # merely PRINTING those words outranks the working spinner below -- a line
  # like  138    waitForPaneText(t, m, sessID, "Enter to confirm")
  # scrolling past in a diff read as a dialog. So require the phrase to BE a legend segment:
  # starting its line (past any indent or box rule) or following a separator,
  # then ending the line or running into the next segment. That reads
  # "Enter to confirm \x{B7} Esc to cancel" and "\x{2191}/\x{2193} to select,
  # Enter to confirm", while quoted source and prose keep their own brackets,
  # quotes and words around it. Claude Code 2.1.358 lowercases the key names
  # ("enter to confirm · esc to exit" under the add-directory prompt, whose
  # unnumbered choices the rule below misses), so either case reads.
  { state = "waiting", pattern = "(?m)^[ \\x{A0}\\x{2502}|]*(?:[^\\n]*[,\\x{B7}][ \\x{A0}]*)?[Ee]nter to confirm(?:[ \\x{A0}]*[,\\x{B7}][^\\n]*)?[ \\x{A0}\\x{2502}|]*$" },
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*❯[ \\x{A0}]+\\d+\\." },
  # AskUserQuestion marks only the selected option with ❯, and that marker is
  # itself an activity_cutoff match, so the two rules above sit above the cutoff
  # and the dialog reads as idle. Its keybinding legend is the signal instead: a
  # whole line running from "Enter to select" to "Esc to cancel", middot
  # separated. How many segments sit between them is the dialog's own business
  # -- a multi-question one adds "n to add notes" and "Tab to switch questions"
  # -- so anchor both ends and let the middle be any number of segments.
  # A pane narrower than the legend wraps it at any space ("… · Esc" over "to
  # cancel" at 40 columns; the "ctrl+g to edit in nano" segment a focused
  # free-text row adds wraps it below 76), so a line break stands in for any
  # space and each segment may wrap once. Missing the wrapped legend reads
  # the dialog as idle, and the next queued message's Enter ticks a box.
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*[Ee]nter(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)select(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)\\x{B7}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)(?:[^\\x{B7}\\n]+(?:\\n[^\\x{B7}\\n]*)?\\x{B7}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n))*[Ee]sc(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)cancel[ \\x{A0}]*$" },
  # Claude Code 2.1.339 redrew AskUserQuestion with the navigation first:
  # "↑/↓ to navigate · ←/→ to switch · Enter to select · Esc to cancel", and
  # "↑/↓ to navigate · Enter to submit · ctrl+g to edit in nano · Esc to
  # cancel" on its free-text row, "↑/↓ to navigate · Space to toggle · Esc to
  # cancel" on a multi-select. A narrow pane drops leading segments rather
  # than wrapping ("Enter to select · Esc to cancel" at 50 columns, which the
  # rule above reads), but the free-text row's legend still wraps, onto a row
  # indented like the first, so a break and its indent may stand in for any
  # space here too. Its "text" and "number" questions
  # (host-gated, not seen live) are read off the same ending. The selection
  # marker is indented under 2.1.339, so the numbered rule usually catches the
  # dialog first; this one holds where no numbered row carries the marker.
  # Claude Code 2.1.341 lowercases the key names ("enter to select · esc to
  # cancel"), so both question rules read either case.
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*(?:\\x{2191}/\\x{2193}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)navigate|\\x{2190}/\\x{2192}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)(?:switch|adjust)|[Ee]nter(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)submit|[Ss]pace(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)toggle)(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)\\x{B7}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)(?:[^\\x{B7}\\n]+(?:\\n[^\\x{B7}\\n]*)?\\x{B7}(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*))*[Ee]sc(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n[ \\x{A0}]*)cancel[ \\x{A0}]*$" },
  # The review page a stepper dialog ends on: the answers listed, "Ready to
  # submit your answers?", then "❯ 1. Submit answers / 2. Cancel" -- and no
  # legend at all, so the rule above cannot see it, and the marker row is the
  # activity cutoff so the numbered rule cannot either. The question line sits
  # above the cutoff and inside the newest turn, which is where rules look.
  # Below 29 columns the question wraps, and missing it there lets a queued
  # message's Enter press "Submit answers", so a break may stand in for any
  # space here too.
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*Ready(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)to(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)submit(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)your(?:[ \\x{A0}]+|[ \\x{A0}]*\\n)answers\\?[ \\x{A0}]*$" },
  # spinner row of an active turn, any duration format:
  # "✳ Drizzling… (6s · thinking)" / "✽ Zigzagging… (3m 18s · ↓ 1.4k tokens)"
  { state = "working", pattern = "(?m)^[✻✳✶✽✢·✦✧+*] \\S+… \\(" },
  { state = "working", pattern = "esc to interrupt" },
  # A fatal error the CLI prints itself starts at column zero. Claude indents
  # everything it draws, tool output included, so an indented "error:" is a
  # command's output ("     error: failed to push some refs"), not the agent
  # failing.
  { state = "errored", pattern = "(?im)^error:" },
]

[tools.opencode]
command = "opencode"
# No model_flag: opencode's TUI has none, so the manager writes the chosen
# "provider/model" into the generated OPENCODE_CONFIG instead.
# No add_dir_flag: opencode has no flag granting a second directory, so a
# spawn diverted to another directory is only told to change into it.
# No skip_permissions_flag: a session launched with skip permissions on gets
# them off through the generated OPENCODE_CONFIG instead, which loads a plugin
# allowing every permission request, its subagents' too. The TUI's own
# --auto approves only the session on screen, so a subagent would still wait.
# every provider/model pair this login can reach, one per line
models_command = "opencode models"
# opencode mints its own session id; capture it after launch and resume it
session_store = "opencode"
resume_by_id_command = "opencode --session {id}"
# No fork_command: opencode's TUI has no fork flag, so the manager copies the
# conversation through opencode's API and launches the copy with
# resume_by_id_command.
revive_command = "opencode --continue"
# The opening prompt is typed in once the composer is up, the way a message
# from another session is, and submitted by the same Enter that follows the
# manager's own paste. v2's --prompt fills the composer without submitting
# it, and the poll that pressed Enter for it could not tell the manager's
# prompt from a line the operator was writing.
prompt_mode = "send"
# opencode 2.x arms its interrupt on the first Escape ("esc again to
# interrupt") and stops the turn on the second; the manager sends them as
# separate writes so they are not read as one alt+Escape.
interrupt_keys = ["Escape", "Escape"]
# One Escape dismisses a question ("esc dismiss"). Its permission prompt
# draws no Escape in its legend, so dismiss_dialog refuses that one.
dismiss_keys = ["Escape"]
# r asks the session to name itself with this: /rename is a command the
# manager registers into every opencode session it starts, through the
# generated OPENCODE_CONFIG (internal/mcpreg), so there is nowhere to install
# it and nothing that can shadow it.
rename_command = "/rename"
# A launch carries no rename directive: the agent is not asked to name itself
# as its first act, when it has the least context and the name comes out vague.
# Naming comes from the session.title opencode writes itself (the naming pass
# ignores its "New session - …" placeholder until the real title lands), on
# demand with the command above, and silently through the instructions the same
# generated config carries.
skip_rename_directive = true
default_status = "idle"
activity_cutoff = "(?m)^\\s*╹"
# opencode draws its composer as a box: "┃" down the left of every row it is
# typed on, closed underneath by the "╹" the cutoff finds. The cutoff is
# therefore a row BELOW the caret and cannot recognise the input line, so the
# composer names itself here. The bar alone is the marker: tmux trims a row's
# trailing blanks, so an empty composer row is the bar and nothing else, and a
# marker that demanded the box's padding would miss exactly the empty prompt
# Right is meant to leave from.
input_line = "^[ \\x{A0}]*┃"
# A session on a provider is typed into only once the composer's model row
# ("┃  Build auto · glm-5.3-flash my-proxy") names its model on that provider.
# opencode draws the composer before it settles its model, and for a moment
# shows the last model it used (its model.json), which may be on a provider
# the session has disabled: a prompt sent then opens the session on that model
# and fails, though the row names the right one a second later. A wide pane
# puts the sidebar on the same row, past two or more spaces. Below about 60
# columns opencode leaves the provider off the row, which then cannot be
# told from the same model elsewhere: such a pane waits out the hold.
provider_model_line = "^[ \\x{A0}]*┃.* · {model} {provider}(?: · .*| {2,}.*)?$"
# The finished-turn row: "Build · DeepSeek V4 Pro (New) · 4.8s · 66.7 tok/s ·
# 5.1s ttft". The anchor is the duration itself: a digit-led "· 4.8s" / "·
# 1m 22s", then an optional "· N tok/s" and, on 2.3+, an optional "· <n>s
# ttft". The composer's own model row ("Build auto · DeepSeek V4 Pro (New)
# OpenCode Go") has no duration and opens with the ┃ bar, so it never reads as
# a finished turn.
# Wide panes put v2's sidebar on the same row ("… tok/s      $0.01 spent"), so
# a tail after two or more spaces is allowed.
turn_end = "^ *[^ ┃].*· \\d+(?:\\.\\d+)?[hms](?: \\d+[hms])*(?: · [\\d.]+ tok/s)?(?: · [\\d.]+m?s ttft)?(?: {2,}.*)?$"
# Composer rows, and (second branch) v2's sidebar: on a wide pane it lays
# "Context", "MCP" and the connection list in a column past the transcript,
# which capture-pane renders as rows of 40+ leading spaces. Those must not
# count as content below the finished-turn row or the turn never settles.
chrome_line = "^\\s*(┃.*)?$|^ {40,}\\S.*$"
busy_line = "↓ \\d+ (?:shells?|subagents?)"
# The only "⚠" row opencode 2.3.2 draws in a transcript is its retry banner
# ("⚠ Retrying in 5s · attempt 2 · <error>"), and the error it names can be a
# limit's wording while the turn is still retrying, so a row led by it is not
# a limit; the turn stays working. retry_line covers the same banner wrapped
# in a narrow pane, where the limit's words land on a row of their own. The
# spend-limit notice must open its row, so a reply that ends on those words
# does not read as one.
limit_line = "(?im)^[ \\t]*(?:(?:[^ \\t⚠\\n][^\\n]*?)?(?:requires more credits|(?:Usage|Free|Go) limit reached)|You've reached the spend limit for)"
retry_line = "^[ \\t]*⚠[ \\t]+Retrying in\\b"
# The permission overlay steps its options with the horizontal arrows
# ("ctrl+f fullscreen  ⇆ select  enter confirm"), so the arrows belong to the
# pane there. A question dialog instead names "↑↓ select" -- "⇆ tab" only where
# there is something to tab between -- so Right is spare and leaves focus.
# Keyed on "⇆ select" rather than a bare ⇆ for that reason: the tab segment
# must not pin the operator in a dialog that is asking them something.
arrow_dialog_line = "\\x{21C6} select"
rules = [
  # a permission ask is an overlay: it replaces the input box, so nothing
  # below it settles the turn and the still-open turn's spinner row above
  # it keeps matching working. Both lines are verbatim from captured
  # overlays (../status/testdata/opencode-permission-*.txt), and both leave
  # the pane when the ask is answered -- neither lands in the transcript,
  # so a past ask cannot match again.
  { state = "waiting", pattern = "\\x{25B3} Permission required" },
  # its keybinding legend: "ctrl+f fullscreen  ⇆ select  enter confirm"
  { state = "waiting", pattern = "\\x{21C6} select\\s+enter confirm" },
  # opencode's other blocking overlay is the prompt an agent raises to ask its
  # own question: a numbered list of options under the question text, closed by
  # a legend of its own. It shares no wording with the permission ask above --
  # nothing says "permission", and its keys are the vertical arrows -- so the
  # only rule it otherwise trips is the working spinner of the still-open turn
  # that sits above the overlay.
  #
  # The legend is assembled from up to four segments, and the leading two drop
  # out on their own conditions ("⇆ tab" only with something to tab between,
  # "↑↓ select" only with something to step through), while the enter verb
  # is the dialog's own ("submit" for a select, "toggle" for a multi-select,
  # "confirm" otherwise). Anchor on the two that always render together, the
  # enter verb and the trailing "esc dismiss", and let the row's head be
  # whatever the dialog and its box border put there. The gap between them is
  # drawn spaces however wide the row gets, so it is matched as spaces rather
  # than \s, which would also join an "enter submit" ending one transcript
  # line to an "esc dismiss" opening the next.
  { state = "waiting", pattern = "(?m)^.*\\benter (?:submit|toggle|confirm)[ \\x{A0}]+esc dismiss[ \\x{A0}]*$" },
  # Under about 60 columns that legend wraps or is laid out in two rows
  # ("enter confirm esc" over "dismiss"), so the overlay's own title row is
  # read too: v2 heads the dialog "┃  Questions", and an answered one stays in
  # the transcript as "# Questions", which this does not match.
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*\\x{2503}[ \\x{A0}]+Questions[ \\x{A0}]*$" },
  { state = "errored", pattern = "(?i)requires more credits" },
  { state = "errored", pattern = "(?im)^\\s*error\\b" },
  # A TUI that lost its server says so in an overlay and keeps retrying
  # behind it with the turn's spinner still drawn. On the board's shared
  # server the supervisor brings the server back within seconds; past that
  # the session is stuck, not working.
  { state = "errored", pattern = "Reconnecting to the server automatically" },
  # opencode draws no agent row mid-turn; its only spinner is the footer
  # "⬝⬝⬝⬝⬝⬝⬝⬝ esc interrupt" under the composer, which this rule reads because
  # the match scope takes in a footer that trips a working rule
  # (status.matchScope).
  { state = "working", pattern = "esc interrupt" },
]

[tools.codex]
command = "codex"
# codex-cli 0.153.4: -m, --model <MODEL>
model_flag = "--model"
# codex-cli 0.157.0: --add-dir <DIR>, writable alongside the primary workspace
add_dir_flag = "--add-dir"
# no approval prompts and no sandbox, for a session launched with "skip permissions".
# codex-cli 0.169 still stops such a launch on "Hooks need review" for a hook
# it has no trust record for (the board's own among them);
# --dangerously-bypass-hook-trust runs enabled hooks for this launch only and
# writes no trust record. resume and fork take both flags.
skip_permissions_flag = "--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust"
# neither flag settles codex's "Trust this folder?" screen, so such a launch
# carries -c projects={"<its directory>"={trust_level="trusted"}}, for that
# launch only
skip_permissions_trusts_dir = true
# Codex's trust dialog defaults to "Trust and continue", while a codex started
# in an untrusted directory runs read-only and exits on --add-dir. A spawn
# outside the caller's tree therefore opens where it asked to work.
launch_in_place = true
# codex repaints a typed character in 27-45ms against Claude Code's 10-25ms,
# so the default chase gives up mid-repaint and the key waits for a tick
echo_budget = "90ms"
# codex-cli 0.163: text pasted and submitted while a turn runs is taken as a
# steer and read at the turn's next step. Without this a message to a codex
# that stays busy -- a coordinator waiting on its children -- queues until a
# rest that may not come for an hour.
type_ahead = true
# codex-cli 0.157: Escape on an approval is "No, and tell Codex what to do
# differently", and on request_user_input it interrupts the turn; neither
# approves anything. No interrupt_keys, so this is only sent over a dialog.
dismiss_keys = ["Escape"]
# No rename_command on purpose. Codex ships a BUILT-IN /rename ("rename the
# current thread") which shadows any prompt file of that name, so typing it
# renamed codex's own thread and never reached the manager: a rename that
# reported success and left the board's row exactly as it was. Codex 0.153
# does not offer ~/.codex/prompts/*.md as slash commands at all, so there is
# no project command to point at instead. Falling through to the prose
# directive is what actually renames the session.
# codex mints its own session id; capture it after launch and resume it
session_store = "codex"
resume_by_id_command = "codex resume {id}"
resume_picker_command = "codex resume"
fork_command = "codex fork {id}"
# fallback: resumes the most recent session in the working directory
revive_command = "codex resume --last"
default_status = "idle"
# Codex draws queued follow-ups and Braille animation above its composer.
# Keep both out of the activity region so they cannot hide the spinner,
# look like transcript output, or turn queued text into a dialog signal.
activity_cutoff = '(?m)^(?:• Queued[ \t\n]+follow-up[ \t\n]+inputs[ \t]*\n  [↳?][^\n]*\n(?:  [↳?][^\n]*\n|    [^\n]*\n|[ \t]*\n)*)?(?:[ \t\x{2800}-\x{28ff}]*\n)*›'
input_line = "^›"
# Codex 0.153 separates turns with a full-width horizontal rule, drawn as the
# next turn opens, and no longer draws the "─ Worked for 12s ─" summary older
# builds closed a command-running turn with (it drew nothing at all for a
# conversational one). Both are matched, because a board outlives a codex
# upgrade and a pane already on screen still carries whichever its build drew.
#
# This marker is also what scopes rule matching to the current turn, so a
# pattern that matches nothing is not a missing nicety: with the summary gone,
# nothing was ever scoped away and one "■ … error …" line went on deciding the
# session's status for every later turn. A session resting at its prompt read
# errored until the pane scrolled clean.
#
# A bare rule cannot be told from one codex draws mid-turn between tool output
# and the final response, so scope can start one message late and miss an error
# printed above it. That way round is the cheap one: the turn is still live, the
# \z-anchored working rule below still matches it, and the next poll of a
# settled turn reads the whole thing.
#
# Codex 0.154 closes a turn on a dim label under the reply instead ("  02:41",
# "  done 2:41 AM", "  Worked for 1m 5s · 02:41", "  Sep 3 at 02:41"), with the
# opt-in runtime metrics after it ("· Local tools: 2 calls (1.2s) • ...").
turn_end = "(?m)^(?:─+ Worked for [\\dhms. ]+─.*|─{20,}\\s*|  (?:Worked for [\\dhms ]+ [·•] )?(?:done )?(?:[A-Z][a-z]{2} \\d{1,2}(?:, \\d{4})? at )?\\d{1,2}:\\d{2}(?: [AP]M)?(?: · (?:Local tools: |Inference: |WebSocket: |Streams?: |\\d+ events received |Responses API |TTFT: |TBT: )[^\\n]*)?)$"
# A command codex leaves running in a background terminal outlives the turn,
# and codex names it on a row under the turn's closing label ("  1:15 AM" over
# "  1 background terminal running · /ps to view · /stop to close", 0.157).
# The turn stays working while that row shows.
busy_line = "^\\s*\\d+ background terminals? running\\b"
# Codex 0.157 parks right-aligned hint rows (usage warning, tip, scroll and
# copy notices) between the transcript and the composer.
chrome_line = '^\s*─*\s*$|^⚠ (?:The \S+ MCP server is not logged in\. Run \x60codex mcp login \S+\x60\.|MCP startup incomplete \(failed: [^)]+\))$|^\s+(?:⚠|↓|Tip: |Copied )'
# Codex 0.169 writes "You’ve hit your usage limit" with a typographic
# apostrophe; older builds used a straight one. Its other limit errors render
# as "■ <message>": "■ Usage limit reached. You've reached your usage limit.
# ...", "■ You're out of credits. ...", "■ Your workspace is out of credits.
# ...", "■ You hit your spend cap set ...". A workspace member also gets a
# popup titled "You've reached your workspace credit limit" or "Usage limit
# reached" in place of its composer: the title row, then the popup's options
# and its own "enter select · esc back" legend, which a reply quoting the
# title does not draw. Its other failures (exceeded retry limit,
# stream disconnected, an expired refresh token, a full context window) are
# "■" rows too, errored by the newest-failure check without being a limit.
limit_line = "(?m)You['’]ve hit your usage limit|^[ \\t]*■[ \\t]+(?:Usage limit reached\\b|You['’]re out of credits\\b|Your workspace is out of credits\\b|You hit your spend cap\\b)|^[ \\t]{0,4}(?:Usage limit reached|You['’]ve reached your workspace credit limit)[ \\t]*\\n(?:[^\\n]*\\n){1,8}?[ \\t]*enter select · esc back"
rules = [
  # bottom-pane dialogs (command approval, choice prompts, first-run trust)
  # select a numbered option and block on the user's answer
  { state = "waiting", pattern = "(?m)^\\s*›\\s+\\d+\\." },
  { state = "waiting", pattern = "(?m)Press enter to (confirm|continue)\\b" },
  { state = "waiting", pattern = "(?m)enter to submit answer\\b" },
  # the 0.157 rate-limit model-switch dialog
  { state = "waiting", pattern = "(?m)^\\s*enter select · esc back\\b" },
  # the 0.157 first-run folder-trust dialog, whose "› 1. Trust and continue"
  # row reads as the composer line
  { state = "waiting", pattern = "(?m)^\\s*enter continue · esc (?:quit|back)\\b" },
  { state = "waiting", pattern = "(?m)^[ \\t]*t trust · esc back[ \\t]*$" },
  # active status row is the final row above the input box; anchoring its full
  # shape keeps an answer that quotes "esc to interrupt" from looking active
  { state = "working", pattern = "(?m)^[ \\t]*(?:• )?[^\\n]*\\([\\dhms. ]+ [•·] esc to interrupt\\)(?: · [^\\n]*)?[ \\t]*\\n(?:[ \\t]+└[^\\n]*\\n(?:[ \\t]{4}[^\\n]*\\n)*)?(?:[ \\t]*\\n|[ \\t]+(?:⚠|↓|Tip: |Copied )[^\\n]*\\n)*[ \\t\\n]*\\z" },
  { state = "errored", pattern = "(?im)^\\s*■(?:.*\\berror\\b| (?:Automatic reconnect could not restore this session|app-server session could not be restored|Server connection could not be restored)\\b)" },
]

# Google's Antigravity CLI. Its binary is agy. It runs on its own Google
# login only: no provider profile can carry it, so a build's proxy or
# gateway never takes its launches.
[tools.antigravity]
command = "agy"
# agy 1.5: --model <name> (agy models lists them), --add-dir <dir>, repeatable
model_flag = "--model"
add_dir_flag = "--add-dir"
skip_permissions_flag = "--dangerously-skip-permissions"
# --dangerously-skip-permissions still stops on agy's "Do you trust the
# contents of this project?", so such a launch carries --settings
# '{"trustedWorkspaces":["<its directory>"]}', which agy never saves
skip_permissions_trusts_dir = true
# every model this login can reach, "<id>\t<label>" per line
models_command = "agy models"
# agy's positional argument is not a prompt; -i runs the prompt and stays
# interactive
prompt_flag = "-i"
# agy mints its own conversation id; capture it after launch (it is the id
# ~/.gemini/antigravity-cli/cache/last_conversations.json names for the
# directory) and resume that exact conversation
session_store = "antigravity"
resume_by_id_command = "agy --conversation {id}"
# fallback: continues the most recent conversation in the working directory
revive_command = "agy --continue"
# Escape stops a running turn ("Interrupted · What should Antigravity CLI do
# instead?"). Ctrl+C does too, but at rest a second one exits agy.
interrupt_keys = ["Escape"]
# Escape closes agy's permission dialog as "No, cancel" and stops the turn
# that asked; it approves nothing.
dismiss_keys = ["Escape"]
# No rename_command: agy's built-in /rename renames its own thread and never
# reaches the board, so the prose directive is what names the session.
default_status = "idle"
# agy 1.5.24 draws its composer between two full-width rules, "> " on the row
# between them, over a footer: "? for shortcuts" at rest, "esc to cancel"
# while a turn runs or a dialog is up. Every prompt sent is echoed into the
# transcript the same way, after a 60-column rule. The cutoff takes the rule
# with the marker so the composer's top rule is not read as transcript; on a
# dialog, which replaces the composer, the last marker is its selected
# option ("> 1. Yes, run command") with the dialog's legend below it.
activity_cutoff = "(?m)^(?:─{20,}[ \\t]*\\n)?>"
input_line = "^>"
# The rule each echoed prompt opens with, and the one over a dialog. It is
# where the newest turn starts, so rules read only what follows it; agy
# draws no summary under a finished turn, so a settled turn is told by its
# region going quiet.
turn_end = "^─{20,}$"
# rules, and the tip agy shows under its spinner ("└ Tip: Use /tasks ...")
chrome_line = "^\\s*─*\\s*$|^└ Tip: "
# Escape on a running turn, or on its permission dialog, leaves it waiting
# for what to do instead.
blocked_line = "Interrupted · What should Antigravity CLI do instead\\?"
# The wording is from the agy 1.5.24 binary; the screen has not been seen.
# Anchored near the start of a row so a reply quoting it mid-sentence is not
# a limit.
limit_line = "(?m)^[^\\n\\pL]{0,8}You have exhausted your quota on this model\\."
# A command agy moved to the background outlives the turn that started it:
# agy lists it in a panel under the composer ("● [01:21:10] sleep 45
# running") and counts it in the footer ("... · 1 task(s) · /tasks"), and
# takes a turn of its own when it ends.
busy_line = "· \\d+ task\\(s\\)"
# agy holds a message typed mid-turn and sends it when the turn ends (its
# queuedMessages setting defaults to "queue").
type_ahead = true
rules = [
  # Every agy dialog closes on a "↑/↓ Navigate · ..." legend: the permission
  # dialog ("· tab Amend · ctrl+g edit/expand command"), folder trust ("·
  # enter Confirm") and the sign-in picker ("· enter Select").
  { state = "waiting", pattern = "(?m)^[ \\t]*↑/↓ Navigate · " },
  { state = "waiting", pattern = "(?m)^[ \\t]*(?:Requesting permission for:|Do you trust the contents of this project\\?|Select login method:)[ \\t]*$" },
  # the footer while a turn runs; a dialog draws it too, and the waiting
  # rules above win over it
  { state = "working", pattern = "(?m)^esc to cancel\\b" },
  # the spinner row over the composer: "⣟  Generating...", "⢿  Running
  # command... 2s". While a message typed mid-turn waits in agy's queue the
  # footer reads "Press up to edit queued messages" instead, so this row is
  # then the only sign of the running turn.
  { state = "working", pattern = "(?m)^[\\x{2801}-\\x{28FF}]  \\S" },
]

# The terminal tab "T" spawns: a shell in the group's directory, listed
# beside the agents but with nothing running in it. An empty command leaves
# the pane on $SHELL; set one to open a different shell instead. shell = true
# is what marks it: the CLI pickers skip it, and the keys that write into a
# pane refuse it, because a sentence typed at a shell is a command.
[tools.terminal]
command = ""
shell = true
default_status = "idle"
`

// AutoGroup configures the Auto group experiment. Presets are group names
// the classifier may start when a session fits one and no group exists for
// it yet; they are hints, not the whole set, since a one-off project gets a
// group of its own.
type AutoGroup struct {
	Presets []string `toml:"presets"`
}
