// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

// Package launch assembles the shell command and environment a managed
// session starts with. The TUI and the MCP session tools both spawn
// sessions, from different processes, and a session spawned either way
// must carry the same prompt handling, session-id flags, hook wiring and
// MCP registration.
package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/claudemcp"
	"github.com/usestring/gate-inbox/internal/claudeplugin"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/piext"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
)

// RenameDirective asks the agent, as the first line of its first prompt,
// to name its own session via the rename tool. Carried only for auto-named
// sessions that launch with a prompt on a tool that wants it
// (skip_rename_directive opts out), so it fires exactly once.
const RenameDirective = `First, run this exact shell command once, replacing <name> with a short 2-4 word kebab-case name for the broad feature or theme of this whole session (not one subtask of a larger feature): "$GATE_INBOX_BIN" rename "<name>". Run rename only this once. Do not rename again later in the conversation unless the user explicitly asks you to rename; if they do, pick a broad name from context, not a narrow step. Then do the task:`

// ManagerBand marks a message the manager typed into a pane on its own
// account. It leads every standalone note below because those arrive
// unasked where the user's own typing goes, and an agent that mistakes one
// for the user acts on it as one. A note carried by the launch command line
// is part of the prompt the spawn asked for, so it goes unbanded.
const ManagerBand = band.Tag + ` This request is from Gate Inbox itself, not from the user. `

// DeferredRenameDirective is the standalone message sent into sessions
// whose first prompt could not carry the directive: slash-command
// prompts (the command must open the message) and promptless launches.
//
// The manager's own MCP tool leads and the shell command is the fallback.
// Both do the same thing, but a shell command is the one an agent has to stop
// and ask about: codex gates exec behind an approval dialog, so a rename asked
// for as a command line sat waiting on the operator to approve a housekeeping
// step they never asked for. The tool is registered in every session the
// manager starts (internal/mcpreg), and calling it raises no dialog.
const DeferredRenameDirective = ManagerBand + `Name this session with a short 2-4 word kebab-case name for the broad feature or theme of this whole session (not one subtask of a larger feature). Call the gate-inbox "rename" MCP tool with that name. Only if that tool is not available in this session, run this exact shell command once instead: "$GATE_INBOX_BIN" rename "<name>". Rename only this once. Do not rename again later in the conversation unless the user explicitly asks you to rename; if they do, pick a broad name from context, not a narrow step. Then continue.`

// AdoptedRenameDirective is the standalone message sent into a pane the
// manager only adopted. An adopted pane was started by somebody else, so it
// carries neither the session id nor the config directory in its environment
// and its shell may not have the manager on PATH: everything the rename
// subcommand reads from its environment has to be spelled out here instead.
// The provenance band leads because this arrives unasked where the user's own
// typing goes, and an agent that mistakes it for the user acts on it as one.
func AdoptedRenameDirective(command string) string {
	return ManagerBand +
		`Run this exact shell command once, replacing <name> with a short 2-4 word kebab-case name for the broad feature or theme of this whole session (not one subtask of a larger feature): ` +
		"`" + command + "`" +
		`. Run rename only this once, then carry on with what you were doing. Do not rename again later in the conversation unless the user explicitly asks you to rename; if they do, pick a broad name from context, not a narrow step.`
}

// AdoptedRenameCommand is the command line the directive above carries: the
// manager's own executable, given by absolute path, with the two environment
// values a launched session would have inherited.
func AdoptedRenameCommand(executable, configDir, sessionID string) string {
	// The names are bare and the values quoted: bash only reads a leading
	// NAME=value as an assignment when the name itself is unquoted.
	return config.HomeEnv + "=" + tmux.ShellQuote(configDir) + " " +
		hooks.EnvSessionID + "=" + tmux.ShellQuote(sessionID) + " " +
		tmux.ShellQuote(executable) + ` rename "<name>"`
}

// RenameAvailableNote tells a custom-named session that rename exists for
// later use without asking it to rename now.
const RenameAvailableNote = `This session is already named. You can rename it later with "$GATE_INBOX_BIN" rename "<name>" only if the user asks. Do not rename it now. Then do the task:`

// WorkdirDirectivePrefix opens the directive below, and is what TypedPrompt
// recognises it by when it takes the manager's own notes back off a stored
// launch prompt.
const WorkdirDirectivePrefix = `Your working directory for this task is `

// WorkdirDirective tells an agent where to work when its pane could not be
// opened there. It leads the first prompt, so the move happens before anything
// the spawn asked for, and it asks for a failure to be reported rather than
// worked around: a directory that has gone between the spawn resolving it and
// the agent starting is the one case where carrying on would put the work
// somewhere nobody asked for.
func WorkdirDirective(dir string) string {
	return WorkdirDirectivePrefix + dir +
		`. This session was started in a different directory, so change into it first with "cd ` + tmux.ShellQuote(dir) +
		`". If it is not there, stop and say so rather than working anywhere else.`
}

// CoordinationNote points a session at the subcommands. Only tools whose
// agent has no MCP client get it; the rest are told the same thing by the
// tool descriptions the MCP server registers.
const CoordinationNote = `Other agent sessions may be running beside you in Gate Inbox: run "$GATE_INBOX_BIN" help in your shell for the subcommands that list them, message them, share a task list and reserve the files you are about to edit.`

func coordinationNote(toolName string, tool config.Tool) string {
	if mcpreg.Style(toolName, tool.MCP) != mcpreg.StyleNone {
		return ""
	}
	return CoordinationNote
}

// DirectiveEmbeddable reports whether a launch note can ride the
// session's first prompt; otherwise auto-named sessions get the rename
// directive later as its own message.
func DirectiveEmbeddable(prompt string) bool {
	return prompt != "" && !opensWithSlashCommand(prompt)
}

// opensWithSlashCommand separates a prompt the agent reads as a command,
// which has to open the message, from one that merely starts with an
// absolute path, as a prompt led by a pasted image does. A command name
// is a single segment; a path carries further separators.
func opensWithSlashCommand(prompt string) bool {
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	name := strings.TrimPrefix(prompt, "/")
	name, _, _ = strings.Cut(name, " ")
	name, _, _ = strings.Cut(name, "\n")
	return name != "" && !strings.Contains(name, "/")
}

// Prompt prepends the short agent notes a first prompt can carry: auto-named
// sessions must rename once, custom-named sessions only learn that rename is
// available later, and a session without MCP tools learns where the rest of
// the workspace is. The coordination note leads because both rename notes
// end by handing over to the task.
//
// skipDirective leaves the prompt alone apart from the coordination note: the
// tool names its sessions from the outside (its own title, an on-demand
// command, silent instructions), so anything prepended here would only pollute
// the first message the title is eventually written from.
func Prompt(note, prompt string, autoNamed, skipDirective bool) string {
	if !DirectiveEmbeddable(prompt) {
		return prompt
	}
	if skipDirective {
		if note != "" {
			return note + "\n\n" + prompt
		}
		return prompt
	}
	directive := RenameAvailableNote
	if autoNamed {
		directive = RenameDirective
	}
	if note != "" {
		return note + "\n\n" + directive + "\n\n" + prompt
	}
	return directive + "\n\n" + prompt
}

