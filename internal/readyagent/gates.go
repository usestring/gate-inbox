package readyagent

import (
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// Enabled is whether ready agents are kept: the Settings choice when the
// operator made one (stored "on" or "off"; "off" always ends them), else
// [ready_agent] enabled, which is on when absent.
func Enabled(cfg config.Config, stored string) bool {
	switch strings.TrimSpace(stored) {
	case "off":
		return false
	case "on":
		return true
	}
	return cfg.ReadyAgent.Enabled == nil || *cfg.ReadyAgent.Enabled
}

// limitMargin is how many points under hibernation's trim start the default
// memory limit sits, so a ready agent is gone before the sweep would count
// it against a real session.
const limitMargin = 5

// MemoryLimit is the memory use, in percent, at or above which no ready
// agent is kept. trimStart is where hibernation starts trimming at the
// board's sensitivity (sessioncmd.HibernateTrimStart). A configured limit
// above the default is held to it.
func MemoryLimit(configured int, trimStart float64) float64 {
	ceiling := trimStart - limitMargin
	if configured <= 0 || float64(configured) > ceiling {
		return ceiling
	}
	return float64(configured)
}

// Memory is a memory reading for MemoryAllows.
type Memory struct {
	Percent float64
	OK      bool
	// Pressure is the kernel's own warning, on macOS: a reading of free
	// memory alone misses it.
	Pressure bool
}

// MemoryAllows is whether memory is spare enough to keep a ready agent. An
// unreadable reading allows none: the feature exists for spare memory, and
// a machine that cannot say it has some is not known to.
func MemoryAllows(memory Memory, limit float64) bool {
	return memory.OK && !memory.Pressure && memory.Percent < limit
}

// ToolKind is which ready agent a configured tool can have: ToolClaude for
// a Claude Code tool wired to the board's hooks, ToolCodex for Codex, "" for
// any other. A terminal has none.
func ToolKind(tool config.Tool) string {
	if tool.Shell {
		return ""
	}
	switch {
	case tool.StatusSource == hooks.StatusSourceClaude && tool.SessionIDFlag != "":
		return ToolClaude
	case tool.SessionStore == "codex":
		return ToolCodex
	}
	return ""
}

// Prepared is tool as a launch through a ready agent runs it: the opening
// prompt typed once the agent is up, as a send-mode tool takes it, so the
// command line is the one the agent started on. The warmer and the claim
// both compose from it, so their plans compare.
func Prepared(tool config.Tool) config.Tool {
	tool.PromptMode = "send"
	return tool
}
