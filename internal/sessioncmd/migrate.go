// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/handover"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/migrate"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tracing"
)

type MigrateOptions struct {
	// Tool is the agent CLI the conversation moves to.
	Tool string
	// Name names the new session; empty takes "<source name>-<tool>", which
	// keeps the source's name source (see migrate.NewSession).
	Name string
	// SkipPermissions and ChildrenSkipPermissions replace the source's
	// settings on the moved session; nil keeps them. An agent may turn either
	// off, but on only where it already is or where the caller spawned the
	// source and the operator lets its children skip permissions: the same
	// line create_session draws, so a move is no way around it.
	SkipPermissions         *bool
	ChildrenSkipPermissions *bool
	// accountOverride is the account a switch_account relaunch has already
	// chosen. An ordinary migration has none and takes none from its
	// caller: the build's account chooser picks (see accounts.Route).
	accountOverride *string
}

// Migrate starts the source session's conversation over on another agent
// CLI: a new session on that tool, in the source's group and directory,
// whose first prompt points at the source's transcript and says to read it
// and carry on. The source is left as it is -- still running if it was --
// so the operator decides when it goes. An account switch is the exception:
// the conversation is moving off the old account, so once the new session
// is up it takes over the source's children and their queued reports, and
// the source is ended and archived; a switch that fails first leaves the
// source as it was. An adopted source, a pane the manager did not start,
// and a source migrating itself are left running with their children even
// then, for whoever is at them to end.
func (s *Sessions) Migrate(sessionID, targetID string, opts MigrateOptions) (moved Session, err error) {
	// A migration reads the source CLI's whole transcript off disk, rewrites
	// it for the destination, and launches that CLI on it, which makes this
	// the longest thing an agent can ask for and wait on.
	op := start("sessioncmd.migrate", sessionAttr(targetID))
	defer func() {
		op.done(&err,
			tracing.Attr{Key: "tool", Value: opts.Tool},
			tracing.Attr{Key: "created", Value: moved.ID})
	}()
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return Session{}, err
	}
	source, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if err := mayRaiseSkipPermissions(caller, source, opts); err != nil {
		return Session{}, err
	}
	return s.migrate(runtime, sessionID, source, opts)
}

// BoardMigrateAccount moves targetID's conversation to a new session on
// account, for a board extension: what switch_account does for a context
// too large to resume on another account. The new session runs the same
// CLI and model and reads the source's transcript; once its pane is up it
// takes the source's children, their queued reports, its priority, spawner
// and PRs (store.CompleteMigration), and the source is ended and archived.
// A launch that fails leaves the source as it was. An adopted source, a pane
// the manager did not start, is refused: nobody could end it. Moving to
// the account the session is already on is refused too.
func (s *Sessions) BoardMigrateAccount(targetID, account string) (moved Session, err error) {
	op := start("sessioncmd.board.migrate_account", sessionAttr(targetID))
	defer func() { op.done(&err, tracing.Attr{Key: "created", Value: moved.ID}) }()
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	source, err := runtime.agent(targetID)
	if err != nil {
		return Session{}, err
	}
	if source.TmuxPaneID != "" {
		return Session{}, fmt.Errorf("%s runs in a pane the manager did not start; it cannot be moved to another account for you", source.Name)
	}
	tool, known := runtime.cfg.Tools[source.Tool]
	if !known {
		return Session{}, fmt.Errorf("tool %s is no longer configured", source.Tool)
	}
	account, err = launch.AccountForSwitch(tool, false, account)
	if err != nil {
		return Session{}, err
	}
	if accounts.AlreadyOn(source, account) {
		return Session{}, fmt.Errorf("%s already runs on that account", source.Name)
	}
	return s.migrate(runtime, "", source, MigrateOptions{Tool: source.Tool, accountOverride: &account})
}

