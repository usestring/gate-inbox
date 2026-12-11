package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/extensionhost"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
)

// Profile picks which half of the tool surface one server serves. A client
// pays for every tool it is offered -- each name up front, each schema when
// loaded -- and six tools carry nine in ten calls, so a session that only
// delegates is better served by a server offering those and nothing else.
// The rest sit on a second server a launch adds where the session's role
// uses them.
type Profile string

const (
	// ProfileAll serves every tool, which is what every server did before
	// profiles and what a server started without --profile still does.
	ProfileAll Profile = "all"
	// ProfileCore serves the delegation loop: find, start, steer, wait on,
	// answer and file away other sessions, and the shared task list. It
	// also serves the extension tools registered with
	// extension.InCoreProfile.
	ProfileCore Profile = mcpreg.ProfileCore
	// ProfileAdmin serves everything ProfileCore leaves out, every other
	// extension tool included, so the two servers side by side are
	// ProfileAll.
	ProfileAdmin Profile = "admin"
)

// ProfileFlag is the mcp verb's flag naming the profile to serve.
const ProfileFlag = mcpreg.ProfileFlag

// ParseProfile reads a --profile value; "" is ProfileAll.
func ParseProfile(value string) (Profile, error) {
	switch Profile(strings.TrimSpace(value)) {
	case "", ProfileAll:
		return ProfileAll, nil
	case ProfileCore:
		return ProfileCore, nil
	case ProfileAdmin:
		return ProfileAdmin, nil
	}
	return "", fmt.Errorf("%s %q is not a profile; use core, admin or all", ProfileFlag, value)
}

// coreTools is ProfileCore, chosen from 7,639 calls over 45 days of
// transcripts. The six delegation tools carried 91.6% of them; list_sessions
// (239), revive_session (106), task (57), grant_permission (49),
// message_status (28) and kill_session (28) are the next most called host
// tools. rename is called rarely (16) but every launch that asks an agent to
// name itself names this tool, so a session without it cannot comply. Every
// other host tool was called at most 13 times, and ten never were.
// dismiss_dialog came later and has no call history: it is core because the
// send_session and answer_session refusals name it, and both are core.
var coreTools = []string{
	"list_sessions",
	"create_session",
	"read_session",
	"send_session",
	"wait_for_session",
	"answer_session",
	"dismiss_dialog",
	"archive_session",
	"revive_session",
	"kill_session",
	"task",
	"grant_permission",
	"message_status",
	"rename",
	"report_status",
}

// alwaysLoadKey is the tool _meta key Claude Code reads to load a tool's
// schema up front instead of deferring it behind tool search. Claude Code
// defers MCP tools by default and defers them again after every compaction,
// so a coordinator that steers children all day re-searches for the same
// few tools each time: one long-running session did so 309 times over 110
// compactions. Other clients ignore an unknown _meta key, and an operator's
// server-level alwaysLoad still overrides it either way.
const alwaysLoadKey = "anthropic/alwaysLoad"

// alwaysLoadTools are the tools nearly every session calls. The rest of the
// surface stays deferred, because each tool loaded up front is paid for in
// every turn's context whether it is called or not. read_session and
// wait_for_session were here too, at about 1,325 tokens between them, but
// over a week of 61,240 managed requests 70% came from sessions that had not
// yet called either (most never do: children rarely watch anyone). Leaving
// them out of those requests saved 60.7M tokens against 17.1M for the 170
// tool searches the coordinators then made, re-reading their context once
// per search, so they are deferred like the rest.
var alwaysLoadTools = []string{
	"send_session",
	"report_status",
}

// alwaysLoad is the _meta of a tool in alwaysLoadTools.
func alwaysLoad() mcp.Meta {
	return mcp.Meta{alwaysLoadKey: true}
}

// finishCheckTools are listed only to a board with the finish check on
// (store.FinishCheckSetting), the one reader of what they send. Elsewhere a
// report is a tool call nothing reads: over 3.65 days of one board's
// transcripts, 1,404 of them, 619 sent on a model call of their own, and
// report_status's schema rode every call because it is always loaded.
var finishCheckTools = []string{"report_status"}

// hideUnreadTools leaves finishCheckTools out of every tool list while
// configDir's board has the finish check off. The setting is read on each
// list, not when the server is built, because the shared server outlives
// the setting (mcpshared): a client lists the tools once, when it connects,
// so a session started after the operator turns the check on or off gets
// the tools to match. A call to a hidden tool still runs, so a session that
// listed it before the check went off is not refused mid-session.
func hideUnreadTools(configDir string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			listed, ok := result.(*mcp.ListToolsResult)
			if !ok || listed == nil || store.FinishCheckOn(configDir) {
				return result, err
			}
			listed.Tools = slices.DeleteFunc(slices.Clone(listed.Tools), func(tool *mcp.Tool) bool {
				return slices.Contains(finishCheckTools, tool.Name)
			})
			return listed, err
		}
	}
}

// inProfile reports whether profile serves the tool called name.
// extensionCore are the extension tools registered with
// extension.InCoreProfile. Any other extension tool is admin only: what a
// build adds is for the sessions whose role asks for it, so an extension
// opts in by name the few a child needs for its own task, such as publishing
// what it made. A name is core or admin, never both, so core and admin side
// by side are ProfileAll with nothing served twice.
func inProfile(profile Profile, name string, extensionCore []string) bool {
	core := slices.Contains(coreTools, name) || slices.Contains(extensionCore, name)
	switch profile {
	case ProfileCore:
		return core
	case ProfileAdmin:
		return !core
	}
	return true
}

