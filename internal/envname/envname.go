// Package envname owns the names of the environment variables Gate Inbox
// sets for the sessions it launches and reads for its own settings.
package envname

import (
	"os"
	"strings"
)

const (
	// SessionID identifies the managed session a process runs in.
	SessionID = "GATE_INBOX_SESSION_ID"
	// Executable is the manager binary a session runs its subcommands with.
	Executable = "GATE_INBOX_BIN"
	// StatusFile is where a managed Claude Code session's hooks write state.
	StatusFile = "GATE_INBOX_STATUS_FILE"
	// ExitFile is where a managed pane's launch script records how its
	// agent exited.
	ExitFile = "GATE_INBOX_EXIT_FILE"
	// AgentPID is the pid of the adopted claude a global hook runs for, which
	// the hook's prelude has already matched against the pane's marker.
	AgentPID = "GATE_INBOX_AGENT_PID"
	// Editor overrides the editor Settings opens the snippets file in.
	Editor = "GATE_INBOX_EDITOR"
	// Golden re-records the golden files when set to "write".
	Golden = "GATE_INBOX_GOLDEN"
	// Outbox set to "off" stops the manager probing the network, so sends
	// are never held as offline.
	Outbox = "GATE_INBOX_OUTBOX"
	// SkipPermissions is "1" in a pi session launched with its permission
	// prompts off. Pi has no flag for it, so the board's extension reads this
	// and stops asking; it is set, to "1" or "", on every pi launch and never
	// inherited, so a session launched without it cannot pick up its
	// parent's.
	SkipPermissions = "GATE_INBOX_SKIP_PERMISSIONS"
	// PiGate is a pi tool's `gate` setting, which the board's gate reads:
	// "" or "auto" refuses a call the danger list or the classifier denies
	// back to the agent; "ask" puts it to the user instead. Set on every pi
	// launch and never inherited.
	PiGate = "GATE_INBOX_PI_GATE"
	// EffortHold is a Claude Code session's `hold_effort` setting, which the
	// board's plugin reads: "off" lets a skill lower the effort of the turn
	// that loads it; "on" keeps the turn at the level it began at. Set on
	// every claude launch and never inherited.
	EffortHold = "GATE_INBOX_EFFORT_HOLD"
	// OpencodeRow is the row an opencode server of its own runs for, which
	// the board's opencode plugin reports that server's model switches as.
	// The plugin takes it out of the shells the session runs: an opencode
	// started in one inherits GATE_INBOX_SESSION_ID, and must not report its
	// own model as the session's.
	OpencodeRow = "GATE_INBOX_OPENCODE_ROW"
	// TypeSafeKey is the TypeSafe API key the board asks the JEV classifier
	// with.
	TypeSafeKey = "TYPESAFE_API_KEY"
	// PerplexityKey is the Perplexity API key the board asks the Decider
	// classifier with, ahead of JEV, in pi's auto mode.
	PerplexityKey = "PERPLEXITY_API_KEY"
	// OpenRouterKey is the OpenRouter API key the board asks GPT-6 Luna with,
	// after the Decider and ahead of JEV, in pi's auto mode.
	OpenRouterKey = "OPENROUTER_API_KEY"
	// TraceSecret names the secret the board reads its trace ingest token
	// from.
	TraceSecret = "GATE_INBOX_TRACE_SECRET"
)

// BoardSecrets are the board's own credentials. The board uses them from its
// own process, so no agent it launches needs them, and every pane it opens
// starts without them (see tmux.Driver.Create).
var BoardSecrets = []string{TypeSafeKey, PerplexityKey, OpenRouterKey, TraceSecret}

// Get reads a variable, treating a blank value as unset.
func Get(name string) string {
	if value := os.Getenv(name); strings.TrimSpace(value) != "" {
		return value
	}
	return ""
}
