// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

// Package mcpreg registers the Gate Inbox MCP server into the sessions
// the manager spawns, per tool. Each supported tool has a registration
// style: a launch flag or a generated config file. Generated artifacts live under the manager's hooks
// directory and reference the running binary, so any install location
// (homebrew, go install) works untouched.
package mcpreg

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// ServerName is the MCP server entry every session gets, which names its
// tools mcp__gate-inbox__*.
const ServerName = "gate-inbox"

const serverName = ServerName

// ToolPrefix is how Claude Code names this server's tools in a permission
// rule or an --allowedTools list: the prefix before the tool's own name.
const ToolPrefix = "mcp__" + ServerName + "__"

// generatedPrefix names every file this package writes under the hooks
// directory. The directory can be shared with a build from before the
// rename, which writes the same files under the bare names with its own
// server name inside; a session reads its config at startup, so one shared
// path would hand it whichever build wrote last.
const generatedPrefix = "gate-inbox-"

const StyleNone = "none"

// Style resolves a tool's registration style: the explicit `mcp` config
// value wins, otherwise a tool whose config key names a known style -- built
// in or an extension's driver -- uses it, and anything else registers
// nothing. An explicit style nothing implements reads as none here; Resolve
// is what refuses it, and a launch goes through Resolve.
func Style(toolName, explicit string) string {
	style, err := Resolve(toolName, explicit)
	if err != nil {
		return StyleNone
	}
	return style
}

// Resolve is Style, refusing an explicit style that neither the core nor
// any enabled extension's driver implements.
func Resolve(toolName, explicit string) (string, error) {
	if explicit != "" {
		if tooldrivers.Known(explicit) {
			return explicit, nil
		}
		return "", tooldrivers.CheckTool(toolName, config.Tool{MCP: explicit})
	}
	if tooldrivers.Known(toolName) {
		return toolName, nil
	}
	return StyleNone, nil
}

// Apply mutates a session launch so the tool sees the MCP server: it may
// append flags to command, add environment variables, write a config file
// under hooksDir, or run a one-time registration. exe is the Gate Inbox
// binary the generated configs point at. model is the model the session was
// asked to run on, for the tool whose generated config is the only place it
// can be named; every other style leaves it to the command line. A claude
// launch is steered as on a board with the finish check off; see
// ApplyProfile.
func Apply(style, exe, hooksDir, command string, env map[string]string, model string) (string, error) {
	return apply(style, exe, hooksDir, command, env, model, "", "", false, false, true)
}

// ApplyProfile is Apply registering a server that serves only profile's
// tools; "" is every tool, as Apply. skip turns the session's permission
// prompts off through the config the style generates, which only the opencode
// style has; any other style refuses it rather than launch with the prompts
// the operator turned off. sharedConfig, when set, is the config a launch
// wrote pointing a claude session at the shared server (mcpshared) instead
// of a server of its own. reportStatus is whether the board reads the
// session's report_status calls (store.FinishCheckSetting): a claude launch
// carries reportStatusRule only then, as the server lists the tool only then.
func ApplyProfile(style, exe, hooksDir, command string, env map[string]string, model, profile, sharedConfig string, skip, reportStatus bool) (string, error) {
	return apply(style, exe, hooksDir, command, env, model, profile, sharedConfig, skip, reportStatus, true)
}

// Preview is Apply without the side effects: the same command and the same
// environment, composed against the paths the configs would be written to,
// with nothing written and no registration run.
//
// It exists to show a person the command a launch would run. A rehearsal that wrote a config file, or shelled out
// to register an MCP server, would be doing part of the thing it is there to
// avoid doing -- and it fails on a machine where those paths are not writable,
// which is exactly when somebody is reading a dry run.
func Preview(style, exe, hooksDir, command string, env map[string]string, model string) (string, error) {
	return apply(style, exe, hooksDir, command, env, model, "", "", false, false, false)
}

// PreviewProfile is Preview for ApplyProfile.
func PreviewProfile(style, exe, hooksDir, command string, env map[string]string, model, profile, sharedConfig string, skip, reportStatus bool) (string, error) {
	return apply(style, exe, hooksDir, command, env, model, profile, sharedConfig, skip, reportStatus, false)
}

