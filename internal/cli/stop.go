package cli

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/usestring/gate-inbox/extension/cmdline"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tmux"
)

func runStop(out io.Writer, sessions sessionCommands, args []string, sessionID string) error {
	set := cmdline.NewFlagSet(usageStop)
	ifManaged := set.Bool("if-managed", false, "report unmanaged callers without stopping them")
	dryRun := set.Bool("dry-run", false, "verify the calling session without ending it")
	archive := set.Bool("archive", false, "also file the ended session out of the active list")
	asJSON := cmdline.JSONFlag(set)
	if _, err := parseCommand(out, set, args, 0, 0); err != nil {
		return err
	}
	result, err := sessions.Stop(sessionID, sessioncmd.StopOptions{DryRun: *dryRun, Archive: *archive})
	if errors.Is(err, sessioncmd.ErrUnmanagedCaller) && *ifManaged {
		return cmdline.Emit(out, *asJSON, sessioncmd.StopResult{DryRun: *dryRun}, "caller is unmanaged")
	}
	if err != nil {
		return err
	}
	verb := "stop"
	if *archive {
		verb = "stop and archive"
	}
	return emitStop(out, *asJSON, result, verb)
}

func emitStop(out io.Writer, asJSON bool, result sessioncmd.StopResult, verb string) error {
	message := "queued " + verb + " for " + sessioncmd.FormatSession(result.Target)
	if result.Hibernate {
		message = "queued hibernation after this turn for " + sessioncmd.FormatSession(result.Target)
	}
	if result.DryRun {
		message = "would " + verb + " " + sessioncmd.FormatSession(result.Target)
	}
	if result.CallerProof != "" {
		message = "Gate Inbox stop proof: " + result.CallerProof + "\nRelay this exact proof line in this conversation; the pinned worker will verify it before acting."
	}
	return cmdline.Emit(out, asJSON, result, message)
}

func finishStop(args []string, sessionID, configDir string) error {
	set := cmdline.NewFlagSet("_finish-stop [--archive | --hibernate] <launch-time> <pane-id> <process-pin>")
	archive := set.Bool("archive", false, "file the ended session out of the active list")
	hibernate := set.Bool("hibernate", false, "hibernate the caller after its turn")
	proof := set.String("caller-proof", "", "verify this proof in the calling conversation's pane")
	thread := set.String("caller-thread", "", "pin the conversation requesting caller verification")
	dryRun := set.Bool("dry-run", false, "verify without stopping the session")
	operands, err := parseCommand(os.Stdout, set, args, 3, 3)
	if err != nil {
		return err
	}
	if *archive && *hibernate {
		return errors.New("--archive cannot be combined with --hibernate")
	}
	if *proof == "" && (*dryRun || (*thread != "" && !*hibernate)) {
		return errors.New("stop verification flags require a caller proof")
	}
	if *hibernate && *thread == "" {
		return errors.New("hibernation requires a pinned conversation")
	}
	// This runs as a run-shell -b job, which tmux SIGTERMs when ending the
	// last session empties the server and leaves its output pipe closed.
	signal.Ignore(syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	// The stop's kill leaves its SIGKILL pass running; the worker must
	// outlive it or a process that ignores SIGTERM survives the stop.
	defer tmux.AwaitReaps()
	sessions := sessioncmd.NewSessions(configDir, sessioncmd.CLIVocabulary())
	opts := sessioncmd.StopOptions{DryRun: *dryRun, Archive: *archive, Hibernate: *hibernate}
	if *proof != "" {
		_, err := sessions.FinishStopWithProof(sessionID, operands[0], operands[1], operands[2], *thread, *proof, opts)
		return err
	}
	_, err = sessions.FinishStop(sessionID, operands[0], operands[1], operands[2], *thread, opts)
	return err
}