// WithoutRenameNote keeps launch setup and the task attached to a rename note
// that was queued before the board switched to outside naming.
func WithoutRenameNote(prompt string) string {
	task := prompt
	if strings.HasPrefix(task, WorkdirDirectivePrefix) {
		if _, rest, found := strings.Cut(task, "\n\n"); found {
			task = rest
		}
	}
	task = strings.TrimPrefix(task, CoordinationNote+"\n\n")
	for _, note := range []string{RenameDirective, RenameAvailableNote} {
		if rest, found := strings.CutPrefix(task, note+"\n\n"); found {
			return prompt[:len(prompt)-len(task)] + rest
		}
	}
	return prompt
}

// TypedPrompt is the prompt a person typed, with the notes Prompt put in
// front of it taken back off. A transcript's first user record and the
// stored LaunchPrompt both carry the decorated form. A message the manager
// sent on its own account was typed by nobody, and comes back empty.
func TypedPrompt(prompt string) string {
	if strings.HasPrefix(strings.TrimSpace(prompt), ManagerBand) {
		return ""
	}
	for {
		trimmed := strings.TrimLeft(prompt, "\n")
		// The workdir directive carries a path, so it is recognised by its
		// opening and cut at the blank line that ends it rather than matched
		// whole like the fixed notes below.
		if strings.HasPrefix(trimmed, WorkdirDirectivePrefix) {
			if _, rest, found := strings.Cut(trimmed, "\n\n"); found {
				prompt = rest
				continue
			}
		}
		cut := false
		for _, note := range []string{CoordinationNote, RenameDirective, RenameAvailableNote} {
			if strings.HasPrefix(trimmed, note) {
				prompt, cut = trimmed[len(note):], true
				break
			}
		}
		if !cut {
			return strings.TrimSpace(prompt)
		}
	}
}

// TypesPrompt reports whether a prompt reaches the tool as typed input
// rather than on its command line: always for a send-mode tool, and for any
// prompt that opens with a prefix the CLI would parse as something else.
func TypesPrompt(tool config.Tool, prompt string) bool {
	if tool.PromptMode == "send" {
		return true
	}
	for _, prefix := range tool.TypedPromptPrefixes {
		if prefix != "" && strings.HasPrefix(prompt, prefix) {
			return true
		}
	}
	return false
}

// WithLaunchOverlap queues Codex's opening prompt so the board has published
// the pane for the shared-daemon hook before the prompt reaches it.
func WithLaunchOverlap(tool config.Tool, enabled bool) config.Tool {
	if enabled && tool.SessionStore == "codex" {
		tool.PromptMode = "send"
	}
	return tool
}

// WithPrompt appends the first prompt to a tool's command, using the
// tool's prompt flag when it has one. A prompt the tool takes as typed
// input instead leaves the bare command.
func WithPrompt(tool config.Tool, command, prompt string) string {
	if prompt == "" || TypesPrompt(tool, prompt) {
		return command
	}
	if tool.PromptFlag != "" {
		return command + " " + tool.PromptFlag + " " + tmux.ShellQuote(prompt)
	}
	return command + " " + tmux.ShellQuote(prompt)
}

// Plan is everything a spawn needs beyond the store row: the command to
// run, the inputs the poller types in once the agent is up, and the
// conversation id a later revive resumes.
type Plan struct {
	Command        string
	PendingInputs  []string
	AgentSessionID string
	// LaunchPrompt is the prompt the command line carries, which the agent
	// clears its composer to pick up. Input delivered before then goes with
	// it, so the poller waits for this text to reach the pane. A tool typed
	// into takes its prompt as pending input instead, leaving nothing to
	// wait behind.
	LaunchPrompt string
	// Model is the model the command line asks for, empty for the CLI's own
	// default. Recorded on the session so a revive comes back on the same one.
	Model string
	// Account is the named subscription the session runs on, empty for the
	// CLI's own login. Recorded on the session so a revive spends the same
	// person's window; the token itself is read again at each launch.
	Account string
}

// ModelRidesConfig reports whether a tool takes its model from the config
// the manager generates for it rather than from a command-line flag. That is
// opencode: its TUI has no model flag, and the generated config's model key
// is the only place a chosen model can be named.
func ModelRidesConfig(toolName string, tool config.Tool) bool {
	return mcpreg.Style(toolName, tool.MCP) == "opencode"
}

// TakesModel reports whether a session on the tool can be launched on a
// chosen model: through its model flag, or through its generated config.
func TakesModel(toolName string, tool config.Tool) bool {
	return tool.ModelFlag != "" || ModelRidesConfig(toolName, tool)
}

// SkipPermissionsRidesConfig reports whether a tool turns its permission
// prompts off through the config the manager generates for it rather than a
// skip_permissions_flag. That is opencode, whose generated config loads a
// plugin allowing every request its server would ask about; mcpreg's
// skipPermissionsJS says why that and not the TUI's --auto.
func SkipPermissionsRidesConfig(toolName string, tool config.Tool) bool {
	return tool.SkipPermissionsFlag == "" && mcpreg.Style(toolName, tool.MCP) == "opencode"
}

// SkipPermissionsRidesExtension reports whether a tool's permission prompts
// are turned off by the board's own extension in it rather than a flag: pi,
// whose extension (internal/piext) is the thing that asks, and stops asking
// when the launch sets envname.SkipPermissions.
func SkipPermissionsRidesExtension(tool config.Tool) bool {
	return tool.SkipPermissionsFlag == "" && tool.StatusSource == hooks.StatusSourcePi
}

// SkipsPermissions reports whether a session on the tool can be launched
// with its permission prompts off: through its flag, its generated config,
// or the board's extension in it.
func SkipsPermissions(toolName string, tool config.Tool) bool {
	return tool.SkipPermissionsFlag != "" || SkipPermissionsRidesConfig(toolName, tool) || SkipPermissionsRidesExtension(tool)
}

// Assemble resolves a session's first prompt into a launch plan. A prompt
// rides the command line when the tool takes one, and is typed into the
// pane when the tool's prompt mode is "send". Tools that accept a chosen
// session id launch with one, so a later revive resumes this exact
// conversation rather than the directory's most recent one; tools without
// the flag mint their own id, captured after launch by the poller.
// WithModel puts a chosen model on a command line, and refuses when the tool
// has no flag to put it on. A tool whose model rides its generated config
// keeps a bare command line; Environment writes the model into that config.
//
// Refusing is the point. A tool whose CLI cannot be told which model to use
// would otherwise launch on its default and look like it obeyed, and the
// difference only shows up in the bill or in the quality of the answers --
// long after the person who asked is in a position to notice.
func WithModel(toolName string, tool config.Tool, command, model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" || ModelRidesConfig(toolName, tool) {
		return command, nil
	}
	if tool.ModelFlag == "" {
		return "", fmt.Errorf("%s cannot be launched on a chosen model: its CLI has no model flag, "+
			"so it would run on its own default instead; leave the model empty to use that default, "+
			"and call list_models for the CLIs that do accept one",
			tool.Command)
	}
	return command + " " + tool.ModelFlag + " " + tmux.ShellQuote(model), nil
}

