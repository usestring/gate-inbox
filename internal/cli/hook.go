package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/agentnudge"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/mcpserver"
	"github.com/usestring/gate-inbox/internal/piext"
	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tokentelemetry"
)

// RunHook is the "hook" subcommand Claude Code's hooks call. It is plumbing,
// not a command an agent runs, so it is left out of the help. It always
// exits 0: a hook that fails must not stand in the child's way.
func RunHook(in io.Reader, out io.Writer, args []string, sessionID, configDir string) error {
	return RunHookContext(context.Background(), in, out, args, sessionID, configDir)
}

func RunHookContext(ctx context.Context, in io.Reader, out io.Writer, args []string, sessionID, configDir string) error {
	counted := tokentelemetry.CountHook(out, configDir, hookReceiver(args, sessionID), args)
	defer counted.Done()
	return runHook(ctx, in, counted, args, sessionID, configDir)
}

// hookReceiver is the session a hook's output reaches. A codex hook's
// environment belongs to whichever pane started codex's daemon, so its
// session id says nothing.
func hookReceiver(args []string, sessionID string) string {
	if len(args) > 0 && args[0] == "codex" {
		return ""
	}
	return sessionID
}

func runHook(ctx context.Context, in io.Reader, out io.Writer, args []string, sessionID, configDir string) error {
	if len(args) == 2 && args[0] == "codex" {
		// A codex hook runs in codex's shared daemon, whose environment --
		// a session id included -- is whichever pane started it. Only the
		// payload's thread says which session this is.
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		manager := hooks.NewManager(configDir)
		if args[1] == "PermissionRequest" {
			if output := routineSendApproval(configDir, manager, payload); output != "" {
				fmt.Fprintln(out, output)
			}
			return nil
		}
		output := manager.DispatchCodex(args[1], payload, adopt.Capture, codexSteering)
		if args[1] == "Stop" {
			var event hooks.CodexPayload
			if json.Unmarshal(payload, &event) == nil {
				if id, adopted, ok := manager.CodexThreadRow(event.Thread); ok && !adopted {
					sessioncmd.CodexTurnHook(configDir, id, event.Thread, event.TranscriptPath)
				}
			}
		}
		if args[1] == "UserPromptSubmit" {
			var event hooks.CodexPayload
			if json.Unmarshal(payload, &event) == nil {
				if id, adopted, ok := manager.CodexThreadRow(event.Thread); ok && !adopted {
					gate, held := sessioncmd.TurnGateHook(configDir, id, payload, time.Now())
					if held {
						// DispatchCodex wrote the prompt's working line
						// above, in this process, so this one is the newest.
						_ = hooks.AppendHeldPrompt(manager.StatusFile(id))
					}
					output = hooks.MergeHookOutputs(output, sessioncmd.RequestLaunchOverlap(ctx, configDir, id, event, search.ToolCodex), gate,
						sessioncmd.LinkNameHook(configDir, id, event.Prompt))
				}
			}
		}
		if output != "" {
			fmt.Fprintln(out, output)
		}
		return nil
	}
	if len(args) == 2 && args[0] == "pi" {
		statusFile := os.Getenv(envname.StatusFile)
		switch args[1] {
		case "sandbox":
			// The extension asks once per session what its bash tool may
			// touch; the answer is a piext.Plan.
			fmt.Fprintln(out, piext.SandboxHook(in, configDir, convo.ClaudeHome()))
			return nil
		case "PreToolUse":
			// The extension waits on this answer before pi runs a tool call.
			fmt.Fprintln(out, pigate.Hook(in, configDir, sessionID, statusFile, time.Now()))
			return nil
		case "permission-pending":
			pigate.PermissionPending(in, statusFile)
			return nil
		case "permission-resolved":
			pigate.PermissionResolved(in, configDir, sessionID, statusFile, time.Now())
			return nil
		case "grant-session":
			pigate.GrantSession(in, statusFile)
			return nil
		}
	}
	if len(args) == 2 && args[0] == "pi" {
		// The board's pi extension (package piext) reports pi's lifecycle
		// here; its status lines land in the file the launch set. It
		// also asks the board for what a claude launch is handed.
		if piBoardHook(args[1], in, out, sessionID, configDir) {
			return nil
		}
		if output := hooks.DispatchPi(args[1], in, os.Getenv(envname.StatusFile)); output != "" {
			fmt.Fprintln(out, output)
		}
		return nil
	}
	if len(args) == 2 && args[0] == "global" {
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil || sessionID == "" {
			return nil
		}
		m := hooks.NewManager(configDir)
		_ = m.RecordConversation(sessionID, payload)
		output := m.DispatchGlobal(args[1], payload)
		// An adopted claude's first prompt also carries the board's standing
		// instructions, which reached a launched one at startup.
		agentPID, _ := strconv.Atoi(os.Getenv(envname.AgentPID))
		output = hooks.MergeHookOutputs(output, m.AdoptedSteering(args[1], sessionID, agentPID, mcpserver.AdoptedInstructions))
		// Its grants ride these hooks too, since it never loaded the
		// settings file a launch carries them in. A refusal already made,
		// of the sealing keys, stands.
		switch args[1] {
		case "PreToolUse":
			if !hooks.OutputSays(output, "permissionDecision") {
				output = hooks.MergeHookOutputs(output, sessioncmd.AdoptedGrantDecision(configDir, sessionID, payload, time.Now()))
			}
		case "PostToolUse":
			if !hooks.OutputSays(output, "classifierContext") {
				output = hooks.MergeHookOutputs(output, sessioncmd.AdoptedSoftNote(configDir, sessionID, agentPID, payload, time.Now()))
			}
		}
		if output != "" {
			fmt.Fprintln(out, output)
		}
		return nil
	}
	if len(args) != 1 {
		return nil
	}
	switch args[0] {
	case "session-start":
		// The ledger lists the child dialogs this conversation was shown in
		// full. A start, resume, clear or compaction may have dropped them
		// from context, so each is shown in full once more.
		if ledger := statusSibling(sessioncmd.ChildNudgeSuffix); ledger != "" {
			_ = os.Remove(ledger)
		}
		// Claude Code can go on with a launched session's conversation under
		// a new id, in another process that inherits the launch's hooks, and
		// this payload is the first place that id shows. The poller decides
		// whether the row follows (applyPendingConversation).
		if payload, err := io.ReadAll(io.LimitReader(in, 1<<20)); err == nil {
			_ = hooks.NewManager(configDir).RecordConversation(sessionID, payload)
		}
		if note := sessioncmd.SessionStartHook(configDir, sessionID); note != "" {
			fmt.Fprintln(out, note)
		}
	case "effort-picked":
		// The plugin's effort mod, after the session moved to another level.
		if payload, err := io.ReadAll(io.LimitReader(in, 1<<16)); err == nil {
			sessioncmd.EffortPickedHook(configDir, sessionID, payload)
		}
	case "model-picked":
		// The plugin's model mod, or the opencode plugin, after the session
		// switched model.
		if payload, err := io.ReadAll(io.LimitReader(in, 1<<16)); err == nil {
			sessioncmd.ModelPickedHook(configDir, sessionID, payload)
		}
	case "ask-answered":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		if note := sessioncmd.AskAnsweredHook(configDir, sessionID, payload); note != "" {
			fmt.Fprintln(out, note)
		}
	case "ask-pending":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		sessioncmd.AskPendingHook(configDir, sessionID, payload)
		if decision := sessioncmd.AskHoldHook(configDir, sessionID, payload); decision != "" {
			fmt.Fprintln(out, decision)
		}
	case "prompt-submit":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		note, attested := sessioncmd.PromptSubmitHook(configDir, sessionID, payload, time.Now())
		var event hooks.CodexPayload
		if json.Unmarshal(payload, &event) == nil {
			note = hooks.MergeHookOutputs(note, sessioncmd.RequestLaunchOverlap(ctx, configDir, sessionID, event, search.ToolClaude))
		}
		gate, held := sessioncmd.TurnGateHook(configDir, sessionID, payload, time.Now())
		if held {
			// After the working line the hook's own command wrote, so the
			// row rests at its prompt rather than waiting on a Stop that a
			// blocked prompt never fires.
			_ = hooks.AppendHeldPrompt(os.Getenv(envname.StatusFile))
		}
		note = hooks.MergeHookOutputs(note, gate)
		if attested {
			if flag := attestFlag(); flag != "" {
				_ = os.WriteFile(flag, nil, 0o600)
			}
		}
		if note != "" {
			fmt.Fprintln(out, note)
		}
	case "child-dialogs":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		if note := sessioncmd.ChildNudgeHook(configDir, convo.ClaudeHome(), sessionID, statusSibling(sessioncmd.ChildNudgeSuffix),
			sessioncmd.ChildSegmentDir(), payload, time.Now()); note != "" {
			fmt.Fprintln(out, note)
		}
	case "sandbox-stale":
		flag := statusSibling(hooks.SandboxStaleSuffix)
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if flag == "" || err != nil {
			return nil
		}
		if note := sessioncmd.SandboxStaleHook(configDir, sessionID, flag, payload, time.Now()); note != "" {
			fmt.Fprintln(out, note)
		}
	case "agent-nudge":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil || os.Getenv(envname.StatusFile) == "" {
			return nil
		}
		home, _ := os.UserHomeDir()
		paths := agentnudge.Paths{Dir: agentnudge.StateDir(configDir), SessionID: sessionID, Home: home}
		if _, note := agentnudge.Hook(payload, paths, time.Now()); note != "" {
			fmt.Fprintln(out, note)
		}
	case "attest-note":
		payload, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return nil
		}
		note, done := sessioncmd.AttestNoteHook(configDir, sessionID, payload, time.Now())
		if done {
			if flag := attestFlag(); flag != "" {
				_ = os.Remove(flag)
			}
		}
		if note != "" {
			fmt.Fprintln(out, note)
		}
	}
	return nil
}

func attestFlag() string { return statusSibling(hooks.AttestPendingSuffix) }

func statusSibling(suffix string) string {
	status := os.Getenv(envname.StatusFile)
	if status == "" {
		return ""
	}
	return status + suffix
}

// codexSteering is what an adopted codex hears once: it has no Gate Inbox
// MCP server, so the board's steering is written for the gate-inbox command.
func codexSteering() string { return mcpreg.AdoptedCLISteering("codex") }
