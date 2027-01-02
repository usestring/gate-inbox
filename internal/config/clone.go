package config

import (
	"maps"
	"slices"

	"github.com/usestring/gate-inbox/internal/inbox"
)

// cloneConfig is cfg with every map, slice and pointer reachable from it
// copied, so a caller editing its maps or slices cannot reach the cached
// config or another caller's. It was a reflection walk (deepCopy); this
// is the same copy written out, because a LoadDir cache hit paid the
// walk — reflect over the whole Config tree, an allocation per node —
// on every load, several times a second across the board's lookups.
//
// Every mutable field reachable from Config is cloned below.
// TestCloneConfigCoversAllFields walks the type and fails on any
// mutable path not named there, so a field added to Config breaks the
// test until it is cloned here too. Scalar fields ride the initial
// value copy.
func cloneConfig(cfg Config) Config {
	out := cfg
	out.OutboxProbeTargets = slices.Clone(cfg.OutboxProbeTargets)
	out.AdoptSockets = slices.Clone(cfg.AdoptSockets)
	out.Extensions = cloneExtensions(cfg.Extensions)
	out.Hosts = cloneHosts(cfg.Hosts)
	out.RemoteLaunch = maps.Clone(cfg.RemoteLaunch)
	out.Tools = cloneTools(cfg.Tools)
	out.Providers = cloneProviders(cfg.Providers)
	out.AgentNice = clonePtr(cfg.AgentNice)
	out.Board.OfferCLIOnLimit = clonePtr(cfg.Board.OfferCLIOnLimit)
	out.ClaudeCode.Setup = clonePtr(cfg.ClaudeCode.Setup)
	out.ClaudeCode.SharedMCP = clonePtr(cfg.ClaudeCode.SharedMCP)
	out.Codex.Setup = clonePtr(cfg.Codex.Setup)
	out.OpenCode.Setup = clonePtr(cfg.OpenCode.Setup)
	out.Cost.Enabled = clonePtr(cfg.Cost.Enabled)
	out.Cost.SeatWeekUSD = maps.Clone(cfg.Cost.SeatWeekUSD)
	out.Delivery.AutomaticAgentMessages = clonePtr(cfg.Delivery.AutomaticAgentMessages)
	out.Delivery.ChildDialogs = clonePtr(cfg.Delivery.ChildDialogs)
	out.Delivery.ChildRests = clonePtr(cfg.Delivery.ChildRests)
	out.Delivery.Coalesce = clonePtr(cfg.Delivery.Coalesce)
	out.Delivery.DeliveryFailures = clonePtr(cfg.Delivery.DeliveryFailures)
	out.Delivery.TaskCompletions = clonePtr(cfg.Delivery.TaskCompletions)
	out.Delivery.IdleCompactions = clonePtr(cfg.Delivery.IdleCompactions)
	out.Hogs.Enabled = clonePtr(cfg.Hogs.Enabled)
	out.ReadyAgent.Enabled = clonePtr(cfg.ReadyAgent.Enabled)
	out.Hogs.CPU = cloneHogTiers(cfg.Hogs.CPU)
	out.Hogs.Memory = cloneHogTiers(cfg.Hogs.Memory)
	out.AutoGroup.Presets = slices.Clone(cfg.AutoGroup.Presets)
	out.Tracing.ReadableRepos = slices.Clone(cfg.Tracing.ReadableRepos)
	out.Work.ArtifactHosts = slices.Clone(cfg.Work.ArtifactHosts)
	out.Naming.Ask = clonePtr(cfg.Naming.Ask)
	out.Work.PRFeedback = clonePtr(cfg.Work.PRFeedback)
	out.FinishCheck.Closeout = clonePtr(cfg.FinishCheck.Closeout)
	out.Integrations.GitHub = cloneIntegration(cfg.Integrations.GitHub)
	out.Integrations.Linear = cloneIntegration(cfg.Integrations.Linear)
	out.Integrations.Reviews.Enabled = clonePtr(cfg.Integrations.Reviews.Enabled)
	out.Integrations.Reviews.Prepare = clonePtr(cfg.Integrations.Reviews.Prepare)
	out.Integrations.Reviews.ResolveConflicts = clonePtr(cfg.Integrations.Reviews.ResolveConflicts)
	out.Integrations.Reviews.Triggers = slices.Clone(cfg.Integrations.Reviews.Triggers)
	out.Integrations.Reviews.Orgs = slices.Clone(cfg.Integrations.Reviews.Orgs)
	out.Integrations.Reviews.Commenters = slices.Clone(cfg.Integrations.Reviews.Commenters)
	out.Integrations.Reviews.Tools = slices.Clone(cfg.Integrations.Reviews.Tools)
	out.Integrations.Reviews.Models = maps.Clone(cfg.Integrations.Reviews.Models)
	out.Inbox.Clients = cloneInboxClients(cfg.Inbox.Clients)
	out.Inbox.Origins = maps.Clone(cfg.Inbox.Origins)
	out.MergeGate.Authors = slices.Clone(cfg.MergeGate.Authors)
	out.MergeGate.Owners = slices.Clone(cfg.MergeGate.Owners)
	out.MergeGate.ExcludeRepos = slices.Clone(cfg.MergeGate.ExcludeRepos)
	out.MergeGate.Repos = slices.Clone(cfg.MergeGate.Repos)
	out.PiOperationRules.LinearIssueCreate = slices.Clone(cfg.PiOperationRules.LinearIssueCreate)
	out.PiOperationRules.PullRequestCreate = slices.Clone(cfg.PiOperationRules.PullRequestCreate)
	out.PiOperationRules.PushRepositories = slices.Clone(cfg.PiOperationRules.PushRepositories)
	out.PiAutoMode.OwnHosts = slices.Clone(cfg.PiAutoMode.OwnHosts)
	out.PiAutoMode.Warn = slices.Clone(cfg.PiAutoMode.Warn)
	return out
}