// migrate is Migrate past its caller's checks; sessionID is the calling
// session, empty for the board.
func (s *Sessions) migrate(runtime *runtime, sessionID string, source store.Session, opts MigrateOptions) (Session, error) {
	verb := "migrate"
	if opts.accountOverride != nil {
		verb = "switch"
	}
	if err := RefuseReplaced(source, verb); err != nil {
		return Session{}, err
	}
	// Whether the source is still running goes into the brief and the
	// migration hook, and an adopted source only answers once reached.
	if err := runtime.reach(source); err != nil {
		return Session{}, err
	}
	toolName := strings.TrimSpace(opts.Tool)
	if toolName == "" {
		return Session{}, fmt.Errorf("tool is empty; name the agent CLI to move %s to, one of %s", source.ID, strings.Join(agentToolNames(runtime), ", "))
	}
	tool, known := runtime.cfg.Tools[toolName]
	if !known {
		return Session{}, fmt.Errorf("tool %q is not configured; configured tools are %s", toolName, strings.Join(agentToolNames(runtime), ", "))
	}
	if tool.Shell {
		return Session{}, fmt.Errorf("tool %q opens a shell, not an agent; a conversation cannot move there", toolName)
	}
	sourceTool, known := runtime.cfg.Tools[source.Tool]
	if !known {
		return Session{}, fmt.Errorf("tool %s is no longer configured", source.Tool)
	}
	if _, err := resolveTerminalDirectory(source.Cwd); err != nil {
		return Session{}, fmt.Errorf("working directory no longer exists: %s", source.Cwd)
	}
	transcript, err := migrate.Locate(s.roots, source.Tool, sourceTool, source)
	if err != nil {
		return Session{}, err
	}
	transcript, filterNote, err := s.filterForHandover(transcript)
	if err != nil {
		return Session{}, err
	}
	name := strings.ReplaceAll(strings.TrimSpace(opts.Name), "/", "-")
	typed := name != ""
	if !typed {
		name = source.Name + "-" + toolName
	}
	words := VocabularyFor(toolName, tool)
	retire := opts.accountOverride != nil && source.TmuxPaneID == "" && source.ID != sessionID
	prompt := migrate.Prompt(migrate.Brief{
		Source:        source,
		SourceTool:    source.Tool,
		Transcript:    transcript,
		SourceRunning: !retire && runtime.driver.Exists(source.ID) && !source.Archived,
		ReadAction:    words.Read,
		SendAction:    words.Send,
		FilterNote:    filterNote,
	})
	// A migration carries the source's model across only to the same CLI:
	// another CLI does not know it (a codex model pinned on claude routes
	// back to OpenAI through a proxy, defeating a move off a usage limit),
	// so it takes its own default. Its account is the build's account
	// chooser's, or the CLI's own login without one.
	carried := carriedModel(source, sourceTool, toolName, tool)
	id := uuid.NewString()[:8]
	// Before an account is chosen, so a refusal leaves nothing behind.
	shape, err := sessionhooks.Shape(migrate.NewSession(id, name, toolName, typed, source, launch.Plan{Model: carried}), extension.LaunchMigrate, source.ID)
	if err != nil {
		return Session{}, err
	}
	prompt = shape.Shaped(prompt)
	// A migration keeps the source's provider when the new CLI can run on
	// it, and otherwise takes the new CLI's default. An account override
	// (switch_account's migration) keeps it on the account path.
	provider, model, fallbackFrom, providerNote := "", carried, "", ""
	if opts.accountOverride != nil && source.Provider != "" {
		// Off the provider onto an account or the own login, with a model
		// that login serves, as accounts.OnAccount does for a relaunch.
		model = providers.OffModel(runtime.cfg, toolName, tool, source.Provider, carried)
	}
	if opts.accountOverride == nil {
		if provider, model, fallbackFrom, err = providers.Carried(runtime.cfg, source.Provider, toolName, tool, carried,
			extension.ProviderRequest{SessionID: id, Reason: extension.LaunchMigrate}, func(why string) { providerNote = why }); err != nil {
			return Session{}, err
		}
	}
	var account string
	if opts.accountOverride != nil {
		account = *opts.accountOverride
	} else if provider == "" {
		account, err = accounts.Route(tool, accounts.Request{SessionID: id, ToolName: toolName, Reason: extension.LaunchMigrate, From: source.ID})
	}
	if err != nil {
		return Session{}, err
	}
	tool = runtime.cfg.Naming.LaunchTool(tool)
	plan, err := launch.Assemble(toolName, tool, prompt, "", false, model, account)
	if err != nil {
		return Session{}, err
	}
	sess := migrate.NewSession(id, name, toolName, typed, source, plan)
	sess.Provider, sess.FallbackFrom = provider, fallbackFrom
	sess.SkipPermissions, sess.ChildrenSkipPermissions, err = migrate.SkipPermissions(source, toolName, tool, opts.SkipPermissions, opts.ChildrenSkipPermissions)
	if err != nil {
		return Session{}, err
	}
	base := launch.WithEffort(toolName, tool, plan.Command, sess.Effort)
	base, err = launch.WithSkipPermissions(toolName, tool, base, sess.Cwd, sess.SkipPermissions)
	if err != nil {
		return Session{}, err
	}
	sessionHooks, err := sessionhooks.Current()
	if err != nil {
		return Session{}, err
	}
	contributed, err := sessionhooks.Env(sessionHooks, sess, extension.LaunchMigrate, source.ID, nil)
	if err != nil {
		return Session{}, err
	}
	command, env, err := launch.EnvironmentWithProfile(hooks.NewManager(s.configDir), toolName, tool, base, id, plan.Model, plan.Account, sess.Provider, sess.SkipPermissions, contributed, mcpProfile(sess))
	if err != nil {
		return Session{}, err
	}
	launched := false
	if err := runtime.store.LaunchSessionBeside(sess, source.ID, func() error {
		err := runtime.createPane(sess.ID, sess.Cwd, command, env)
		launched = err == nil
		return err
	}); err != nil {
		if launched {
			_ = runtime.driver.Kill(sess.ID)
		}
		return Session{}, err
	}
	// An extension that keeps state for the source has to carry it across
	// before the migration counts as done; one that cannot undoes it, so
	// the operator is never left with a new session its extensions do not
	// know about.
	if err := sessionhooks.Migrated(sessionHooks, source, sess, runtime.driver.Exists(source.ID)); err != nil {
		_ = runtime.driver.Kill(sess.ID)
		_ = runtime.store.Delete(sess.ID)
		return Session{}, err
	}
	accounts.RecordLaunch(sess.ID, sess.Tool, sess.Account)
	_ = runtime.driver.SetLabel(sess.ID, sessionLabel(sess.Group, sess.Name))
	moved := runtime.sessionInfo(sess, true, false)
	moved.AccountNote = providerNote
	// The new session is running either way, so it is named with the error:
	// a caller that retries on an error alone would start a second one.
	if err := retireMigrated(s, runtime, source, sess, retire); err != nil {
		return moved, err
	}
	return moved, nil
}