// WithEffort puts a session's reasoning level on its command line: effort,
// the level picked for the session, or the tool block's default_effort when
// none was picked or the CLI does not take the one that was. Every launch
// calls it, relaunches included, so a session keeps its level when it is
// revived, restarted or woken. A tool launched as written (no model flag,
// see TakesModel), a CLI the board cannot set a level on, and a launch with
// no level to give keep the command they had, and the CLI runs at its own.
//
// The level is appended, so it follows a launch's extra arguments: an
// --effort among them gives way to it, as Claude Code takes the last one.
func WithEffort(toolName string, tool config.Tool, command, effort string) string {
	if !TakesModel(toolName, tool) {
		return command
	}
	cli := providers.EffortCLI(toolName, tool)
	for _, level := range []string{effort, tool.DefaultEffort} {
		if level = strings.TrimSpace(level); slices.Contains(providers.EffortLevels(cli), level) {
			return providers.WithEffort(cli, command, level)
		}
	}
	return command
}

// WithAccount checks that a chosen account can be handed to the tool at
// all, and refuses when it cannot. The refusal is for the same reason
// WithModel's is: a tool with nowhere to take a token would launch on its own
// stored login and look like it obeyed, and the difference is whose usage
// window the run spends.
func WithAccount(tool config.Tool, account string) (string, error) {
	account = accounts.Normalize(account)
	if account == "" {
		return "", nil
	}
	if tool.AccountEnv == "" || tool.AccountSecret == "" || tool.AccountCommand == "" {
		return "", fmt.Errorf("%s cannot be launched on a chosen account: its config names no account_env, "+
			"so it would run on its own stored login instead; leave the account empty to use that login, "+
			"and call list_accounts for the CLIs that do accept one",
			tool.Command)
	}
	if _, err := accounts.Secret(tool, account); err != nil {
		return "", err
	}
	return account, nil
}

// AccountForSwitch is the account an existing session may be moved onto:
// the name to record, or the refusal to show. The board's card and the MCP
// switch_account tool both go through it, so an operator and an agent are
// told the same thing about the same row.
//
// An adopted pane is refused because applying an account means ending the
// session and launching it again. The manager never started that process, so
// it has nothing to bring back.
func AccountForSwitch(tool config.Tool, adopted bool, account string) (string, error) {
	if adopted {
		return "", errors.New("that session is a pane the manager did not start, so it cannot be " +
			"ended and relaunched on another account; bring it into the board first (a on its row)")
	}
	return WithAccount(tool, account)
}

// The workdir argument, when set, is the directory the spawn asked for but the
// pane could not be opened in; the agent is told to change into it before doing
// anything else, and a tool with an add_dir_flag is granted it on the command
// line as well. Empty for every session launched where it was asked to be,
// which is almost all of them.
func Assemble(toolName string, tool config.Tool, rawPrompt, workdir string, autoNamed bool, model, account string) (Plan, error) {
	return AssembleAs(toolName, tool, rawPrompt, workdir, autoNamed, model, account, "")
}

// AssembleAs is Assemble naming the conversation agentSessionID rather than a
// new one, for a tool with a session id flag: a launch taking an agent started
// ahead of it (package readyagent) goes on under the id that agent began with.
// "" mints one, as Assemble does.
func AssembleAs(toolName string, tool config.Tool, rawPrompt, workdir string, autoNamed bool, model, account, agentSessionID string) (Plan, error) {
	account, err := WithAccount(tool, account)
	if err != nil {
		return Plan{}, err
	}
	note := coordinationNote(toolName, tool)
	carried := DirectiveEmbeddable(rawPrompt)
	prompt := Prompt(note, rawPrompt, autoNamed, tool.SkipRenameDirective)
	workdir = strings.TrimSpace(workdir)
	if workdir != "" && carried {
		prompt = WorkdirDirective(workdir) + "\n\n" + prompt
	}
	plan := Plan{Command: WithPrompt(tool, tool.Command, prompt)}
	// Ahead of the prompt a typed-into tool takes as pending input, so the
	// agent moves before it reads the task rather than after.
	if workdir != "" && !carried {
		plan.PendingInputs = append(plan.PendingInputs, ManagerBand+WorkdirDirective(workdir))
	}
	typed := TypesPrompt(tool, prompt)
	if !typed {
		plan.LaunchPrompt = prompt
	}
	if typed && prompt != "" {
		plan.PendingInputs = append(plan.PendingInputs, prompt)
	}
	if autoNamed && !tool.SkipRenameDirective && !carried {
		plan.PendingInputs = append(plan.PendingInputs, DeferredRenameDirective)
	}
	if note != "" && !carried {
		plan.PendingInputs = append(plan.PendingInputs, ManagerBand+note)
	}
	if tool.SessionIDFlag != "" {
		plan.AgentSessionID = agentSessionID
		if plan.AgentSessionID == "" {
			plan.AgentSessionID = uuid.NewString()
		}
		plan.Command += " " + tool.SessionIDFlag + " " + plan.AgentSessionID
	}
	command, err := WithModel(toolName, tool, plan.Command, model)
	if err != nil {
		return Plan{}, err
	}
	plan.Command = WithAddDir(tool, command, workdir)
	plan.Model = strings.TrimSpace(model)
	plan.Account = account
	return plan, nil
}

// WithAddDir grants a diverted launch the directory it was asked to work in.
// The pane opens in another directory to get past the CLI's trust dialog, and
// a CLI that scopes its permissions to where it started would otherwise deny
// or ask about the agent's first write in the directory it was sent to. The
// change-directory note still goes with it; this only makes the move usable.
//
// The flag goes after every other argument Assemble writes. Claude Code reads
// "--add-dir" as taking any number of directories, so a positional argument
// behind it -- the prompt -- would be taken for one more directory; the
// options appended after this point stop it the way the end of the line does.
// A tool without the flag keeps the command it had, and so does every launch
// that opens where it was asked to.
func WithAddDir(tool config.Tool, command, workdir string) string {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || tool.AddDirFlag == "" {
		return command
	}
	return command + " " + tool.AddDirFlag + " " + tmux.ShellQuote(workdir)
}