func cloneIntegration(in Integration) Integration {
	in.Enabled = clonePtr(in.Enabled)
	return in
}

func cloneHogTiers(in HogTiers) HogTiers {
	in.Notice = slices.Clone(in.Notice)
	in.Stop = slices.Clone(in.Stop)
	in.Warn = slices.Clone(in.Warn)
	return in
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneHosts(in map[string]Host) map[string]Host {
	if in == nil {
		return nil
	}
	out := make(map[string]Host, len(in))
	for name, host := range in {
		host.Rail = clonePtr(host.Rail)
		out[name] = host
	}
	return out
}

func cloneTools(in map[string]Tool) map[string]Tool {
	if in == nil {
		return nil
	}
	out := make(map[string]Tool, len(in))
	for name, tool := range in {
		tool.TypedPromptPrefixes = slices.Clone(tool.TypedPromptPrefixes)
		tool.InterruptKeys = slices.Clone(tool.InterruptKeys)
		tool.DismissKeys = slices.Clone(tool.DismissKeys)
		tool.ClearInputKeys = slices.Clone(tool.ClearInputKeys)
		tool.StashInputKeys = slices.Clone(tool.StashInputKeys)
		tool.ForkDialogKeys = slices.Clone(tool.ForkDialogKeys)
		tool.Models = slices.Clone(tool.Models)
		tool.Rules = slices.Clone(tool.Rules)
		tool.CompactWindow = maps.Clone(tool.CompactWindow)
		tool.HoldEffort = clonePtr(tool.HoldEffort)
		out[name] = tool
	}
	return out
}

func cloneProviders(in map[string]Provider) map[string]Provider {
	if in == nil {
		return nil
	}
	out := make(map[string]Provider, len(in))
	for name, provider := range in {
		provider.Models = slices.Clone(provider.Models)
		provider.Headers = maps.Clone(provider.Headers)
		if provider.ModelInfo != nil {
			modelInfo := make(map[string]ModelInfo, len(provider.ModelInfo))
			for model, info := range provider.ModelInfo {
				info.Reasoning = clonePtr(info.Reasoning)
				info.Images = clonePtr(info.Images)
				modelInfo[model] = info
			}
			provider.ModelInfo = modelInfo
		}
		out[name] = provider
	}
	return out
}

func cloneInboxClients(in map[string]inbox.Client) map[string]inbox.Client {
	if in == nil {
		return nil
	}
	out := make(map[string]inbox.Client, len(in))
	for name, client := range in {
		client.Sources = slices.Clone(client.Sources)
		out[name] = client
	}
	return out
}

// cloneExtensions deep-copies each extension's decoded section. The TOML
// decoder puts only maps, slices and scalars into an any, so those are
// the shapes to copy; anything else rides as a value.
func cloneExtensions(in map[string]map[string]any) map[string]map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]any, len(in))
	for id, section := range in {
		out[id] = cloneSection(section)
	}
	return out
}

func cloneSection(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = cloneTomlValue(value)
	}
	return out
}

func cloneTomlValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return cloneSection(value)
	case []any:
		if value == nil {
			return nil
		}
		out := make([]any, len(value))
		for i := range value {
			out[i] = cloneTomlValue(value[i])
		}
		return out
	case []map[string]any:
		if value == nil {
			return nil
		}
		out := make([]map[string]any, len(value))
		for i := range value {
			out[i] = cloneSection(value[i])
		}
		return out
	default:
		return value
	}
}