// RefuseReplaced refuses to move source anywhere once another session has
// taken its place. It has to run before the new session is launched: the
// handover that retires the source is what would otherwise notice, and by
// then a second copy of the conversation is already running beside the
// successor. The error names the successor, which is the session the
// caller meant to move; verb is what the caller was doing ("switch" or
// "migrate"), so the suggestion reads as the command to run instead.
func RefuseReplaced(source store.Session, verb string) error {
	if source.ReplacedBy == "" {
		return nil
	}
	return fmt.Errorf("%s (%s) was already replaced by %s; %s %s instead", source.Name, source.ID, source.ReplacedBy, verb, source.ReplacedBy)
}

// retireMigrated hands the source's children to moved and files the source
// away, then ends its pane. Only once moved's pane is up: a new session that
// died on launch has taken nothing over, and the source stays as it was.
func retireMigrated(s *Sessions, runtime *runtime, source, moved store.Session, retire bool) error {
	if !retire || !runtime.driver.Exists(moved.ID) {
		return nil
	}
	if err := runtime.store.CompleteMigration(source.ID, moved.ID); err != nil {
		return fmt.Errorf("%s started, but %s's children could not be handed to it: %w", moved.Name, source.Name, err)
	}
	if err := s.endSession(runtime, source, store.EndKilled); err != nil {
		return fmt.Errorf("%s took over, but ending %s failed: %w", moved.Name, source.Name, err)
	}
	return nil
}

