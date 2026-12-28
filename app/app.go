// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

// Package app is the board as a library: the composition root every
// entry point of the executable goes through. A module that wants its own
// build of the board -- with extensions of its own compiled in -- writes a
// main that calls Run, and gets the same TUI, CLI and per-session MCP server
// this module's own command does.
//
// The executable is one program with three faces. With no arguments it is
// the interactive board; "mcp" is the MCP server every session it spawns
// is registered with, re-executing this same binary; anything else is a CLI
// command a session runs from its own shell. Run serves all three from one
// Options, so the extensions a build carries are the same set whichever
// face is asked.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/cli"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/extensionhost"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/mcprelay"
	"github.com/usestring/gate-inbox/internal/mcpserver"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// Options is what a build of the board is composed from.
type Options struct {
	// Extensions are the optional features compiled into this build, in
	// the order their tools are registered. The slice is the whole set:
	// nothing registers itself.
	Extensions []extension.Extension
	// ActiveWork adds shared claims to the experimental launch overlap check.
	ActiveWork extension.ActiveWorkSource
	// BuildInfo describes the executable.
	BuildInfo BuildInfo
	// ConfigDefaults is config.toml text laid under the operator's own file
	// on every load: a key the file defines wins, even defined empty; a key
	// only these define comes from here; anything still unset takes the
	// built-in default. Tables merge key by key, and any other value, an
	// array included, is replaced whole. It is how a distribution fills in
	// what DistributionSupplied lists without rewriting anybody's file. Run
	// refuses text that does not parse or names a key the board does not
	// read.
	ConfigDefaults string
	// SnippetDefaults are snippets.json entries this build supplies, merged
	// by key under the operator's own file every time it is loaded. An
	// entry the operator's file has for the same key wins, so binding that
	// key to something else is how an operator replaces one. They are never
	// written into the file, and a first run leaves their keys out of the
	// starting set it writes. Run refuses an entry that could not bind.
	SnippetDefaults []Snippet
	// RestartFlagDefaults are restart_flags.json entries this build
	// supplies, merged by key under the operator's own file every time it
	// is loaded. Same overlay rule as SnippetDefaults.
	RestartFlagDefaults []RestartFlag
}

// Name is the command this program is run as.
const Name = "gate-inbox"

// BuildInfo describes the executable Run is serving.
type BuildInfo struct {
	// Version is the release this build reports, usually stamped in with
	// -ldflags. Empty or "dev" falls back to the module version a
	// `go install` at a tag records, and to "dev" when there is none.
	Version string
}

// ErrUnknownCommand is what Run returns for a verb it does not know.
var ErrUnknownCommand = errors.New("unknown command")

// ExitCode is the process status a main should exit with for what Run
// returned: 0 for nil, 2 for a mistyped command, 3 when a launch needs the
// user's approval, 75 when a source route is unavailable, and 1 otherwise.
func ExitCode(err error) int {
	var approval *sessioncmd.LaunchApprovalNeeded
	var refused *sessioncmd.AnswerRefused
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUnknownCommand):
		return 2
	case errors.As(err, &approval):
		return sessioncmd.LaunchApprovalExitCode
	case errors.As(err, &refused):
		return sessioncmd.AnswerRefusedExitCode
	case errors.Is(err, sessioncmd.ErrRouteUnavailable):
		return 75
	default:
		return 1
	}
}