// WithSkipPermissions puts the tool's skip-permissions flag on a command
// line for a session launched with skip permissions on, and refuses when the
// tool has no such flag and no generated config to carry it. A tool whose
// skip rides its config keeps a bare command line; Environment writes it into
// that config. Refused for the reason WithModel refuses: a session launched
// without it would stop on every prompt the operator turned off, and look
// like it obeyed until the first one.
//
// dir is the directory the pane opens in. A tool marked
// skip_permissions_trusts_dir also gets it marked trusted for this launch
// (withTrustedDir), so a session run without prompts does not stop on the
// CLI's folder-trust screen either.
func WithSkipPermissions(toolName string, tool config.Tool, command, dir string, skip bool) (string, error) {
	if !skip || SkipPermissionsRidesConfig(toolName, tool) || SkipPermissionsRidesExtension(tool) {
		return command, nil
	}
	if tool.SkipPermissionsFlag == "" {
		return "", fmt.Errorf("%s cannot be launched with permissions skipped: its config names no "+
			"skip_permissions_flag, so it would stop on its prompts anyway; launch it with skip permissions off",
			tool.Command)
	}
	return withTrustedDir(tool, command+" "+tool.SkipPermissionsFlag, dir), nil
}

// ReviveCommand is the base command a dead session comes back on. When
// its own conversation id was captured, it resumes that exact
// conversation instead of the working directory's most recent one, which
// would be the wrong conversation whenever sessions share a cwd. The id is
// read from the agent CLI's own store rather than minted here, so it is
// quoted for the shell the way a fork's {id} already is. With no id, a
// tool's own session picker is preferred to resuming the directory's newest
// conversation blind.
func ReviveCommand(toolName string, tool config.Tool, agentSessionID, model string) (string, error) {
	base := tool.Command
	switch {
	case agentSessionID != "" && tool.ResumeByIDCommand != "":
		base = strings.ReplaceAll(tool.ResumeByIDCommand, "{id}", tmux.ShellQuote(agentSessionID))
	case tool.ResumePickerCommand != "":
		base = tool.ResumePickerCommand
	case tool.ReviveCommand != "":
		base = tool.ReviveCommand
	}
	// A session comes back on the model it was launched with. Reviving a run
	// onto the CLI's default would quietly change what it is, and the row
	// would still say otherwise.
	return WithModel(toolName, tool, base, model)
}

// Environment resolves the shell command and environment a session
// launches with. Every session carries its id so the rename subcommand
// can find it; tools backed by hooks additionally get the generated
// settings file and their status-file path, plus a clean slate from any
// earlier files under the same id.
//
// model is the model the session runs on, for a tool whose model rides its
// generated config (ModelRidesConfig); a tool with a model flag already
// carries it in baseCommand and ignores this.
//
// account is the named subscription the session runs on, empty for the
// CLI's own login. Its token is read here, at launch, and exported into the
// session through the tool's AccountEnv.
//
// skip is whether the session runs with its permission prompts off, for a
// tool whose skip rides its generated config (SkipPermissionsRidesConfig); a
// tool with a skip_permissions_flag already carries it in baseCommand
// (WithSkipPermissions) and ignores this.
//
// contributed is what the build's extensions add for this launch. It
// overrides what the session would inherit, and an empty value withholds an
// inherited one; a name this function sets itself is refused rather than
// overridden.
//
// provider is the [providers.<name>] profile the session runs on, empty for
// the CLI's own login. Its key is read here, at launch, and the CLI is wired
// to it (package providers) over whatever the session would inherit. A
// session runs on a provider or on a named account, never both.
func Environment(manager *hooks.Manager, toolName string, tool config.Tool, baseCommand, id, model, account, provider string, skip bool, contributed map[string]string) (string, map[string]string, error) {
	return EnvironmentWithProfile(manager, toolName, tool, baseCommand, id, model, account, provider, skip, contributed, "")
}

// EnvironmentWithProfile is Environment registering an MCP server that
// serves only profile's tools (mcpreg.ProfileCore); "" serves every tool.
func EnvironmentWithProfile(manager *hooks.Manager, toolName string, tool config.Tool, baseCommand, id, model, account, provider string, skip bool, contributed map[string]string, profile string) (string, map[string]string, error) {
	if err := config.CheckInstalled(baseCommand); err != nil {
		return "", nil, err
	}
	if err := config.CheckVersion(baseCommand); err != nil {
		return "", nil, err
	}
	// Refused before anything is removed or written: a style nothing
	// implements is a config mistake, not a launch half made.
	if err := tooldrivers.CheckTool(toolName, tool); err != nil {
		return "", nil, err
	}
	if err := manager.RemoveName(id); err != nil {
		return "", nil, err
	}
	if err := manager.SweepNameResults(time.Now()); err != nil {
		return "", nil, err
	}
	// A session kept out of the key directory is shown only the files there
	// that exist when it starts, so the public key its hook checks seals with
	// has to exist first. A launch from inside such a session cannot mint it,
	// and it already sees one if the board made one before it started.
	if err := parentseal.EnsurePublicKey(manager.ConfigDir()); err != nil {
		logging.Warn("could not make the board's seal key before a launch", "session", id, logging.Err(err))
	}
	if hooks.FileStatus(tool.StatusSource) {
		if err := manager.Remove(id); err != nil {
			return "", nil, err
		}
	}
	if tool.StatusSource == hooks.StatusSourceClaude {
		if _, err := manager.EnsureSettings(); err != nil {
			return "", nil, err
		}
		if err := manager.RefreshSessionSettings(id); err != nil {
			return "", nil, err
		}
	}
	return compose(manager, toolName, tool, baseCommand, id, model, account, provider, skip, contributed, profile, true)
}

// parentEnvBlocklist are per-process values a launched session must never
// inherit from the manager's own environment: the manager's pane address
// (production code reads it to find the pane it is drawing in), the working
// directory the new session sets itself, the nesting level the new shell
// sets, the terminal type tmux already declares per pane, and the stamp a
// Claude Code process puts on every child it starts (its Bash tool, hooks
// and MCP servers -- so the manager's own MCP server, and the CLI it
// delegates a spawn to, carry it). A claude launched with that stamp takes
// itself for a nested child and turns transcript saving off, so the row can
// never be resumed, revived or forked. A managed session is a peer of the
// session that asked for it, not its child. The same goes for the status
// file a managed claude's hooks write: compose sets one only for a session
// with those hooks, so an inherited one would point a session at another
// session's status.
var parentEnvBlocklist = map[string]bool{
	"TMUX": true, "TMUX_PANE": true,
	"PWD": true, "OLDPWD": true, "SHLVL": true,
	"TERM":       true,
	"CLAUDECODE": true, "CLAUDE_CODE_SESSION_ID": true, "CLAUDE_CODE_CHILD_SESSION": true,
	"CLAUDE_CODE_SESSION_ATTENDED": true, "CLAUDE_PID": true, "CLAUDE_EFFORT": true,
	"AI_AGENT":              true,
	hooks.EnvStatusFile:     true,
	hooks.EnvExitFile:       true,
	envname.SkipPermissions: true,
	envname.PiGate:          true,
	envname.EffortHold:      true,
	envname.OpencodeRow:     true,
}