func apply(style, exe, hooksDir, command string, env map[string]string, model, profile, sharedConfig string, skip, reportStatus, write bool) (string, error) {
	config := func(name string, content []byte) (string, error) {
		if !write {
			return filepath.Join(hooksDir, hooks.GeneratedName(name, content)), nil
		}
		return writeConfig(hooksDir, name, content)
	}
	if skip && style != "opencode" {
		return "", fmt.Errorf("mcp style %q generates no config that can turn permission prompts off", style)
	}
	switch style {
	case "claude":
		// The server stays out of the Gate Inbox plugin: a plugin's server
		// tools are named mcp__plugin_gate-inbox_<server>__*, which no rule
		// naming mcp__gate-inbox__* matches.
		path := sharedConfig
		if path == "" {
			var err error
			if path, err = config(generatedPrefix+"mcp-claude.json", claudeConfig(exe, profile)); err != nil {
				return "", err
			}
		}
		steering, err := config(claudeSteeringFile, []byte(claudeSteeringFor(reportStatus)))
		if err != nil {
			return "", err
		}
		return withClaudeSteering(command+" --mcp-config "+tmux.ShellQuote(path), steering), nil
	case "codex":
		overrides := []string{
			fmt.Sprintf(`mcp_servers.%s.command=%q`, serverName, exe),
			fmt.Sprintf(`mcp_servers.%s.args=%s`, serverName, codexArgs(profile)),
			fmt.Sprintf(`mcp_servers.%s.env_vars=[%q]`, serverName, hooks.EnvSessionID),
			`features.default_mode_request_user_input=true`,
			// A developer message beside codex's own instructions, where
			// model_instructions_file would replace them. It overrides a
			// developer_instructions the operator's config.toml sets.
			fmt.Sprintf(`developer_instructions=%q`, launchSteering(style)),
		}
		for _, override := range overrides {
			command += " -c " + tmux.ShellQuote(override)
		}
		return command, nil
	case "opencode":
		return opencodeCommand(exe, hooksDir, command, env, model, profile, skip, write, config)
	case "antigravity":
		return antigravityCommand(exe, command, env, profile, write)
	case StyleNone:
		return command, nil
	default:
		return applyDriver(style, exe, hooksDir, command, env, model, write)
	}
}

// opencodeCommand is apply for the opencode style; config writes (or, in a
// preview, only names) a generated file.
func opencodeCommand(exe, hooksDir, command string, env map[string]string, model, profile string, skip, write bool, config func(name string, content []byte) (string, error)) (string, error) {
	plugin := ""
	if skip {
		var err error
		if plugin, err = skipPermissionsPlugin(hooksDir, write); err != nil {
			return "", err
		}
	}
	shared, sharedContent := generatedPrefix+"mcp-opencode.json", opencodeConfig(exe, "", profile, "")
	name, content := shared, sharedContent
	if model != "" || skip {
		// v2's TUI has no model flag; the config's model key is where a
		// chosen model goes, and its plugins list is where the session's
		// skip permissions go, so a session on either gets a config of
		// its own.
		name, content = generatedPrefix+"mcp-opencode-"+env[hooks.EnvSessionID]+".json", opencodeConfig(exe, model, profile, plugin)
	}
	path, err := config(name, content)
	if err != nil {
		return "", err
	}
	env["OPENCODE_CONFIG"] = path
	// v2 runs every session against one background service per user,
	// started by whichever opencode ran first and living on from there.
	// That service reads its own environment, not the client's: the
	// config this launch points at is ignored, and the MCP server it
	// spawns resolves {env:GATE_INBOX_SESSION_ID} to the id of the
	// session that happened to start it, so every session's rename lands
	// on that one row. A private server per session is what makes the
	// generated config, and this session's identity, reach the agent.
	//
	// A private server costs a session about 300 MB, so the pane runs
	// the opencode-attach verb first, which attaches it to the board's
	// one shared server instead when [opencode] server allows, and falls
	// back to --standalone itself otherwise. The shared server serves
	// every tool, so a session restricted to a profile keeps a private
	// one: no --server-config is what tells the verb so.
	opencodeMemoryEnv(env)
	attach := tmux.ShellQuote(exe) + " " + OpencodeAttachVerb
	if model != "" {
		attach += " --model " + tmux.ShellQuote(model)
	}
	if skip {
		attach += " --auto"
	}
	// A session on a provider keeps a private server too: the shared one
	// reads its own environment, not this session's, so the provider's
	// inline config and key would never reach it.
	if profile == "" && tmux.Lookup(env, extension.ProviderNameEnv) == "" {
		sharedPath, err := config(shared, sharedContent)
		if err != nil {
			return "", err
		}
		attach += " --server-config " + tmux.ShellQuote(sharedPath)
	}
	// A provider session with no profile restriction, no skip-permissions
	// plugin and no tracked workload may instead take the board's warmed
	// standby server when the standby experiment is on: the verb checks
	// the experiment itself, so the flag alone changes nothing while it
	// is off. The exclusions are the standby server's own limits: it
	// serves every tool (a profile's restriction would vanish), it was
	// started without the skip plugin, and it carries no session's
	// tracking headers.
	if profile == "" && !skip && tmux.Lookup(env, extension.ProviderNameEnv) != "" &&
		tmux.Lookup(env, trackusage.Env) == "" {
		attach += " --standby"
	}
	return attach + " -- " + command, nil
}

