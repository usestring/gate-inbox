package pigate

import (
	"strings"
	"time"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/piauto"
)

// What the gate tells the classifier beside the call: facts it checked
// itself, which the model's own words cannot supply.

const (
	// refusalsShown and refusalWindow bound the refusals shown: the last
	// few, from the last hours.
	refusalsShown = 3
	refusalWindow = 2 * time.Hour
)

// boardTool is the name of the board's own MCP tool call makes, if it is one.
func boardTool(call grant.Call) (string, bool) {
	return strings.CutPrefix(call.Tool, "mcp__gate_inbox__")
}

// reached are the user's own machines call reaches by ssh: a shell command,
// or a line typed into a managed terminal.
func reached(call grant.Call) []string {
	command := ""
	if call.Tool == "Bash" {
		command, _ = call.Input["command"].(string)
	} else if tool, ok := boardTool(call); ok && tool == "send_terminal" {
		command = typedText(call.Input)
	}
	return ownHostsReached(command, call.OwnHosts)
}

// target is what the board knows of the session or terminal a Gate Inbox
// tool call names.
func target(env Env, call grant.Call) string {
	if _, ok := boardTool(call); !ok || env.Spawned == nil {
		return ""
	}
	id, _ := call.Input["session_id"].(string)
	if id == "" {
		id, _ = call.Input["terminal_id"].(string)
	}
	if id == "" {
		return ""
	}
	switch own, known := env.Spawned(id); {
	case !known:
		return ""
	case own:
		return piauto.TargetChild
	}
	return piauto.TargetOther
}

// ownChildSend reports whether call is a board-tool call naming this
// session's own spawned child that the gate settles itself: a message to
// the child, whose own gate still decides what it does with it, or
// control keys only to its terminal. Text typed into a terminal runs
// there, ungated by the child's own tool calls, so a send_terminal
// carrying text stays with the classifier — as does every call naming
// another session, or one the board does not know.
func ownChildSend(env Env, call grant.Call) (string, bool) {
	if target(env, call) != piauto.TargetChild {
		return "", false
	}
	tool, _ := boardTool(call)
	switch tool {
	case "send_session":
		return "it messages its own spawned session", true
	case "send_terminal":
		if typedText(call.Input) == "" {
			return "it sends only control keys to its own spawned session's terminal", true
		}
	}
	return "", false
}

// refused are the session's recent refusals, shown with a Gate Inbox tool
// call, which could ask another session to make one of them.
func refused(env Env, call grant.Call) []string {
	if _, ok := boardTool(call); !ok {
		return nil
	}
	if env.Refused != nil || env.StatusFile == "" {
		return env.Refused
	}
	now := env.Now
	if now.IsZero() {
		now = time.Now()
	}
	return piauto.Refusals(env.StatusFile, refusalsShown, now.Add(-refusalWindow))
}
