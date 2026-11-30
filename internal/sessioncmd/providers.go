package sessioncmd

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// ProviderList is what create_session's provider argument accepts: the
// configured [providers.<name>] profiles, and for each tool asked about the
// ones it can run on and the one it runs on by default.
type ProviderList struct {
	// Tool is set when one tool was asked for.
	Tool      string          `json:"tool,omitempty"`
	Providers []ProviderEntry `json:"providers"`
	Tools     []ToolProviders `json:"tools"`
}

// ProviderEntry is one profile, without its key or where the key comes
// from.
type ProviderEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Wire        string   `json:"wire"`
	BaseURL     string   `json:"base_url"`
	Models      []string `json:"models,omitempty"`
	// Problem says why the profile cannot be used at all.
	Problem string `json:"problem,omitempty"`
}

// ToolProviders is one tool's answer. Default is the provider a launch that
// names none runs on, as its tool block sets it; the build's
// DefaultProviderChooser is not asked for a listing.
type ToolProviders struct {
	Tool       string   `json:"tool"`
	Default    string   `json:"default,omitempty"`
	Compatible []string `json:"compatible"`
	// Problem says why the tool can run on none.
	Problem string `json:"problem,omitempty"`
}

// Providers is ListProviders for the session commands.
func (s *Sessions) Providers(tool string) (ProviderList, error) {
	return ListProviders(s.configDir, tool)
}

// ListProviders lists the configured providers, and which of them tool can
// run on: every configured tool when tool is "".
func ListProviders(configDir, tool string) (ProviderList, error) {
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return ProviderList{}, err
	}
	list := ProviderList{Tool: tool, Providers: []ProviderEntry{}, Tools: []ToolProviders{}}
	names := slices.Sorted(maps.Keys(cfg.Providers))
	for _, name := range names {
		p := cfg.Providers[name]
		entry := ProviderEntry{Name: name, Description: p.Description, Wire: p.Wire, BaseURL: p.BaseURL, Models: p.Models}
		if err := providers.Validate(name, p); err != nil {
			entry.Problem = err.Error()
		}
		list.Providers = append(list.Providers, entry)
	}
	tools := []string{tool}
	if tool == "" {
		tools = slices.Sorted(maps.Keys(cfg.Tools))
	} else if _, ok := cfg.Tools[tool]; !ok {
		return ProviderList{}, fmt.Errorf("no CLI is configured as %q", tool)
	}
	for _, name := range tools {
		spec := cfg.Tools[name]
		answer := ToolProviders{Tool: name, Default: strings.TrimSpace(spec.Provider), Compatible: []string{}}
		var lastProblem string
		for _, provider := range names {
			if _, err := providers.Compatible(cfg, provider, name, spec); err != nil {
				lastProblem = err.Error()
				continue
			}
			answer.Compatible = append(answer.Compatible, provider)
		}
		if len(answer.Compatible) == 0 {
			if len(names) == 0 {
				answer.Problem = "no provider is configured"
			} else {
				answer.Problem = lastProblem
			}
		}
		if tool == "" && len(answer.Compatible) == 0 && answer.Default == "" {
			// Every tool answers when asked by name; a listing of all of them
			// keeps to the ones a provider can be named for.
			continue
		}
		list.Tools = append(list.Tools, answer)
	}
	return list, nil
}

// FormatProviders writes list the way list_providers answers.
func FormatProviders(list ProviderList) string {
	var b strings.Builder
	if len(list.Providers) == 0 {
		b.WriteString("no providers are configured: every session runs on its CLI's own login\n")
		return b.String()
	}
	b.WriteString("providers:\n")
	for _, p := range list.Providers {
		fmt.Fprintf(&b, "- %s (%s wire, %s)", p.Name, p.Wire, p.BaseURL)
		if p.Description != "" {
			b.WriteString(": " + p.Description)
		}
		if len(p.Models) > 0 {
			b.WriteString("; models " + strings.Join(p.Models, ", "))
		}
		if p.Problem != "" {
			b.WriteString("; unusable: " + p.Problem)
		}
		b.WriteString("\n")
	}
	for _, t := range list.Tools {
		fmt.Fprintf(&b, "%s: ", t.Tool)
		if len(t.Compatible) == 0 {
			b.WriteString("runs on no provider")
			if t.Problem != "" {
				b.WriteString(" (" + t.Problem + ")")
			}
		} else {
			b.WriteString("can run on " + strings.Join(t.Compatible, ", "))
		}
		if t.Default != "" {
			b.WriteString("; default " + t.Default)
		} else {
			b.WriteString("; default: its own login")
		}
		b.WriteString("\n")
	}
	return b.String()
}