// filterForHandover runs the handover filter over a located transcript,
// writing the filtered copy the migration hands over.
//
// It runs on every format the manager can parse, and it is fail-closed on
// purpose: the one thing this filter exists to prevent is a replacement
// reading back a stuck agent's transcript whole, so an error is a reason to
// refuse the migration, not a reason to hand over the raw file. Formats the
// manager cannot filter (opencode's export) are handed over as they
// are, as before.
func (s *Sessions) filterForHandover(transcript migrate.Transcript) (migrate.Transcript, string, error) {
	if transcript.Kind == "" || transcript.Path == "" {
		return transcript, "", nil
	}
	dst := copyPath(transcript, transcript.Path+".handover.jsonl")
	stats, filtered, err := filterTranscript(transcript, dst, handover.DefaultOptions())
	if !filtered {
		return transcript, "", nil
	}
	if err != nil {
		return transcript, "", fmt.Errorf("handover filter failed for %s: %w; refusing the migration rather than handing over the raw transcript", transcript.Path, err)
	}
	if stats.Empty() {
		return transcript, "", nil
	}
	transcript.Path = dst
	return transcript, stats.Note(), nil
}

// copyPath is where a filtered copy of transcript goes when dst is asked for.
// A pi copy beside the session file keeps dst's name without its ".jsonl":
// pi takes the newest *.jsonl in that folder whose header names the
// directory as the conversation to continue (pi --continue, the revive
// command), and a copy carries the source's header, so a copy named *.jsonl
// there is the conversation a revive would resume. omp, pi's fork, also takes
// only *.jsonl files there for sessions.
func copyPath(transcript migrate.Transcript, dst string) string {
	if (transcript.Kind != "pi" && transcript.Kind != "omp") || !strings.HasSuffix(dst, ".jsonl") || filepath.Dir(dst) != filepath.Dir(transcript.Path) {
		return dst
	}
	return strings.TrimSuffix(dst, ".jsonl")
}

// filterTranscript writes the handover filter's copy of transcript to dst.
// filtered is false for a layout the filter cannot read, and then nothing is
// written.
func filterTranscript(transcript migrate.Transcript, dst string, opts handover.Options) (stats handover.Stats, filtered bool, err error) {
	switch transcript.Kind {
	case "claude":
		stats, err = handover.Claude(transcript.Path, dst, opts)
	case "codex":
		stats, err = handover.Codex(transcript.Path, dst, opts)
	case "pi", "omp":
		stats, err = handover.Pi(transcript.Path, dst, opts)
	default:
		return handover.Stats{}, false, nil
	}
	return stats, true, err
}

// mayRaiseSkipPermissions refuses a move that would turn a session's prompts
// off where the operator has not: an agent may keep or narrow either setting,
// and raise one only on a session it spawned while its own children are
// allowed to skip permissions.
func mayRaiseSkipPermissions(caller, source store.Session, opts MigrateOptions) error {
	allowed := caller.AllowsChildPermissionBypass() && store.SpawnerOf(source) == caller.ID
	for _, c := range []struct {
		flag    string
		asked   *bool
		current bool
	}{
		{"skip_permissions", opts.SkipPermissions, source.SkipPermissions},
		{"children_skip_permissions", opts.ChildrenSkipPermissions, source.ChildrenSkipPermissions},
	} {
		if c.asked != nil && *c.asked && !c.current && !allowed {
			return fmt.Errorf("%s true is refused: %s does not have it on, and the operator has not allowed "+
				"this session's children to skip permissions; leave it unset or false", c.flag, source.ID)
		}
	}
	return nil
}

// carriedModel is the source's model when the new session runs the same CLI
// (the same configured tool, or another tool on the same harness), and empty
// otherwise, so the new CLI launches on its own default.
func carriedModel(source store.Session, sourceTool config.Tool, toolName string, tool config.Tool) string {
	if source.Model == "" || toolName == source.Tool {
		return source.Model
	}
	from, err := providers.Harness(source.Tool, sourceTool)
	if err != nil || from == "" {
		return ""
	}
	if to, err := providers.Harness(toolName, tool); err == nil && to == from {
		return source.Model
	}
	return ""
}