// Run is the whole program: args are the command-line arguments after the
// program name. It prints its own output; the error it returns is for the
// caller to print and to turn into an exit status with ExitCode.
func Run(ctx context.Context, args []string, opts Options) error {
	// The demo's gh and briefing answers are read before the build's
	// extensions are configured: the scratch board calls them in place of
	// gh on every page fetch, and they must not load a real config or touch
	// an account.
	if len(args) >= 2 && args[0] == "demo" {
		switch args[1] {
		case "gh":
			return demoGH(args[2:])
		case "briefing":
			return demoBriefing(args[2:])
		}
	}
	info, hasInfo := debug.ReadBuildInfo()
	version := resolveVersion(opts.BuildInfo.Version, info, hasInfo)
	// The commit's linker stamp is the one traces already read, so the
	// board and its traces cannot name two different commits.
	commit := resolveCommit(tracing.Revision, info, hasInfo)
	// Traces report the tag only when there is one. resolveVersion's "dev"
	// is the absence of a release, and a dataset cannot tell a placeholder
	// from a version somebody shipped.
	if version != devVersion {
		tracing.Release = version
	}

	if err := useSnippetDefaults(opts.SnippetDefaults); err != nil {
		return err
	}
	if err := useRestartFlagDefaults(opts.RestartFlagDefaults); err != nil {
		return err
	}

	// A build whose extension set is malformed -- two with one ID, one with
	// no ID -- or whose defaults configure an extension it does not carry is
	// broken whichever face is asked, and says so before any of them does
	// anything.
	registry, err := extension.NewRegistry(opts.Extensions)
	if err != nil {
		return err
	}
	if _, err := config.UseDefaults(opts.ConfigDefaults); err != nil {
		return err
	}
	if err := defaultsOwnedBy(registry); err != nil {
		return err
	}
	accounts.UseChooser(chooserOf(registry))
	cli.UseExtensionCheck(registry.CheckSection)
	accounts.UseToolDeciders(toolDecidersOf(registry))
	providers.UseChooser(providerChooserOf(registry))
	providers.UseKeepers(providerKeepersOf(registry))
	providers.UseOrderers(modelOrderersOf(registry))
	providers.UseOfferers(providerOfferersOf(registry))
	sessionhooks.Use(sessionHooksOf(registry))
	sessionhooks.UseSessions(&spawnReader{})
	// Spawned notifications go out in the background; a command that
	// launched a session must not exit before its policies hear of it.
	defer sessionhooks.Drain()
	table := subcommands(ctx, version, opts.Extensions, opts.ActiveWork)
	table["demo"] = func(args []string) error {
		return demoCommand(ctx, version, commit, registry, args)
	}
	extra, err := extensionCommands(opts.Extensions, table)
	if err != nil {
		return err
	}
	for _, entry := range extra {
		table[entry.command.Name] = runExtensionCommand(ctx, registry, entry)
	}
	tooldrivers.Use(driversOf(registry))

	if name, ok, err := instanceFlag(args); ok {
		if err != nil {
			return err
		}
		return runInstance(version, commit, registry, name)
	}
	if len(args) == 0 {
		return runBoard(version, commit, registry, false)
	}
	if len(args) == 1 && args[0] == AllowBreakingMigrationFlag {
		store.AllowBreakingMigrations()
		return runBoard(version, commit, registry, false)
	}
	switch args[0] {
	case "help", "--help", "-h":
		return printHelp(os.Stdout, extra)
	case "--version", "-v":
		fmt.Println(Name, version)
		return nil
	case "--log-path", "logs":
		return printLogPath(os.Stdout)
	}
	command, ok := table[args[0]]
	if !ok {
		// An unknown verb is a mistyped command, never a request for the
		// board: falling through to the board from a session's shell
		// evicted the operator's running board.
		return unknownCommand(args[0])
	}
	if err := command(args[1:]); err != nil {
		// A subcommand's -h has already printed its usage, and asking for
		// it is not a failure.
		if errors.Is(err, cli.ErrUsageShown) {
			return nil
		}
		return err
	}
	return nil
}