// SharedServerConfig writes the generic config a server shared by
// sessions loads (no model, no profile, no skip plugin) under hooksDir
// and names it. The board's warmed standby server starts on the same
// file the shared server does.
func SharedServerConfig(exe, hooksDir string) (string, error) {
	return writeConfig(hooksDir, generatedPrefix+"mcp-opencode.json", opencodeConfig(exe, "", "", ""))
}

// applyDriver hands the launch to the extension driver answering style. A
// style with no driver is refused: launching as if it had said none is what
// left a session without the board's tools and nothing saying why.
func applyDriver(style, exe, hooksDir, command string, env map[string]string, model string, write bool) (string, error) {
	driver, ok, err := tooldrivers.Lookup(style)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("mcp style %q is not one this build has", style)
	}
	ctx, cancel := tooldrivers.Context()
	defer cancel()
	launched, err := driver.RegisterMCP(ctx, extension.MCPRequest{
		ServerName:   ServerName,
		Executable:   exe,
		SessionIDEnv: hooks.EnvSessionID,
		SessionID:    env[hooks.EnvSessionID],
		HooksDir:     hooksDir,
		Command:      command,
		Env:          maps.Clone(env),
		Model:        model,
		DryRun:       !write,
	})
	if err != nil {
		return "", fmt.Errorf("mcp style %q: %w", style, err)
	}
	for key, value := range launched.Env {
		// The host's own variables are how the session and its server find
		// the board; a driver adds to the environment, never redirects it.
		if _, taken := env[key]; taken {
			continue
		}
		env[key] = value
	}
	if launched.Command != "" {
		command = launched.Command
	}
	return command, nil
}

// forwardedSessionID is the env block that hands a session's id to the MCP
// server it spawns, in the tool's own reference syntax.
func forwardedSessionID(open, close string) map[string]string {
	return map[string]string{hooks.EnvSessionID: open + hooks.EnvSessionID + close}
}

func claudeConfig(exe, profile string) []byte {
	config := map[string]any{
		"mcpServers": map[string]any{
			serverName: map[string]any{
				"command": exe,
				"args":    serverArgs(profile),
				"env":     forwardedSessionID("${", "}"),
			},
		},
	}
	data, _ := json.MarshalIndent(config, "", "  ")
	return data
}

// opencodeConfig is the generated config a managed opencode session runs
// with, in the v2 schema: servers under mcp.servers and slash commands under
// commands. v2 still takes a v1 mcp.<name> entry, but serves its tools only
// through code mode, and drops a v1 command block, so /rename went missing.
// model, when set, is the model the session was asked for; v2 reads it from
// here because its TUI has no flag for one. plugin, when set, is the
// skip-permissions plugin directory the session loads (skipPermissionsPlugin).
//
// v2 accepts a config instructions list but loads nothing from it: its only
// standing instructions are AGENTS.md files and each MCP server's own
// instructions. So the silent naming and delegation steering ride the
// server, which appends them to its block when started with SteeringFlag.
// Nothing lands in the user message the session's own title is eventually
// written from, and the steering arrives only where the tools it names do.
func opencodeConfig(exe, model, profile, plugin string) []byte {
	config := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"mcp": map[string]any{
			"servers": map[string]any{
				serverName: map[string]any{
					"type":        "local",
					"command":     append([]string{exe}, serverArgs(profile, SteeringFlag, "opencode")...),
					"environment": forwardedSessionID("{env:", "}"),
					// Code mode, v2's default, hides a server's tools behind
					// its exec tool; the steering and every tool description
					// name them as tools the model calls directly.
					"codemode": false,
				},
			},
		},
		// /rename for the r key: the template runs as a durable user prompt
		// in the current session and schedules normal model execution.
		// Config sources merge, so every other source's commands are kept.
		"commands": map[string]any{
			"rename": map[string]any{
				"description": "Name this session after the work it is doing",
				"template":    renameCommandTemplate,
			},
		},
	}
	if model != "" {
		config["model"] = model
	}
	if plugin != "" {
		// Plugin arrays merge across config sources, so the operator's own
		// plugins still load beside this one.
		config["plugins"] = []string{plugin}
	}
	data, _ := json.MarshalIndent(config, "", "  ")
	return data
}