// inheritParentEnv carries the operator's own shell environment into a
// launched session: API keys and other exports a login shell would otherwise
// only reach through startup files, so the agent process itself starts with
// the same environment opening a terminal gives the operator. Keys compose
// sets explicitly (session id, executable, home) win over inherited
// ones; empty values, names no POSIX shell can export, blocklisted
// per-process values and the board's own credentials never cross. The pane
// withholds those credentials whatever a launch says (tmux.Driver.Create);
// leaving them out here keeps a launch plan saying what its pane gets.
func inheritParentEnv(env map[string]string) {
	for _, kv := range os.Environ() {
		key, value, _ := strings.Cut(kv, "=")
		if value == "" || parentEnvBlocklist[key] || slices.Contains(envname.BoardSecrets, key) || !validEnvName(key) {
			continue
		}
		if _, set := env[key]; !set {
			env[key] = value
		}
	}
}

// KeepPromptsEnv is the Claude Code variable that turns off its two-minute
// refusal of an unanswered dangerous-rm permission prompt.
const KeepPromptsEnv = "CLAUDE_CODE_DISABLE_DANGEROUS_RM_TIMEOUT"

// keepPermissionPrompts keeps a managed Claude session's permission prompt
// standing until someone answers it.
//
// In auto mode Claude Code puts a removal its built-in check flags (an rm
// after a cd, or of a "$VAR/..." path) to the user, and refuses it by itself
// two minutes later "to avoid blocking progress on an unattended session",
// showing no prompt at all after three such refusals. A managed session is
// not unattended: its dialog is relayed to its parent, which asks the user
// and keys their answer in, and that round trip takes longer than two
// minutes. So the prompt was gone when the answer arrived, and the child had
// already been told no person approved it. The variable only removes the
// countdown. The prompt itself, and every other check, still applies; a
// value the operator's own shell sets is kept.
func keepPermissionPrompts(env map[string]string) {
	if _, set := env[KeepPromptsEnv]; !set {
		env[KeepPromptsEnv] = "1"
	}
}

// PromptCacheTTLEnvs are the Claude Code variables that choose the prompt
// cache lifetime: the main conversation's, and everything else's (subagents,
// workflows, forks, compaction, session titles).
var PromptCacheTTLEnvs = []string{"CLAUDE_CODE_PROMPT_CACHE_TTL", "CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL"}

// hourPromptCache gives a managed Claude session a one-hour prompt cache.
//
// Claude Code asks for an hour only for the main conversation, and only on a
// subscription within its included usage; past that, on an API key, and for
// every subagent request it asks for five minutes. A managed session sits
// idle longer than that between turns -- waiting on its parent's relay, a
// child or a review -- so each return rewrote the whole prefix to the cache.
// A value the operator's own shell sets is kept, and FORCE_PROMPT_CACHING_5M
// still wins inside Claude Code.
func hourPromptCache(env map[string]string) {
	for _, key := range PromptCacheTTLEnvs {
		if _, set := env[key]; !set {
			env[key] = "1h"
		}
	}
}

// effortHold is a claude session's envname.EffortHold. Claude Code runs the
// rest of a turn at the effort a loaded skill names, even below the level
// the operator picked for the session; the board's plugin holds the turn at
// the level it began at unless this is "off". It is set from the tool block
// on every launch, so a session of a block that turned it off never passes
// that on to the sessions it spawns.
func effortHold(tool config.Tool) string {
	if tool.HoldsEffort() {
		return "on"
	}
	return "off"
}

// checkContributed refuses an extension's variable that the launch sets
// itself or must never carry. Refused rather than overridden either way: an
// extension that thinks it sets the session's id or its account token is
// wrong about what it is doing, and a launch that quietly ignored it would
// leave it wrong.
func checkContributed(tool config.Tool, contributed map[string]string) error {
	for key := range contributed {
		reserved := key == hooks.EnvSessionID || key == hooks.EnvExecutable || key == config.HomeEnv ||
			parentEnvBlocklist[key] || tool.AccountEnv != "" && key == tool.AccountEnv
		if reserved {
			return fmt.Errorf("an extension set %s, which the launch sets itself", key)
		}
		if !validEnvName(key) {
			return fmt.Errorf("an extension set %q, which is not an environment variable name", key)
		}
	}
	return nil
}

func validEnvName(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || i > 0 && '0' <= c && c <= '9'
		if !ok {
			return false
		}
	}
	return true
}

// Compose is Environment without the side effects: the same command and the
// same environment, with no file written, nothing removed and no registration
// run.
//
// A rehearsal that wrote the shared settings file would be doing part of the
// thing it exists to avoid. It also has to work where those paths do not:
// a stale claude-settings.json behind a sandbox deny rule is precisely when
// somebody wants to read the plan rather than run it.
func Compose(manager *hooks.Manager, toolName string, tool config.Tool, baseCommand, id, model, account, provider string, skip bool, contributed map[string]string) (string, map[string]string, error) {
	return compose(manager, toolName, tool, baseCommand, id, model, account, provider, skip, contributed, "", false)
}

