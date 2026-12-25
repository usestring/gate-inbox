package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
)

// reviewToolTimeout bounds one question to the build's CLI chooser per
// preferred CLI. The chooser answers from its own cache, and a review
// session waits on this, so a slow pool read is cut off rather than freezing
// the board.
const reviewToolTimeout = 5 * time.Second

// reviewTool is the CLI and model a review session runs on.
//
// A single configured tool is used as named: the account chooser still
// decides which of its accounts the launch spends. An ordered Tools list is
// a preference cascade, so the build's ToolChooser is asked about each CLI
// in turn and the first whose pool reports quota wins. Without a chooser, or
// while launch accounts are the CLI's own login, the first installed CLI in
// the list wins.
func (m *Model) reviewTool() (tool, model string, err error) {
	return m.reviewToolChoice()()
}

// reviewToolChoice reads what reviewTool needs from the board and returns
// the choice itself, which may wait on the chooser for reviewToolTimeout per
// CLI and so can run off the loop.
func (m *Model) reviewToolChoice() func() (tool, model string, err error) {
	cfg := m.cfg.Integrations.Reviews
	answer := func(tool, model string, err error) func() (string, string, error) {
		return func() (string, string, error) { return tool, model, err }
	}
	preferred := cfg.ToolList()
	if len(preferred) == 0 {
		tool := m.defaultTool()
		if tool == "" {
			return answer("", "", errors.New("no CLIs enabled to review with"))
		}
		return answer(tool, cfg.ModelFor(tool), nil)
	}
	if len(preferred) == 1 {
		// A pin keeps the launch path's own missing-tool hint.
		return answer(preferred[0], cfg.ModelFor(preferred[0]), nil)
	}

	chooser, hasChooser := toolChooser()
	mode, modeErr := accounts.Mode(m.store)
	cascade := hasChooser && modeErr == nil && mode == accounts.Extension
	type candidate struct {
		name    string
		request extension.ToolRequest
		reason  string
	}
	var candidates []candidate
	for _, name := range preferred {
		if !m.reviewToolInstalled(name) {
			candidates = append(candidates, candidate{name: name, reason: "not installed"})
			continue
		}
		if !cascade {
			return answer(name, cfg.ModelFor(name), nil)
		}
		request, err := m.reviewToolRequest(name)
		if err != nil {
			candidates = append(candidates, candidate{name: name, reason: err.Error()})
			continue
		}
		candidates = append(candidates, candidate{name: name, request: request})
	}
	return func() (string, string, error) {
		var reasons []string
		for _, c := range candidates {
			if c.reason != "" {
				reasons = append(reasons, c.name+": "+c.reason)
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), reviewToolTimeout)
			chosen, reason, chooseErr := chooseTool(ctx, chooser, c.request)
			cancel()
			if chooseErr == nil && chosen == c.name {
				return c.name, cfg.ModelFor(c.name), nil
			}
			if reason == "" && chooseErr != nil {
				reason = chooseErr.Error()
			}
			if reason == "" {
				reason = "pool did not report quota"
			}
			reasons = append(reasons, c.name+": "+reason)
		}
		if len(reasons) == 0 {
			return "", "", errors.New("no review CLI is installed")
		}
		return "", "", fmt.Errorf("no review CLI has quota: %s", strings.Join(reasons, "; "))
	}
}

// reviewToolInstalled reports whether a configured, non-shell CLI is on the
// machine. A tool merely hidden from the picker is still allowed: the
// operator named it in this review config.
func (m *Model) reviewToolInstalled(name string) bool {
	tool, configured := m.cfg.Tools[name]
	return configured && !tool.Shell && !m.toolMissing(name)
}

// reviewToolRequest asks the build's chooser about one CLI, with the same
// account settings a new-session choice would carry.
func (m *Model) reviewToolRequest(name string) (extension.ToolRequest, error) {
	mode, err := accounts.Mode(m.store)
	if err != nil {
		return extension.ToolRequest{}, err
	}
	candidate := extension.ToolCandidate{Name: name}
	if tool := m.cfg.Tools[name]; tool.AccountEnv != "" {
		account := accounts.Tool(tool)
		candidate.Account = &account
	}
	return extension.ToolRequest{
		Candidates:       []extension.ToolCandidate{candidate},
		Active:           m.activeByTool(),
		ChoosingAccounts: mode == accounts.Extension,
	}, nil
}
