package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/boardhelper"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/opencode"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/store"
)

// runOpencodeAttach is what a launched opencode session's pane runs first
// (see mcpreg's opencode style): it attaches the TUI to the board's shared
// server, or, when the board is set to standalone or the shared server
// cannot be reached, gives it the private server it always had. Either way it
// ends by exec'ing the TUI, confined, in its own place.
//
//	gate-inbox opencode-attach [--model provider/model] [--auto] --server-config <path> -- opencode [args]
func runOpencodeAttach(ctx context.Context, args []string, configDir string) error {
	flags := flag.NewFlagSet(mcpreg.OpencodeAttachVerb, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	model := flags.String("model", "", "")
	auto := flags.Bool("auto", false, "")
	serverConfig := flags.String("server-config", "", "")
	standbyOK := flags.Bool("standby", false, "")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%s: %w", mcpreg.OpencodeAttachVerb, err)
	}
	argv := flags.Args()
	if len(argv) == 0 {
		return fmt.Errorf("%s: no opencode command after --", mcpreg.OpencodeAttachVerb)
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Set below only for a server that is this session's alone.
	if err := os.Unsetenv(envname.OpencodeRow); err != nil {
		return err
	}
	attach := opencode.Attach{
		Home:         configDir,
		Exe:          exe,
		Row:          os.Getenv(hooks.EnvSessionID),
		Model:        *model,
		Auto:         *auto,
		ServerConfig: *serverConfig,
		Dir:          dir,
		Argv:         argv,
	}
	run, extra := attach.Standalone(), map[string]string(nil)
	cfg, err := config.LoadDir(configDir)
	// A warmed standby server, when the experiment is on and one is
	// ready for this provider, replaces the cold private start below:
	// the session opens on it as on the shared server, and this verb
	// ends it when the TUI exits, as it does a private server. No
	// standby ready is the ordinary case and falls through silently.
	// The key compared is the one the board's launch wiring resolved for
	// this session and left in the pane's environment: the standby must
	// hold the same one, not an older one a rotation has revoked.
	var standby *opencode.Standby
	if *standbyOK && err == nil {
		noteStandbyDemand(configDir, cfg, attach.Model)
	}
	if *standbyOK && err == nil && attach.Model != "" && store.OpenCodeStandbyOn(configDir) {
		if provider, model, ok := strings.Cut(attach.Model, "/"); ok && provider != "" && standbyHasModel(cfg, provider, model) {
			fingerprint := standbyFingerprint(cfg, provider, os.Getenv(extension.ProviderKeyEnv))
			if sb, cerr := opencode.ClaimStandby(ctx, configDir, provider, fingerprint); cerr == nil {
				if argv2, env2, aerr := attach.OnStandby(ctx, sb.Server()); aerr == nil {
					run, extra, standby = argv2, env2, sb
				} else {
					logging.Warn("opencode standby server could not take the session; running standalone", "session", attach.Row, "err", aerr)
					sb.Stop()
				}
			}
		}
	}
	if standby == nil && err == nil && cfg.OpenCode.SharedServer() && *serverConfig != "" {
		shared, env, err := attach.Shared(ctx)
		if err == nil {
			run, extra = shared, env
		} else {
			// The session still starts, on the private server it would have
			// had before the shared one existed; the operator sees why.
			logging.Warn("opencode shared server unavailable; running standalone", "session", attach.Row, "err", err)
			fmt.Fprintf(os.Stderr, "gate-inbox: shared opencode server unavailable, starting standalone: %v\n", err)
		}
	}
	// A private server for a session on a model is started here rather than
	// by the TUI, so the TUI opens only once the server has loaded the
	// session's config and starts on its model (see opencode.Private).
	var private *opencode.Private
	if extra == nil && attach.Model != "" {
		// The pane is otherwise blank while the server loads the config.
		fmt.Fprintln(os.Stderr, "gate-inbox: starting opencode's server for this session...")
		if private, err = attach.StartPrivate(ctx); err == nil {
			run, extra = private.TUI(run)
		} else {
			// The session still starts, on the private server the TUI runs
			// itself; it may show another model for a moment first.
			logging.Warn("opencode private server not started ahead of the TUI", "session", attach.Row, "err", err)
			fmt.Fprintf(os.Stderr, "gate-inbox: opencode's own server unavailable, starting standalone: %v\n", err)
		}
	}
	// The verb itself runs unconfined, since it writes the session's binding
	// into the key directory; the TUI, and the private server a standalone
	// one runs its shells in, get the directory hidden, as every other
	// non-Claude launch does (launch.confine), keeping only what its MCP
	// server reads to tell callers apart.
	keep, err := parentseal.CallerVerification(configDir, true)
	if err != nil {
		return err
	}
	confined, err := keyconfine.Argv(parentseal.KeyDir(configDir), keep, run)
	if err != nil {
		if private != nil {
			private.Stop()
		}
		if standby != nil {
			standby.Stop()
		}
		return fmt.Errorf("%s: opencode cannot be kept out of the key directory: %w", mcpreg.OpencodeAttachVerb, err)
	}
	if private != nil {
		return runTUI(confined, extra, private)
	}
	if standby != nil {
		return runTUI(confined, extra, standby)
	}
	if extra == nil && attach.Row != "" {
		// The TUI starts this session's server itself.
		extra = map[string]string{envname.OpencodeRow: attach.Row}
	}
	return execTUI(confined, extra)
}

// noteStandbyDemand records a launch that could claim the board's standby,
// ready or not, so the warmer keeps one for the next (opencode.StandbyWanted).
// Every launch and revive of an opencode session runs this verb in its pane,
// so this is the one place that sees them all. Only a launch that could
// claim counts: it carries --standby, which a profile-restricted,
// skip-permissions or tracked launch does not, and runs on the provider
// and a model the warmer's standby serves. Warming for any other launch
// would hold a server's memory that no launch could take. It is touched
// whatever the setting, so turning the experiment on finds the window as
// launches left it. A failure costs this launch nothing.
func noteStandbyDemand(configDir string, cfg config.Config, model string) {
	provider, name, ok := strings.Cut(model, "/")
	if !ok || provider == "" || provider != standbyProvider(cfg) || !standbyHasModel(cfg, provider, name) {
		return
	}
	if err := opencode.TouchStandbyDemand(configDir); err != nil {
		logging.Warn("could not record opencode standby demand", "err", err)
	}
}

// standbyHasModel is whether a standby warmed for provider can start a
// session on model. The standby is wired with no launch model, so it
// knows only the models the profile lists; a model_prefix profile's
// unlisted model, which a launch's own wiring would add, is missing
// from it and needs a server of its own.
func standbyHasModel(cfg config.Config, provider, model string) bool {
	profile, ok := cfg.Providers[provider]
	if !ok {
		return false
	}
	return strings.TrimSpace(profile.ModelPrefix) == "" || slices.Contains(profile.Models, model)
}

// standbyFingerprint sums what a standby for provider is wired from:
// the provider's profile, the opencode tool block and the key. The
// warmer records it with the standby and a claim compares it against
// the config as it is now and the key the session was launched with,
// so a standby that outlived a profile edit or a key rotation (adopted
// across a board restart) never takes a session to the old endpoint,
// headers, model mappings or a revoked key. The key is only summed,
// never recorded.
func standbyFingerprint(cfg config.Config, provider, key string) string {
	raw, err := json.Marshal(struct {
		Provider config.Provider
		Tool     config.Tool
		Key      string
	}{cfg.Providers[provider], cfg.Tools["opencode"], key})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// runTUI runs the TUI against a private server this verb started, and stops
// the server once the TUI exits: the verb stays as the TUI's parent, since a
// server it exec'd away from would outlive the pane. The TUI's exit status is
// the pane's, as it is when the verb execs it. server is the private server
// (an *opencode.Private), stopped once the TUI has exited.
func runTUI(argv []string, extra map[string]string, server interface{ Stop() }) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	for key, value := range extra {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// A hangup or kill meant for the pane goes on to the TUI, and the server
	// is stopped once it has exited, rather than the verb dying first and
	// leaving the server behind.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		server.Stop()
		return err
	}
	go func() {
		for sig := range signals {
			_ = cmd.Process.Signal(sig)
		}
	}()
	err := cmd.Wait()
	server.Stop()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 {
		os.Exit(exit.ExitCode())
	}
	return err
}

// opencodeServeVerb is the verb runOpencodeServe answers.
const opencodeServeVerb = opencode.ServeVerb

// runOpencodeServe supervises the board's shared opencode server; see
// opencode.Supervise. EnsureServer starts it, never a person.
//
//	gate-inbox opencode-serve --home <config dir> --config <path> -- <opencode>
func runOpencodeServe(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet(opencode.ServeVerb, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	home := flags.String("home", "", "")
	config := flags.String("config", "", "")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%s: %w", opencode.ServeVerb, err)
	}
	if *home == "" || *config == "" || flags.NArg() != 1 {
		return fmt.Errorf("%s: needs --home, --config and the opencode binary", opencode.ServeVerb)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	// The server outlives every session on it by design, but not the board:
	// once none has held the home for a while it is taken down with the
	// supervisor (boardhelper).
	ctx, helper := boardhelper.Bind(ctx, *home, opencode.ServeVerb)
	defer helper.Close()
	return opencode.Supervise(ctx, *home, flags.Arg(0), *config)
}

// opencodeStandbyVerb is the verb runOpencodeStandbyServe answers.
const opencodeStandbyVerb = opencode.StandbyVerb

// runOpencodeStandbyServe supervises one warmed standby server; see
// opencode.SuperviseStandby. The board's warmer starts it, never a
// person.
//
//	gate-inbox opencode-standby-serve --home <config dir> --config <path> --provider <name> --fingerprint <sum> -- <opencode>
func runOpencodeStandbyServe(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet(opencode.StandbyVerb, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	home := flags.String("home", "", "")
	config := flags.String("config", "", "")
	provider := flags.String("provider", "", "")
	fingerprint := flags.String("fingerprint", "", "")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%s: %w", opencode.StandbyVerb, err)
	}
	if *home == "" || *config == "" || *provider == "" || flags.NArg() != 1 {
		return fmt.Errorf("%s: needs --home, --config, --provider and the opencode binary", opencode.StandbyVerb)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	ctx, helper := boardhelper.Bind(ctx, *home, opencode.StandbyHelperKind(os.Getpid()))
	defer helper.Close()
	return opencode.SuperviseStandby(ctx, *home, flags.Arg(0), *config, *provider, *fingerprint)
}

func execTUI(argv []string, extra map[string]string) error {
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	env := os.Environ()
	for key, value := range extra {
		env = append(env, key+"="+value)
	}
	err = syscall.Exec(bin, argv, env)
	return errors.Join(fmt.Errorf("exec %s", bin), err)
}