// sharedServer is the config a launch points its claude session at to reach
// the shared MCP server (mcpshared), or "" for a server of the session's own.
// Only claude and pi take one (takes), and only with the operator's
// shared_mcp on; pi's extension reads the same config claude does. A
// server that does not answer in time, or a config that cannot be written,
// is no reason to fail or hold up the launch: the session gets its own
// server, as it always did. A plan composed without side effects starts and
// writes nothing, and names the config a launch would.
func sharedServer(configDir string, takes bool, profile, id string, write bool) string {
	if !takes {
		return ""
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil || !cfg.ClaudeCode.SharedMCPOn() {
		return ""
	}
	if !write {
		if mcpshared.URL(configDir) == "" {
			return ""
		}
		return mcpshared.ClaudeConfigPath(configDir, id)
	}
	url, err := ensureShared(configDir)
	path := ""
	if err == nil {
		path, err = mcpshared.WriteClaudeConfig(configDir, url, profile, id)
	}
	if err != nil {
		logging.Warn("shared MCP server unavailable; the session gets its own", logging.Err(err))
		return ""
	}
	return path
}

// sharedWait is how long a launch waits for the shared server. The board
// starts it when it starts, so a launch normally finds it answering at once;
// one that does not gets a server of its own rather than a slow start.
const sharedWait = time.Second

// ensureShared starts the shared server for configDir, or finds it running;
// tests replace it so no launch of theirs starts one.
var ensureShared = func(configDir string) (string, error) {
	return mcpshared.Ensure(configDir, Executable(), sharedWait)
}

// confine runs a session's command with the board's key directory hidden from
// it (keyconfine). Only a claude session launched with the board's settings
// is kept out of that directory by the CLI itself, so every other launch goes
// through here, and one that cannot be confined is refused.
//
// An opencode pane is the exception to the wrapping, not to the refusal: it
// runs the opencode-attach verb first, which writes the session's binding
// into that directory and may start the shared server, so the verb runs
// unconfined and confines the TUI it execs (app's runOpencodeAttach).
//
// The session keeps read-only sight of the two files there that are its own
// to read (sessionFiles); one that does not exist when it starts stays
// absent.
func confine(configDir, style, id, command string) (string, error) {
	keyDir := parentseal.KeyDir(configDir)
	refused := func(err error) error {
		return fmt.Errorf("it has no way to keep itself out of Gate Inbox's key directory (%s), "+
			"and it could not be confined: %w", keyDir, err)
	}
	mechanism, err := keyconfine.ForLaunch(func() error {
		cfg, err := config.LoadDir(configDir)
		if err != nil {
			return err
		}
		driver, err := tmux.NewWithSocket(cfg.TmuxSocket)
		if err != nil {
			return err
		}
		return driver.ProbeHostSandboxExec()
	})
	if err != nil {
		return "", refused(err)
	}
	if style == "opencode" {
		return command, nil
	}
	run := []string{"/bin/sh", "-c", command}
	argv, err := mechanism.Argv(keyDir, sessionFiles(configDir, id), run)
	if err != nil {
		return "", refused(err)
	}
	if slices.Equal(argv, run) {
		return command, nil
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = tmux.ShellQuote(arg)
	}
	return strings.Join(quoted, " "), nil
}

// sealPublicKey is the public half of the board's seal key under the key
// directory. A session's prompt hook checks every seal Gate Inbox puts on a
// message to it with that key, and needs nothing else there to do it.
const sealPublicKey = "seal.pub"

// sessionFiles are the key directory's files a confined session reads
// itself: the board's public seal key, and the session's own config for the
// shared MCP server, which carries its own caller token and no other
// session's. A pi session reads that config in its extension, which runs
// inside the confinement. The caller key every token is made from stays
// hidden, so the session can act as itself and nobody else.
func sessionFiles(configDir, id string) []string {
	return []string{filepath.Join(parentseal.KeyDir(configDir), sealPublicKey), mcpshared.ClaudeConfigPath(configDir, id)}
}

// resolveAccount reads an account's token, replaced in tests so a launch
// plan never reaches a real secret store.
var resolveAccount = accounts.Resolve

func compose(manager *hooks.Manager, toolName string, tool config.Tool, baseCommand, id, model, account, provider string, skip bool, contributed map[string]string, profile string, write bool) (string, map[string]string, error) {
	if err := config.CheckInstalled(baseCommand); err != nil {
		return "", nil, err
	}
	if err := config.CheckVersion(baseCommand); err != nil {
		return "", nil, err
	}
	if err := checkContributed(tool, contributed); err != nil {
		return "", nil, err
	}
	style, err := mcpreg.Resolve(toolName, tool.MCP)
	if err != nil {
		return "", nil, err
	}
	account, err = WithAccount(tool, account)
	if err != nil {
		return "", nil, err
	}
	// The manager's own path, not its name: it is normally run out of its
	// checkout and is on nobody's PATH, so a session told to type the bare
	// name cannot reach the subcommands at all.
	env := map[string]string{hooks.EnvSessionID: id, hooks.EnvExecutable: Executable(), hooks.EnvExitFile: manager.ExitFile(id)}
	inheritParentEnv(env)
	providers.Unwire(env)
	for key, value := range contributed {
		env[key] = value
	}
	// The status line rides the session's settings file, not its
	// environment, and a session never passes one on to the sessions it
	// launches.
	statusLine := strings.TrimSpace(contributed[extension.ClaudeStatusLineEnv])
	delete(env, extension.ClaudeStatusLineEnv)
	// A relocated board has to reach the worker too: anything the session
	// runs that resolves the config dir falls back to the default when the
	// variable is unset. Passed only when it is actually
	// set: a default-home board must keep composing exactly what it composed
	// before, and hardcoding the fallback here would put a stale absolute path
	// in every worker's environment.
	if home := strings.TrimSpace(os.Getenv(config.HomeEnv)); home != "" {
		env[config.HomeEnv] = home
	}
	// The token is read fresh at every launch and set after the inherited
	// environment, so it wins over a token the operator's own shell exports:
	// a session asked for one person's account must not quietly run on
	// another's.
	if account != "" {
		token, err := resolveAccount(tool, account)
		if err != nil {
			return "", nil, err
		}
		env[tool.AccountEnv] = token
	} else if tool.AccountEnv != "" {
		// A spawning agent may itself run on a named account, whose token
		// it would otherwise pass on.
		env[tool.AccountEnv] = ""
	}
	if baseCommand, err = withProvider(manager, toolName, tool, baseCommand, env, id, model, account, provider, write); err != nil {
		return "", nil, err
	}
	pi := tool.StatusSource == hooks.StatusSourcePi
	sharedConfig := sharedServer(manager.ConfigDir(), style == "claude" || pi, profile, id, write)
	register := mcpreg.PreviewProfile
	if write {
		register = mcpreg.ApplyProfile
		if sharedConfig == "" && (tool.SessionStore == "codex" || tool.StatusSource == hooks.StatusSourceClaude) {
			configureLaunchOverlap(manager.ConfigDir(), id)
		}
		// The launch script writes the agent's exit status here and never
		// creates the directory itself.
		if err := os.MkdirAll(manager.Dir(), 0o755); err != nil {
			return "", nil, err
		}
	}
	// Read at launch, like the tool list the session's server gives it when
	// it connects: a board that turns the finish check on or off steers the
	// sessions launched after, and a running session keeps what it began with.
	reportStatus := store.FinishCheckOn(manager.ConfigDir())
	command, err := register(style, Executable(), manager.Dir(), baseCommand, env, strings.TrimSpace(model), profile, sharedConfig, skip && SkipPermissionsRidesConfig(toolName, tool), reportStatus)
	if err != nil {
		return "", nil, err
	}
	if pi {
		store, _ := convo.PiStoreFor(toolName, tool.SessionStore)
		omp := store.Tool == convo.OmpTool
		if command, env, err = withPiExtension(manager, command, env, id, profile, sharedConfig, skip, write, omp); err != nil {
			return "", nil, err
		}
		// The gate's mode rides the launch, as the skip does, so the hook
		// reads it without opening the config on every call; set on every
		// pi launch and never inherited.
		env[envname.PiGate] = strings.TrimSpace(tool.Gate)
		claudeMCP := id != "" && piClaudeMCPWanted(tool)
		if claudeMCP {
			command, env = withClaudeMCP(manager.ConfigDir(), command, env, id, omp)
		}
		if autoMode := id != "" && piAutoModeWanted(tool); autoMode || claudeMCP {
			command = withPrelude(id, autoMode, claudeMCP, command)
		}
		return command, env, nil
	}
	if tool.Shell {
		command = terminalShell(command)
	}
	if tool.StatusSource != hooks.StatusSourceClaude {
		command, err = confine(manager.ConfigDir(), style, id, command)
		if err != nil {
			return "", nil, fmt.Errorf("%s cannot be launched: %w", toolName, err)
		}
		if tool.Shell {
			command = "exec " + command
		}
		return command, env, nil
	}
	env[hooks.EnvStatusFile] = manager.StatusFile(id)
	keepPermissionPrompts(env)
	hourPromptCache(env)
	env[envname.EffortHold] = effortHold(tool)
	plugin := claudeplugin.Path
	if write {
		plugin = claudeplugin.Ensure
	}
	pluginDir, err := plugin(manager.ConfigDir())
	if err != nil {
		return "", nil, err
	}
	command += " " + claudeplugin.Argv(tmux.ShellQuote(pluginDir))
	if write && id != "" && (len(tool.CompactWindow) > 0 || tool.DefaultCompactWindow > 0) {
		// A session the board has not sized yet, a new one launched from
		// the board rather than spawned, starts on default_compact_window
		// rather than on the CLI's own until its first restart; the poll
		// moves it to its tier's window from there. With a default set,
		// every tier has a window, so a file carrying none is one not yet
		// written.
		if window, err := manager.SessionCompactWindow(id); err == nil && window == 0 && tool.DefaultCompactWindow > 0 {
			_ = manager.SetSessionCompactWindow(id, tool.DefaultCompactWindow)
		}
		// Only the sidebar reads it, to say a tier change waits for a
		// restart; a launch is not held up over that.
		_ = manager.RecordLaunchedCompactWindow(id)
	}
	// Composed through hooks.SettingsArgv, which is also what the poller
	// looks for in a running process's argv to tell a wired session from one
	// somebody restarted by hand inside its pane. One spelling, so the check
	// cannot go quietly false by this line changing.
	if write && id != "" {
		// Consent to bypass mode rides the session's own file, which is
		// the one --settings a launch can carry (see SetSessionSkipConsent).
		if err := manager.SetSessionSkipConsent(id, skip && tool.SkipPermissionsFlag != ""); err != nil {
			return "", nil, err
		}
		// Set, or taken out, at every launch: whether an extension gives one
		// is decided afresh each time. A status line is no reason to hold up
		// a launch.
		if err := manager.SetSessionStatusLine(id, statusLine); err != nil {
			logging.Warn("could not write the session's status line; launching without it", "session", id, logging.Err(err))
		}
		// Every launch, both ways: a file written before the default, or
		// under the other setting, is brought to the tool's horizontal_scroll.
		// How wide output looks is no reason to hold up a launch either.
		if err := manager.SetSessionHorizontalScroll(id, tool.HorizontalScroll); err != nil {
			logging.Warn("could not write the session's horizontal scroll setting; launching without it", "session", id, logging.Err(err))
		}
	}
	settingsPath := manager.LaunchSettingsPath(id)
	if !write && id != "" && (skip && tool.SkipPermissionsFlag != "" || statusLine != "" || tool.HorizontalScroll) {
		settingsPath = manager.SessionSettingsPath(id)
	}
	if id != "" {
		var baseURL string
		if strings.TrimSpace(provider) != "" {
			baseURL = env["ANTHROPIC_BASE_URL"]
		}
		if write {
			if err := manager.SetSessionProviderURL(id, baseURL); err != nil {
				return "", nil, err
			}
			settingsPath = manager.LaunchSettingsPath(id)
		} else if baseURL != "" {
			settingsPath = manager.SessionSettingsPath(id)
		}
	}
	return command + " " + hooks.SettingsArgv(tmux.ShellQuote(settingsPath)), env, nil
}

// withProvider points the launch at its provider, after the inherited and
// contributed environment so the provider's endpoint and key win over both.
// No provider changes nothing.
func withProvider(manager *hooks.Manager, toolName string, tool config.Tool, command string, env map[string]string, id, model, account, provider string, write bool) (string, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return command, nil
	}
	if account != "" {
		return "", fmt.Errorf("a session runs on a provider or on a named account, not both: it asked for provider %q and account %q", provider, account)
	}
	cfg, err := config.LoadDir(manager.ConfigDir())
	if err != nil {
		return "", err
	}
	p, err := providers.Compatible(cfg, provider, toolName, tool)
	if err != nil {
		return "", err
	}
	return providers.Wire(providers.Request{
		Name: provider, Provider: p, ToolName: toolName, Tool: tool,
		Command: command, Env: env, SessionID: id, Model: strings.TrimSpace(model),
		HooksDir: manager.Dir(), DryRun: !write,
	})
}