// chooserOf finds the build's account chooser the first time a launch needs
// one. The board has configured every extension by then; a CLI command or
// the MCP server has not, and configures only the one supplying the chooser.
func chooserOf(registry *extension.Registry) func() (extension.AccountChooser, error) {
	return sync.OnceValues(func() (extension.AccountChooser, error) {
		if registry.Configured() {
			return registry.AccountChooser("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		return registry.AccountChooser(dir, cfg.Extensions)
	})
}

// providerChooserOf finds the build's default-provider chooser the first
// time a launch that names no provider asks, configuring as chooserOf does.
func providerChooserOf(registry *extension.Registry) func() (extension.DefaultProviderChooser, error) {
	return sync.OnceValues(func() (extension.DefaultProviderChooser, error) {
		if registry.Configured() {
			return registry.DefaultProviderChooser("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		return registry.DefaultProviderChooser(dir, cfg.Extensions)
	})
}

// providerKeepersOf finds the build's ProviderKeepers the first time a
// relaunch of a session on a provider asks, configuring as chooserOf does.
// A config that does not load leaves every session on its provider, as the
// relaunch would have been without them.
func providerKeepersOf(registry *extension.Registry) func() []extension.ProviderKeeper {
	return sync.OnceValue(func() []extension.ProviderKeeper {
		if registry.Configured() {
			return registry.ProviderKeepers("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil
		}
		cfg, err := config.Load()
		if err != nil {
			return nil
		}
		return registry.ProviderKeepers(dir, cfg.Extensions)
	})
}

// modelOrderersOf finds the build's ModelOrderers the first time the
// new-session form asks, configuring as providerChooserOf does. A config that
// does not load orders nothing: the form keeps each provider's order.
func modelOrderersOf(registry *extension.Registry) func() []extension.ModelOrderer {
	return sync.OnceValue(func() []extension.ModelOrderer {
		if registry.Configured() {
			return registry.ModelOrderers("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil
		}
		cfg, err := config.Load()
		if err != nil {
			return nil
		}
		return registry.ModelOrderers(dir, cfg.Extensions)
	})
}

// toolDecidersOf finds the build's ToolDeciders the first time auto, the
// new-session box or settings asks, configuring as modelOrderersOf does. A
// config that does not load decides nothing: auto asks the account chooser.
func toolDecidersOf(registry *extension.Registry) func() []extension.ToolDecider {
	return sync.OnceValue(func() []extension.ToolDecider {
		if registry.Configured() {
			return registry.ToolDeciders("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil
		}
		cfg, err := config.Load()
		if err != nil {
			return nil
		}
		return registry.ToolDeciders(dir, cfg.Extensions)
	})
}

// providerOfferersOf finds the build's ProviderOfferers the first time the
// form or a launch asks, configuring as modelOrderersOf does. A config that
// does not load says nothing: every provider a CLI can run on is offered.
func providerOfferersOf(registry *extension.Registry) func() []extension.ProviderOfferer {
	return sync.OnceValue(func() []extension.ProviderOfferer {
		if registry.Configured() {
			return registry.ProviderOfferers("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil
		}
		cfg, err := config.Load()
		if err != nil {
			return nil
		}
		return registry.ProviderOfferers(dir, cfg.Extensions)
	})
}

// sessionHooksOf finds the build's spawn policies, launch contributors and
// migration observers the first time a launch asks, configuring only those
// when nothing has configured the rest, as chooserOf does.
func sessionHooksOf(registry *extension.Registry) func() (*extension.SessionHooks, error) {
	return sync.OnceValues(func() (*extension.SessionHooks, error) {
		if registry.Configured() {
			return registry.SessionHooks("", nil)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		return registry.SessionHooks(dir, cfg.Extensions)
	})
}

// defaultsOwnedBy refuses defaults with an [extensions.<id>] section no
// extension in registry owns. An operator's file with one is refused when a
// face configures its extensions; the defaults ship with the build, so the
// same mistake there is refused up front, on every face.
func defaultsOwnedBy(registry *extension.Registry) error {
	ids := registry.IDs()
	var unowned []string
	for _, id := range config.DefaultExtensionSections() {
		if !slices.Contains(ids, id) {
			unowned = append(unowned, id)
		}
	}
	if len(unowned) == 0 {
		return nil
	}
	have := strings.Join(ids, ", ")
	if have == "" {
		have = "none"
	}
	return fmt.Errorf("config defaults: [extensions] has section(s) no extension in this build owns: %s (this build has: %s)",
		strings.Join(unowned, ", "), have)
}

// driversOf finds the build's tool drivers the first time a tool block
// names a style the core does not implement, configuring as chooserOf does.
func driversOf(registry *extension.Registry) func() (map[string]extension.ToolDriver, error) {
	return sync.OnceValues(func() (map[string]extension.ToolDriver, error) {
		if registry.Configured() {
			return registry.ToolDrivers("", nil, tooldrivers.Builtin)
		}
		dir, err := config.Dir()
		if err != nil {
			return nil, err
		}
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		return registry.ToolDrivers(dir, cfg.Extensions, tooldrivers.Builtin)
	})
}

func unknownCommand(arg string) error {
	return fmt.Errorf("%w %q; run `%s help` for the list", ErrUnknownCommand, arg, Name)
}

func printHelp(w io.Writer, extra []extensionCommand) error {
	// claude-hooks and codex-hooks are left out: the board keeps that setup itself, and the
	// command stays only as a maintenance tool for someone who knows it.
	sections := []cli.HelpSection{{
		Title: "Demo",
		Commands: []cli.HelpEntry{{
			Usage: "demo reviews",
			About: "run the review queue against synthetic data, with no GitHub, model or account calls",
		}},
	}, {
		Title: "Pi gate",
		Commands: []cli.HelpEntry{{
			Usage: "pi-proposals try",
			About: "ask a model for fixes to the Pi gate's benchmark blocks, as the proposals trial would; makes real, capped model calls",
		}, {
			Usage: "pi-proposals export",
			About: "write the proposals trial's block log as eval cases, each labelled by what the user did next",
		}},
	}}
	for _, entry := range extra {
		title := entry.command.Group
		if title == "" {
			title = entry.owner
		}
		i := slices.IndexFunc(sections, func(s cli.HelpSection) bool { return s.Title == title })
		if i < 0 {
			sections = append(sections, cli.HelpSection{Title: title})
			i = len(sections) - 1
		}
		usage := entry.command.Usage
		if usage == "" {
			usage = entry.command.Name
		}
		sections[i].Commands = append(sections[i].Commands, cli.HelpEntry{Usage: usage, About: entry.command.About})
	}
	_, err := fmt.Fprintln(w, cli.Help(sections...))
	return err
}

// printLogPath answers "where do I find the log" without making the user
// guess at a config directory. It runs before the TUI does, so writing to
// stdout here is safe -- and it is the only path in this program that may.
func printLogPath(w io.Writer) error {
	opts, err := logOptions()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "log file:  ", opts.Path)
	fmt.Fprintln(w, "log level: ", logging.LevelName(opts.Level))
	fmt.Fprintf(w, "rotation:   %d MB per file, %d kept, %d MB total, compressed=%v\n",
		opts.MaxSizeMB, opts.MaxBackups, opts.MaxTotalMB, opts.Compress)
	entries, err := os.ReadDir(filepath.Dir(opts.Path))
	if err != nil {
		fmt.Fprintln(w, "no log files yet")
		return nil
	}
	fmt.Fprintln(w, "files:")
	found := false
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || entry.IsDir() || !logging.Owns(opts.Path, entry.Name()) {
			continue
		}
		found = true
		fmt.Fprintf(w, "  %-40s %8d bytes  %s\n", entry.Name(), info.Size(),
			info.ModTime().Format("2006-01-02 15:04:05"))
	}
	if !found {
		fmt.Fprintln(w, "  (none yet)")
	}
	return nil
}

// logOptions falls back to the built-in defaults on a config that will not
// parse: a broken config must not also be what stops somebody finding their
// log.
func logOptions() (logging.Options, error) {
	dir, err := config.Dir()
	if err != nil {
		return logging.Options{}, err
	}
	var settings logging.Settings
	if cfg, err := config.Load(); err == nil {
		settings = logSettings(cfg)
	}
	return logging.Resolve(dir, settings)
}

func logSettings(cfg config.Config) logging.Settings {
	return logging.Settings{
		Level:      cfg.Log.Level,
		File:       cfg.Log.File,
		MaxSizeMB:  cfg.Log.MaxSizeMB,
		MaxBackups: cfg.Log.MaxBackups,
		MaxTotalMB: cfg.Log.MaxTotalMB,
		NoCompress: cfg.Log.NoCompress,
	}
}

// mcpSteering reads the mcp verb's flags: the CLI whose standing
// instructions the server carries, which a generated config names, and the
// profile of tools it serves (all when omitted). A style the server has no
// steering for is refused, so a typo fails the server's start where the
// operator sees it rather than serving without the steering.
func mcpSteering(args []string) (string, mcpserver.Profile, error) {
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	steering := flags.String(strings.TrimPrefix(mcpreg.SteeringFlag, "--"), "", "")
	profileFlag := flags.String(strings.TrimPrefix(mcpserver.ProfileFlag, "--"), "", "")
	if err := flags.Parse(args); err != nil {
		return "", "", fmt.Errorf("mcp: %w", err)
	}
	profile, err := mcpserver.ParseProfile(*profileFlag)
	if err != nil {
		return "", "", fmt.Errorf("mcp: %w", err)
	}
	if *steering == "" {
		return "", profile, nil
	}
	if !mcpreg.KnownSteering(*steering) {
		return "", "", fmt.Errorf("mcp: %s %q is not a CLI this build steers", mcpreg.SteeringFlag, *steering)
	}
	return *steering, profile, nil
}

// AllowBreakingMigrationFlag, as the board's only argument, starts it even
// though a pending state.db migration older builds cannot work beside would
// break processes from those builds that are still running.
const AllowBreakingMigrationFlag = "--allow-breaking-migration"

// subcommands is every verb other than the board itself. "mcp" is the one
// extensions reach today: it is handed the build's set and registers the
// tools of whichever ones the operator's config switches on.
func subcommands(ctx context.Context, version string, extensions []extension.Extension, activeWork extension.ActiveWorkSource) map[string]func(args []string) error {
	table := map[string]func(args []string) error{
		"mcp": withConfigDir(func(args []string, sessionID, configDir string) error {
			// A session's server lives as long as its conversation; a
			// board about to apply a breaking migration must see it.
			store.TrackThisProcess()
			steering, profile, err := mcpSteering(args)
			if err != nil {
				return err
			}
			// A launched session's server lives as long as its
			// conversation, so the process its CLI starts is a relay that
			// runs this same verb again as its worker (marked by
			// WorkerEnv) and moves it to each newly installed binary; see
			// package mcprelay.
			role := "MCP server"
			if os.Getenv(mcprelay.WorkerEnv) != "" {
				role = "MCP worker"
			}
			watch := watchSideExit(role, sessionID)
			if sessionID != "" && os.Getenv(mcprelay.WorkerEnv) == "" {
				bin := os.Args[0]
				if !filepath.IsAbs(bin) {
					bin = launch.Executable()
				}
				err = mcprelay.ServeLaunched(os.Stdin, os.Stdout, bin, version, sessionID, args)
			} else {
				err = mcpserver.Run(ctx, configDir, sessionID, version, extensions, steering, profile)
			}
			watch.stop()
			if err == nil {
				watch.stdinClosed()
			}
			return err
		}),
	}
	table[mcpreg.OpencodeAttachVerb] = withConfigDir(func(args []string, _, configDir string) error {
		return runOpencodeAttach(ctx, args, configDir)
	})
	for _, verb := range []string{launch.PreludeVerb, launch.AutoModeTokenVerb} {
		table[verb] = withConfigDir(func(args []string, _, configDir string) error {
			return runPiPrelude(verb, args, configDir)
		})
	}
	table[opencodeServeVerb] = func(args []string) error {
		return runOpencodeServe(ctx, args)
	}
	table[opencodeStandbyVerb] = func(args []string) error {
		return runOpencodeStandbyServe(ctx, args)
	}
	table["hook"] = withConfigDir(func(args []string, sessionID, configDir string) error {
		return cli.RunHookContext(ctx, os.Stdin, os.Stdout, args, sessionID, configDir)
	})
	// host is the worker entry point for another board over SSH.
	table["host"] = func(args []string) error {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		return runHost(args, dir)
	}
	// channel is how a gate channel consumer outside the board answers held
	// questions. It is machine-facing, like hook.
	table["channel"] = withConfigDir(func(args []string, sessionID, configDir string) error {
		return cli.RunChannel(os.Stdin, os.Stdout, args, sessionID, configDir)
	})
	// mcp-serve is the one MCP server every launched claude session of the
	// config dir shares, which a launch starts when none answers. It acts
	// as no session of its own: each request names and proves its caller.
	table[mcpshared.Verb] = func([]string) error {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		store.TrackThisProcess()
		defer watchSideExit("shared MCP server", "").stop()
		return mcpserver.ServeShared(ctx, dir, version, extensions, activeWork)
	}
	table["mcp-relay"] = func(args []string) error {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		bin := os.Args[0]
		if !filepath.IsAbs(bin) {
			bin = launch.Executable()
		}
		return mcprelay.Serve(os.Stdin, os.Stdout, dir, bin, version)
	}
	// dump asks the running board for its input journal and goroutine
	// stacks: the thing to run before restarting a board that stopped
	// answering keys. See dump.go.
	table["dump"] = withConfigDir(func(_ []string, _, configDir string) error {
		opts, err := logOptions()
		if err != nil {
			return err
		}
		return runDump(os.Stdout, configDir, filepath.Dir(opts.Path))
	})
	table["pi-proposals"] = withConfigDir(func(args []string, _, configDir string) error {
		return runPiProposals(os.Stdout, args, configDir)
	})
	table["claude-hooks"] = withConfigDir(func(args []string, _, configDir string) error {
		return runClaudeHooks(os.Stdout, args, configDir)
	})
	table["codex-hooks"] = withConfigDir(func(args []string, _, configDir string) error {
		return runCodexHooks(os.Stdout, args, configDir)
	})
	// merge-gate-check is the merge-gate mod's way back into the Go gate. It
	// stays out of the cli sections like hook does: it is machine-facing, not
	// something an operator runs by hand.
	table["merge-gate-check"] = withConfigDir(func(args []string, _, configDir string) error {
		return cli.RunMergeGateCheck(os.Stdout, args, configDir)
	})
	for name, command := range cli.Commands() {
		if name != "spawn" && name != "migrate" && name != "revive" && name != "unpark" {
			table[name] = withConfigDir(command)
			continue
		}
		table[name] = withConfigDir(func(args []string, sessionID, configDir string) error {
			tracer, err := tracing.Start(os.Getenv(tracing.Env))
			if err != nil {
				return err
			}
			defer tracer.Close()
			return command(args, sessionID, configDir)
		})
	}
	return table
}

func withConfigDir(command func(args []string, sessionID, configDir string) error) func([]string) error {
	return func(args []string) error {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		return command(args, callerID(dir), dir)
	}
}

// callerID is the board row a subcommand speaks as: the one a launch put in
// the environment, or, for an agent the board adopted rather than launched,
// the one its pane's adoption marker names, or failing that the board row
// that owns the pane. Without it an adopted agent could not send, read or
// answer as itself from its shell.
//
// A command codex's shell tool runs comes first, by its thread. Codex runs
// those commands from its shared daemon, whose environment -- a launch's
// session id included -- is that of whichever pane started the daemon, so
// for a codex thread the board holds the thread is the only honest answer.
func callerID(configDir string) string {
	if thread := os.Getenv(codexThreadEnv); thread != "" {
		if id, _, ok := hooks.NewManager(configDir).CodexThreadRow(thread); ok {
			return id
		}
	}
	if id := envname.Get(hooks.EnvSessionID); id != "" {
		return id
	}
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return ""
	}
	tmuxEnv := os.Getenv("TMUX")
	if id, ok := hooks.NewManager(configDir).AdoptedCaller(tmuxEnv, pane, func() []int {
		return adopt.Ancestors(int32(os.Getpid()))
	}); ok {
		return id
	}
	socket := tmuxSocketName(tmuxEnv)
	if socket == "" {
		return ""
	}
	// A row names its server by -L name alone, which another socket directory
	// can reuse, and a server restarted at the same path numbers its panes from
	// %0 again; so a row only speaks for this pane once the server that name
	// reaches is the caller's, and only if it was adopted after that started.
	started, ok := paneServerStarted(socket, tmuxEnv, pane)
	if !ok {
		return ""
	}
	st, err := store.OpenReadOnly(filepath.Join(configDir, "state.db"))
	if err != nil {
		return ""
	}
	defer st.Close()
	id, ok, err := st.SessionAtPane(socket, pane, started)
	if err != nil || !ok {
		return ""
	}
	return id
}

// codexThreadEnv is the variable codex sets, to the calling thread's id, on
// every command its shell tool runs.
const codexThreadEnv = "CODEX_THREAD_ID"

// tmuxSocketName is the short server name tmux spells in $TMUX, the same
// spelling an adopted row stores. $TMUX is read from the right, since the
// socket path is the one field free to contain a comma.
func tmuxSocketName(tmuxEnv string) string {
	path := tmuxEnv
	for range 2 {
		i := strings.LastIndex(path, ",")
		if i < 0 {
			return ""
		}
		path = path[:i]
	}
	if path == "" {
		return ""
	}
	return filepath.Base(path)
}

// paneServerStarted asks the server -L socket reaches when it started, and
// holds that answer back unless it is the server $TMUX names.
var paneServerStarted = func(socket, tmuxEnv, pane string) (time.Time, bool) {
	driver, err := tmux.NewWithSocket(socket)
	if err != nil {
		return time.Time{}, false
	}
	return driver.PaneServerStarted(tmuxEnv, pane)
}

// extensionCommand is one command an extension adds, with the ID of the
// extension that owns it.
type extensionCommand struct {
	owner   string
	ext     extension.Extension
	command extension.Command
}

var commandName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// reservedWords are answered before the command table is read, so no
// command may take them.
var reservedWords = []string{"help", "logs"}

// extensionCommands collects every CLIProvider's commands, in registration
// order, and refuses a name that is malformed or already answered by core,
// which is taken, or by an earlier extension.
func extensionCommands(extensions []extension.Extension, core map[string]func([]string) error) ([]extensionCommand, error) {
	owners := map[string]string{}
	for name := range core {
		owners[name] = "the core"
	}
	for _, word := range reservedWords {
		owners[word] = "the core"
	}
	var out []extensionCommand
	var errs []error
	for _, ext := range extensions {
		provider, ok := ext.(extension.CLIProvider)
		if !ok {
			continue
		}
		id := ext.Descriptor().ID
		for _, command := range provider.Commands() {
			switch owner, taken := owners[command.Name]; {
			case !commandName.MatchString(command.Name):
				errs = append(errs, fmt.Errorf("extension %q: command name %q must be lower case, start with a letter, and hold only letters, digits and '-'", id, command.Name))
			case command.Run == nil:
				errs = append(errs, fmt.Errorf("extension %q: command %q has no Run", id, command.Name))
			case taken:
				errs = append(errs, fmt.Errorf("extension %q: command %q is already a command of %s", id, command.Name, owner))
			default:
				owners[command.Name] = "extension " + strconv.Quote(id)
				out = append(out, extensionCommand{owner: id, ext: ext, command: command})
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// runExtensionCommand configures the build's extensions from the operator's
// config, so a section the owner refuses stops the command, and runs it as
// the session whose shell it was typed in, or as the operator from a shell
// that is no session's.
func runExtensionCommand(ctx context.Context, registry *extension.Registry, entry extensionCommand) func([]string) error {
	return func(args []string) error {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		registry.Configure(dir, cfg.Extensions)
		if err := registry.Disabled(entry.owner); err != nil {
			return err
		}
		if toggle, ok := entry.ext.(extension.Enabler); ok && !toggle.Enabled() {
			return fmt.Errorf("%s is a command of extension %q, which the config switches off", entry.command.Name, entry.owner)
		}
		cmds := sessioncmd.NewSessions(dir, sessioncmd.CLIVocabulary())
		base := extensionhost.NewOperator(dir, cmds)
		if sessionID := callerID(dir); sessionID != "" {
			base = extensionhost.New(dir, sessionID, cmds)
		}
		host := base.ForExtension(entry.owner)
		if err := entry.command.Run(ctx, args, host); !errors.Is(err, flag.ErrHelp) {
			return err
		}
		return nil
	}
}