// coreInstructions is serverInstructions for a server offering only the core
// tools: it names none of the tools the admin server holds, so a session
// without that server is never sent looking for one. It names no extension
// tool either, core or not: an extension's tool describes itself.
const coreInstructions = instructionsIntro + "\n\n" + coreDelegation + "\n\n" + crossSessionRule + "\n\n" + careRule

// coreDelegation is serverDelegation naming only core tools.
const coreDelegation = mcpreg.DelegationRule + ` Use create_session, not your CLI's built-in subagent tool (Agent/Task, spawn_agent, opencode's subagent), so it shows on the user's board; keep those for quick read-only lookups. Give each a full brief, and its own checkout in a shared repo. Track plans with the task tool; steer with read_session, send_session and wait_for_session. Your children: answer what your brief settles, ask your user the rest verbatim, then answer_session.`

// adminInstructions rides beside coreInstructions on a session given both
// servers, so it says only what the admin tools add.
const adminInstructions = `These are Gate Inbox's less used tools, served beside the gate-inbox server's session tools; reach for them when the work calls for one.

Use a terminal for shell work the user should watch or take over, such as SSH; keep one-shot commands in your normal tools. Call list_terminals first and reuse a running terminal. create_terminal nests under this session; drive it with send_terminal and read_terminal, then close_terminal.

send_children sends one correction to your whole fan-out; cleanup_children archives every finished child at once. When sessions share one checkout, reserve_files the paths you edit. Pass list_models, list_accounts and list_providers names to create_session rather than guessing them. Groups, priority, mute, account switches and migrations change the user's board: use them when the user asks, never make a group for a fan-out.

Everything here acts on the user's machine; treat it with the care of shell commands.`

// instructionsFor is the block profile's server opens with.
func instructionsFor(profile Profile) string {
	switch profile {
	case ProfileCore:
		return coreInstructions
	case ProfileAdmin:
		return adminInstructions
	}
	return serverInstructions
}

// NewProfileServer is NewServer serving only profile's tools. Both servers
// register every host tool and the build's extensions and then drop what
// the other profile serves, so an extension is still refused a name the
// host serves, and its InCoreProfile tools land on core and its others on
// admin. Only the admin server's instructions carry the extension notes: a
// child given only core is not told about extensions it has no tools from.
func NewProfileServer(configDir, sessionID, version string, extensions []extension.Extension, steering string, profile Profile) *mcp.Server {
	if profile == ProfileAll {
		return NewServer(configDir, sessionID, version, extensions, steering)
	}
	words := sessioncmd.MCPVocabulary()
	sessions := sessioncmd.NewSessions(configDir, words)
	instructions := instructionsFor(profile)
	registry, notes := configureExtensions(configDir, extensions)
	if profile == ProfileAdmin {
		instructions = withExtensionNotes(instructions, notes)
	} else {
		instructions = withSteering(instructions, steering, namingAsks(configDir))
	}
	server := buildServer(configDir, sessionID, version, sessioncmd.NewTerminals(configDir, words), sessions, instructions)
	extensionCore := registerExtensions(server, registry, extension.SessionContext{
		SessionID: sessionID,
		Host:      extensionhost.New(configDir, sessionID, sessions),
	})
	keepProfile(server, profile, extensionCore)
	// Last, so keepProfile and the extensions above see every tool.
	server.AddReceivingMiddleware(hideUnreadTools(configDir))
	return server
}

// keepProfile removes from server every tool profile does not serve.
// extensionCore are the extension tools registered for the core profile.
func keepProfile(server *mcp.Server, profile Profile, extensionCore []string) {
	names, err := registeredToolNames(server)
	if err != nil {
		logging.Info("mcp profile not applied", "profile", profile, "error", err)
		return
	}
	var drop []string
	for _, name := range names {
		if !inProfile(profile, name, extensionCore) {
			drop = append(drop, name)
		}
	}
	server.RemoveTools(drop...)
}

// argAliases maps, per tool, an argument name models have been seen sending
// to the name the schema has. Each was a refused call in recorded
// transcripts: the model reached for the name a neighbouring tool, or most
// APIs, use. Rewriting it before the schema is checked serves what the call
// meant without advertising a second name for the same field.
var argAliases = map[string]map[string]string{
	"wait_for_session": {"timeout_seconds": "timeout_s"},
	// 55 report_status calls in three days were refused for these: the
	// tool's schema is deferred, so a model calls it from its name alone.
	// The board reads reports back from the transcript, which keeps the
	// names sent, so search.statusReportInput accepts the same two.
	"report_status": {"status": "state", "summary": "note"},
}

// aliasArgs is the receiving middleware that applies argAliases. A call
// naming both an alias and its target keeps the target and drops the alias,
// rather than failing on a field the caller also spelt correctly.
func aliasArgs(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		params, isCall := req.GetParams().(*mcp.CallToolParamsRaw)
		if isCall {
			if aliases, ok := argAliases[params.Name]; ok {
				params.Arguments = rewriteArgs(params.Arguments, aliases)
			}
		}
		return next(ctx, method, req)
	}
}

func rewriteArgs(raw json.RawMessage, aliases map[string]string) json.RawMessage {
	var args map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil {
		return raw
	}
	changed := false
	for alias, target := range aliases {
		value, ok := args[alias]
		if !ok {
			continue
		}
		delete(args, alias)
		if _, taken := args[target]; !taken {
			args[target] = value
		}
		changed = true
	}
	if !changed {
		return raw
	}
	rewritten, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	return rewritten
}
