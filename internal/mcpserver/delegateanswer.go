package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/managerbuild"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// Answering a child's dialog on today's code from a server that is weeks old.
//
// A dialog's shape belongs to the child's CLI, which upgrades under a parent
// whose MCP server does not: on 2026-12-16 a parent's server from 2026-12-05
// could not read Claude Code 2.1.348's AskUserQuestion, refused every answer
// as "a dialog this cannot read as choices", and the parent had to ask its
// user which keys to press for every Approval question -- while the
// installed manager, on the same disk, read the screen as three options. So
// a stale server runs answer_session on the installed manager, the way
// createSession runs a spawn there.
//
// Three outcomes, and only one of them retries here. The installed manager
// answered: its result is the call's. Its answer engine ran and returned an
// error (exit AnswerRefusedExitCode): that is a ruling on this dialog -- a
// relay refusal, an answer that did not land -- and reaches the caller word
// for word, since retrying would override today's rules with older ones or
// key the dialog twice. Anything else -- no installed manager, one that
// would not start, a flag it did not know -- never reached the dialog, so
// the call is answered in process as before. A delegate that ran out of time
// may have keyed the pane, so it is reported rather than retried.

// delegatedAnswerTimeout bounds the child process. An answer reads its
// result back off the child's screen, which can take a while on a loaded
// box, but far less than a launch.
const delegatedAnswerTimeout = time.Minute

// answerSession runs one answer_session call, through the installed manager
// when this server is stale and in process otherwise. inProcess is the
// handler's own path, so the decision is the only thing this owns.
func answerSession(configDir, callerID string, args answerSessionArgs,
	inProcess func() (sessioncmd.AnsweredQuestion, error)) (sessioncmd.AnsweredQuestion, error) {
	if _, stale := managerbuild.StaleSince(configDir, time.Now()); !stale {
		return inProcess()
	}
	installed := launch.Installed()
	if installed == "" {
		return inProcess()
	}
	answered, ran, err := delegateAnswer(installed, callerID, answerArgs(args))
	if !ran {
		logging.Info("answer not delegated to the installed manager; answering here instead",
			"caller", callerID, "session", args.SessionID, "manager", installed, logging.Err(err))
		return inProcess()
	}
	return answered, err
}

// answerArgs writes an answer_session call as the CLI's arguments. The
// session id and a free answer follow "--": the CLI reads flags wherever they
// sit, and both are the agent's to type, so an answer such as "--relay" stays
// an answer. Ticks travel as a one-entry answers list, which is what the
// handler makes of them too.
func answerArgs(args answerSessionArgs) []string {
	cli := []string{"answer", "--json"}
	if args.Relay {
		cli = append(cli, "--relay")
	}
	answers := args.Answers
	if len(args.Ticks) > 0 {
		answers = []sessioncmd.QuestionAnswer{{Ticks: args.Ticks}}
	}
	switch {
	case len(answers) > 0:
		// Strings only, so this cannot fail.
		encoded, _ := json.Marshal(answers)
		cli = append(cli, "--answers-json", string(encoded))
		if args.Submit != nil && !*args.Submit {
			cli = append(cli, "--submit=false")
		}
		return append(cli, "--", args.SessionID)
	case len(args.Keys) > 0:
		encoded, _ := json.Marshal(args.Keys)
		return append(cli, "--keys-json", string(encoded), "--", args.SessionID)
	}
	return append(cli, "--", args.SessionID, args.Answer)
}

// delegateAnswer runs args on manager as callerID. ran reports whether the
// answer engine was reached: false means nothing was keyed and the call may
// be answered elsewhere.
func delegateAnswer(manager, callerID string, args []string) (answered sessioncmd.AnsweredQuestion, ran bool, err error) {
	if tracing.Enabled() {
		started := time.Now()
		defer func() {
			tracing.Record("mcp.delegated_answer", started, time.Now(), err,
				tracing.Attr{Key: "session", Value: callerID},
				tracing.Attr{Key: "ran", Value: ran})
		}()
	}
	cmd := exec.Command(manager, args...)
	// As the caller: the CLI reads who is answering from the environment,
	// and the relay guard checks that session's own transcript.
	cmd.Env = withSessionID(cmd.Environ(), callerID)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return sessioncmd.AnsweredQuestion{}, false, err
	}
	if err := waitBounded(cmd, delegatedAnswerTimeout); err != nil {
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.ExitCode() == sessioncmd.AnswerRefusedExitCode:
			return sessioncmd.AnsweredQuestion{}, true, errors.New(cliError(stderr.String()))
		case errors.As(err, &exit):
			return sessioncmd.AnsweredQuestion{}, false, fmt.Errorf("%w: %s", err, firstLine(stderr.String()))
		}
		// Out of time: the keys may be in, so this is not retried.
		return sessioncmd.AnsweredQuestion{}, true, fmt.Errorf("answering through the installed manager: %w; "+
			"read_session shows whether the child took it", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &answered); err != nil || answered.SessionID == "" {
		// The manager exited cleanly, so it answered; only its report is lost.
		return sessioncmd.AnsweredQuestion{}, true, fmt.Errorf("the installed manager answered but its result "+
			"could not be read (%v); read_session shows what the child took", err)
	}
	return answered, true, nil
}

// cliError is the error the CLI printed, without the program name main puts
// in front of it, and whole: a relay refusal carries the question to ask on
// the lines after its first.
func cliError(stderr string) string {
	text := strings.TrimSpace(stderr)
	text, _ = strings.CutPrefix(text, "gate-inbox: ")
	return text
}