func configureLaunchOverlap(configDir, id string) {
	if !extension.ValidSessionID(id) {
		return
	}
	st, err := store.OpenReadOnly(filepath.Join(configDir, "state.db"))
	if err != nil {
		return
	}
	enabled := !st.LaunchOverlapSince().IsZero()
	st.Close()
	if !enabled {
		return
	}
	// Write the existing per-session caller token before the OS confines the
	// pane. Its prompt hook can ask the board without reading any board keys.
	address, err := ensureShared(configDir)
	if err == nil {
		_, err = mcpshared.WriteClaudeConfig(configDir, address, "", id)
	}
	if err != nil {
		logging.Warn("launch overlap server unavailable", logging.Err(err))
	}
}

// terminalShell is what a terminal's pane runs inside the confinement: its
// command, or the user's login shell when that is empty. Naming the shell
// matters because the launch script drops to an unconfined shell once its
// command exits, and an agent drives its terminals through send_terminal;
// compose execs the result so the pane ends with the confined shell.
func terminalShell(command string) string {
	if strings.TrimSpace(command) != "" {
		return command
	}
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" {
		shell = "/bin/sh"
	}
	return tmux.ShellQuote(shell) + " -l"
}

// withPiExtension loads the board's pi extension (package piext) into a pi
// launch and gives it the session's status file to report into. The
// extension is written under the hooks dir with a content-stamped name, so
// this build's launch loads this build's extension and never one an older
// build left there; nothing is written to ~/.pi.
//
// It also names the MCP config the extension registers the board's server
// from (piext.MCPConfigEnv): sharedConfig, the shared server's config holding
// the session's caller token in the key dir, as a claude launch's is; or,
// with the shared server off or unreachable, a config that starts a server of
// the session's own. Only the path rides the environment, never the token.
// It names the board's plugin directory too (piext.PluginDirEnv), whose
// skills and commands the extension offers in pi.
//
// A skip-permissions launch tells the extension through the environment,
// since pi has no flag for it; the variable is always set so a launch
// without skip states that too.
//
// omp, pi's fork, runs the same extension; an omp launch also loads a plugin
// holding the board's server (piext.EnsureOmpPlugin).
func withPiExtension(manager *hooks.Manager, command string, env map[string]string, id, profile, sharedConfig string, skip, write, omp bool) (string, map[string]string, error) {
	path := piext.Path(manager.Dir())
	if write {
		var err error
		if path, err = piext.Ensure(manager.Dir()); err != nil {
			return "", nil, err
		}
	}
	mcpConfig := sharedConfig
	if mcpConfig == "" {
		var err error
		if mcpConfig, err = mcpreg.OwnServerConfig(Executable(), manager.Dir(), profile, write); err != nil {
			return "", nil, err
		}
	}
	env[piext.MCPConfigEnv] = mcpConfig
	// The board's skills and slash commands, from the plugin a claude
	// launch loads with --plugin-dir, so both CLIs read one copy.
	plugin := claudeplugin.Path
	if write {
		plugin = claudeplugin.Ensure
	}
	pluginDir, err := plugin(manager.ConfigDir())
	if err != nil {
		return "", nil, err
	}
	env[piext.PluginDirEnv] = pluginDir
	env[hooks.EnvStatusFile] = manager.StatusFile(id)
	// The board's classifier keys are the board's own: it asks the
	// classifier from its own process. Pi has no sandbox, so a key anywhere
	// in its pane is its model's to read, including the copy the tmux server
	// holds from the operator's environment; withheld, it reaches no process
	// there.
	env[classifier.JEV.KeyEnv()] = tmux.Withheld
	env[classifier.Decider.KeyEnv()] = tmux.Withheld
	env[classifier.OpenRouter.KeyEnv()] = tmux.Withheld
	env[envname.SkipPermissions] = ""
	if skip {
		env[envname.SkipPermissions] = "1"
	}
	command += " " + piext.Argv(tmux.ShellQuote(path))
	if omp {
		// omp has no registerMcpServer: the board's server, and its skills,
		// come from a plugin of the session's own.
		ompPlugin := piext.OmpPluginPath(mcpConfig, id)
		if write {
			if ompPlugin, err = piext.EnsureOmpPlugin(mcpConfig, id, filepath.Join(pluginDir, "skills")); err != nil {
				return "", nil, err
			}
		}
		command += " " + piext.OmpPluginArgv(tmux.ShellQuote(ompPlugin))
	}
	return command, env, nil
}