// renameCommandTemplate is the /rename the manager registers into every
// opencode session it starts. It mirrors the shared rename command: the
// MCP tool first, the shell command only as fallback, and one reporting line
// and then stop -- the operator asked for a name, not for work.
const renameCommandTemplate = `Call the "rename" tool on the "gate-inbox" MCP server with the name, then report in one line what it actually did and stop. Do not resume the previous task in this turn; the operator asked for a name, not for work.

Use the shell only when that tool is not available in this session: run "$GATE_INBOX_BIN" rename "<name>" once, bare, with no pipe after it so the exit status is the command's own. $GATE_INBOX_BIN is the path this session was launched with, because the manager runs from its own checkout and is not on PATH. If it fails with "read-only file system", that is the Bash sandbox refusing the manager's state directory, not the manager: run the same command once more with the sandbox disabled and report that result.

If $ARGUMENTS is non-empty, that is the name — kebab-case it and use it verbatim, without second-guessing the operator's wording.

Otherwise take the name from this conversation: 2-4 words, kebab-case, describing the broad feature or theme of the whole session, not the subtask in front of you right now. Prefer what the session has been about across its turns to whatever was said in the last one.

Report the result, never your intention: an error from the tool, or a non-zero exit or any error on the command's output, is a rename that did not happen. Never invent a fallback: renaming anything else leaves the manager's own name behind.`

// renameSteering is the silent half of opencode naming: guidance the model
// reads in system context from session start, instead of a directive
// prepended to the first user message. Naming late, once the task is
// understood, is what keeps the name specific instead of vague.
func renameSteering() []byte {
	return []byte(`# Session naming

This session is managed by Gate Inbox, which lists it under a short name. After you understand what the session is about — not as your first action — name it once by calling the "rename" tool on the "gate-inbox" MCP server with a short 2-4 word kebab-case name for the broad feature or theme of the whole session (not one subtask of a larger feature). If that tool is not available in this session, run "$GATE_INBOX_BIN" rename "<name>" once in the shell instead. Rename only this once, then carry on with what you were doing. Do not rename again later unless the user explicitly asks.
`)
}

// writeConfig writes content under a name stamped with it (see
// hooks.GeneratedName), so a launcher running another build never rewrites
// the file this build's sessions read.
// OpencodeAttachVerb is the gate-inbox verb a launched opencode pane runs
// to reach its server; see the opencode style in apply.
const OpencodeAttachVerb = "opencode-attach"

func writeConfig(dir, name string, content []byte) (string, error) {
	return hooks.WriteGenerated(dir, name, content)
}

// opencodeMemoryEnv turns off opencode's native fuzzy file finder
// (OPENCODE_DISABLE_FFF) and its file watcher
// (OPENCODE_DISABLE_FILEWATCHER) in each launched session's private
// server. The finder indexes the whole working tree in memory and keeps
// a dozen threads on it; without it opencode uses the plain filesystem
// search it already uses for a directory outside version control. By PSS
// that is about 39 MB less per session in a small repository and more in
// a large one, where the first glob and grep calls also got faster
// (9.1 s to 1.8 s, 7.5 s to 2.0 s on a 19.6k-file tree). The watcher
// registers dozens of fs-event watches at server start (the instruction
// files up the tree, the skill directories, the working tree itself) and
// was about 0.9 s of a private server's cold start in paired timings;
// nothing in a launched session needs it, as its tools read the files
// they are asked for directly.
//
// A value the operator set themselves is left alone.
func opencodeMemoryEnv(env map[string]string) {
	for _, key := range []string{"OPENCODE_DISABLE_FFF", "OPENCODE_DISABLE_FILEWATCHER"} {
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if _, set := env[key]; set {
			continue
		}
		env[key] = "1"
	}
}