// piAutoModeWanted reports whether a pi tool's config leaves auto mode on;
// the board setting is read on each call, on the server's side.
func piAutoModeWanted(tool config.Tool) bool {
	return !strings.EqualFold(strings.TrimSpace(tool.AutoMode), "off")
}

// piClaudeMCPWanted reports whether a pi tool's sessions get the operator's
// Claude Code MCP servers (config.Tool.MCPServers).
func piClaudeMCPWanted(tool config.Tool) bool {
	return !strings.EqualFold(strings.TrimSpace(tool.MCPServers), "off")
}

// withClaudeMCP gives a pi or omp launch the MCP servers a Claude Code
// session in its directory would connect to. The pane's prelude reads them
// (WriteClaudeMCP), since only the pane starts in the session's directory;
// the launch names where they will be. Pi's extension registers them from
// that file (piext.ClaudeMCPEnv); omp loads the directory as a plugin.
func withClaudeMCP(configDir, command string, env map[string]string, id string, omp bool) (string, map[string]string) {
	keyDir := parentseal.KeyDir(configDir)
	env[piext.ClaudeMCPEnv] = piext.ClaudeMCPConfig(keyDir, id)
	if omp {
		command += " " + piext.OmpPluginArgv(tmux.ShellQuote(piext.ClaudeMCPDir(keyDir, id)))
	}
	return command, env
}

// WriteClaudeMCP writes session id's servers from the operator's Claude Code
// config for a session in dir, less the board's own, which the launch
// supplies with the session's token. A config it cannot read leaves the
// session with the board's server only, so a failure here is not a failed
// launch.
func WriteClaudeMCP(configDir, id, home, dir string) {
	if !extension.ValidSessionID(id) {
		return
	}
	servers, err := claudemcp.Read(home, dir, []string{mcpreg.ServerName}, os.LookupEnv)
	if err != nil {
		logging.Warn("pi: could not read the Claude Code MCP servers", logging.Err(err))
	}
	if err := piext.WriteClaudeMCP(parentseal.KeyDir(configDir), id, servers); err != nil {
		logging.Warn("pi: could not write the session's Claude Code MCP servers", logging.Err(err))
	}
}

// PreludeVerb is the gate-inbox verb a pi pane runs first: it writes the
// session's auto-mode token (WriteAutoModeConfig) and its Claude Code MCP
// servers (WriteClaudeMCP), as its flags ask, then execs the pi command.
const PreludeVerb = "pi-prelude"

// AutoModeTokenVerb is the prelude's older name, which writes the auto-mode
// token only; a pane composed before the prelude still runs it.
const AutoModeTokenVerb = "pi-auto-mode-token"

// Prelude flags.
const (
	PreludeAutoMode  = "--auto-mode"
	PreludeClaudeMCP = "--claude-mcp"
)

// withPrelude has a pi pane write its own files before pi starts. The
// process composing the launch may be unable to: a session that a confined
// session (a pi parent's own MCP server) creates is composed inside that
// confinement, where the key dir is hidden. The pane is the tmux server's
// child, never the composer's, so it can still see the key dir; and the file
// must exist before pi's own confinement starts, which binds only the files
// already there. The pane also starts in the session's directory, which the
// Claude Code MCP servers are read for. A confinement wrapper goes inside
// this, not around it.
func withPrelude(id string, autoMode, claudeMCP bool, command string) string {
	verb := tmux.ShellQuote(Executable()) + " " + PreludeVerb + " " + tmux.ShellQuote(id)
	if autoMode {
		verb += " " + PreludeAutoMode
	}
	if claudeMCP {
		verb += " " + PreludeClaudeMCP
	}
	return verb + " -- /bin/sh -c " + tmux.ShellQuote(command)
}

// WriteAutoModeConfig gives a pi session the token its hook proves itself
// with when it asks auto mode (package piauto) on the board's shared server.
// The token goes into the session's own MCP config in the key dir, the same
// file a shared_mcp launch writes and the one key-dir file a confined
// session can still read (package keyconfine), so auto mode works with
// shared_mcp off and under confinement. Only a running server that proves
// it is the board's gets one: the board keeps it up while a pi tool has
// auto mode on. Without it auto mode only asks, so a failure here is not a
// failed launch, and an existing config (a shared_mcp launch's) is kept.
func WriteAutoModeConfig(configDir, id string) {
	if !extension.ValidSessionID(id) {
		return
	}
	if _, err := os.Stat(mcpshared.ClaudeConfigPath(configDir, id)); err == nil {
		return
	}
	url := mcpshared.URL(configDir)
	if !mcpshared.Healthy(configDir, url) {
		return
	}
	if _, err := mcpshared.WriteClaudeConfig(configDir, url, "", id); err != nil {
		logging.Warn("pi auto mode: could not write the session's server config", logging.Err(err))
	}
}
