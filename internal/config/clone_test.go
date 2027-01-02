package config

import (
	"reflect"
	"testing"

	"github.com/usestring/gate-inbox/internal/inbox"
	"github.com/usestring/gate-inbox/internal/mergegate"
)

// cloneFixtureConfig populates every mutable field reachable from
// Config (see TestCloneConfigCoversAllFields for the list): each map
// has an entry, each slice an element, each pointer a pointee.
func cloneFixtureConfig() Config {
	tru := true
	return Config{
		OutboxProbeTargets: []string{"a"},
		AdoptSockets:       []string{"s"},
		Extensions: map[string]map[string]any{"ext": {
			"k":      "v",
			"nested": map[string]any{"n": []any{"x", 1.5}},
			"list":   []map[string]any{{"z": true}},
		}},
		Hosts:        map[string]Host{"h": {Rail: &tru}},
		RemoteLaunch: map[string]RemoteLaunchGrant{"g": {TokenSHA256: "t"}},
		Tools: map[string]Tool{"claude": {
			TypedPromptPrefixes: []string{"@"}, InterruptKeys: []string{"esc"},
			DismissKeys: []string{"d"}, ClearInputKeys: []string{"c"},
			StashInputKeys: []string{"s"}, ForkDialogKeys: []string{"f"},
			Models: []string{"m"}, Rules: []Rule{{State: "working", Pattern: "x"}},
			CompactWindow: map[string]int{"a": 1}, HoldEffort: &tru,
		}},
		Providers: map[string]Provider{"p": {
			Models:  []string{"m"},
			Headers: map[string]string{"h": "v"},
			ModelInfo: map[string]ModelInfo{"m": {
				Reasoning: &tru, Images: &tru, ContextWindow: 1,
			}},
		}},
		Board:      Board{OfferCLIOnLimit: &tru},
		ClaudeCode: ClaudeCode{Setup: &tru, SharedMCP: &tru},
		Codex:      Codex{Setup: &tru},
		OpenCode:   OpenCode{Setup: &tru},
		Cost:       Cost{Enabled: &tru, SeatWeekUSD: map[string]float64{"opus": 1}},
		Delivery: Delivery{
			AutomaticAgentMessages: &tru, ChildDialogs: &tru, ChildRests: &tru,
			Coalesce: &tru, DeliveryFailures: &tru, TaskCompletions: &tru, IdleCompactions: &tru,
		},
		Hogs: Hogs{
			Enabled: &tru,
			CPU: HogTiers{
				Notice: []HogRule{{Percent: 1}}, Stop: []HogRule{{Percent: 2}}, Warn: []HogRule{{Percent: 3}},
			},
			Memory: HogTiers{
				Notice: []HogRule{{Percent: 4}}, Stop: []HogRule{{Percent: 5}}, Warn: []HogRule{{Percent: 6}},
			},
		},
		AutoGroup: AutoGroup{Presets: []string{"p"}},
		Tracing:   Tracing{ReadableRepos: []string{"r"}},
		Naming:    Naming{Ask: &tru},
		Integrations: Integrations{
			GitHub: Integration{Enabled: &tru},
			Linear: Integration{Enabled: &tru},
			Reviews: Reviews{
				Enabled: &tru, Prepare: &tru, ResolveConflicts: &tru,
				Triggers: []string{"t"}, Orgs: []string{"o"}, Commenters: []string{"c"},
				Tools: []string{"gh"}, Models: map[string]string{"m": "x"},
			},
		},
		Inbox: inbox.Config{
			Clients: map[string]inbox.Client{"c": {Sources: []string{"s"}}},
			Origins: map[string]string{"o": "n"},
		},
		MergeGate: mergegate.Config{
			Authors: []string{"a"}, Owners: []string{"o"}, ExcludeRepos: []string{"e"}, Repos: []string{"r"},
		},
		PiOperationRules: PiOperationRules{
			LinearIssueCreate: CommandPaths{"lin"}, PullRequestCreate: CommandPaths{"pr"},
			PushRepositories: []string{"r"},
		},
		PiAutoMode: PiAutoMode{OwnHosts: []string{"h"}, Warn: []string{"w"}},
	}
}

// scribbleClone mutates every mutable reachable from v: map entries are
// added and values scribbled, slice elements overwritten, pointees
// flipped. Applied to a clone, anything it touches in the original was
// shared between them.
func scribbleClone(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			if v.Elem().Kind() == reflect.Bool && v.Elem().CanSet() {
				v.Elem().SetBool(false)
			}
			scribbleClone(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				scribbleClone(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.Len() > 0 {
			elem := v.Index(0)
			switch {
			case elem.Kind() == reflect.String && elem.CanSet():
				elem.SetString("scribbled")
			case elem.CanSet():
				scribbleClone(elem)
			}
		}
	case reflect.Map:
		if !v.IsNil() {
			for _, key := range v.MapKeys() {
				value := v.MapIndex(key)
				copyValue := reflect.New(value.Type()).Elem()
				copyValue.Set(value)
				scribbleClone(copyValue)
				v.SetMapIndex(key, copyValue)
			}
			if v.Type().Key().Kind() == reflect.String {
				v.SetMapIndex(reflect.ValueOf("scribbled"), reflect.Zero(v.Type().Elem()))
			}
		}
	case reflect.Interface:
		if !v.IsNil() {
			scribbleClone(v.Elem())
		}
	}
}

func TestCloneConfigIsolates(t *testing.T) {
	original := cloneFixtureConfig()
	cloned := cloneConfig(original)
	scribbleClone(reflect.ValueOf(&cloned).Elem())
	// HogRule elements are scalars, so the scribble above cannot mark a
	// shared tier slice; write through each one directly.
	cloned.Hogs.CPU.Notice[0].Percent = 999
	cloned.Hogs.CPU.Stop[0].Percent = 999
	cloned.Hogs.CPU.Warn[0].Percent = 999
	cloned.Hogs.Memory.Notice[0].Percent = 999
	cloned.Hogs.Memory.Stop[0].Percent = 999
	cloned.Hogs.Memory.Warn[0].Percent = 999
	if want := cloneFixtureConfig(); !reflect.DeepEqual(original, want) {
		t.Fatalf("clone shares mutables with the original:\n got %+v\nwant %+v", original, want)
	}
}

// TestCloneConfigCoversAllFields walks Config's type the way the old
// reflection clone did and fails on any mutable path cloneConfig does
// not name. Adding a map, slice, pointer or interface field to Config
// or anything it reaches makes this red until cloneConfig learns it.
// Dedup is along the recursion stack only, never global: a type used
// at two paths (Integration at GitHub and Linear, HogTiers at CPU and
// Memory) is walked at both, so cloning one path and missing the other
// cannot hide.
func TestCloneConfigCoversAllFields(t *testing.T) {
	handled := map[string]bool{
		"Config.AdoptSockets": true, "Config.AgentNice": true, "Config.AutoGroup.Presets": true,
		"Config.Board.OfferCLIOnLimit": true, "Config.ClaudeCode.Setup": true,
		"Config.ClaudeCode.SharedMCP": true, "Config.Codex.Setup": true,
		"Config.Cost.Enabled": true, "Config.Cost.SeatWeekUSD": true,
		"Config.Delivery.AutomaticAgentMessages": true, "Config.Delivery.ChildDialogs": true,
		"Config.Delivery.ChildRests": true, "Config.Delivery.Coalesce": true,
		"Config.Delivery.DeliveryFailures": true, "Config.Delivery.TaskCompletions": true,
		"Config.Delivery.IdleCompactions": true,
		"Config.Extensions":               true, "Config.Extensions[]": true, "Config.Extensions[][]": true,
		"Config.Hogs.CPU.Notice": true, "Config.Hogs.CPU.Stop": true, "Config.Hogs.CPU.Warn": true,
		"Config.Hogs.Enabled": true, "Config.Hogs.Memory.Notice": true,
		"Config.Hogs.Memory.Stop": true, "Config.Hogs.Memory.Warn": true,
		"Config.Hosts": true, "Config.Hosts[].Rail": true,
		"Config.Inbox.Clients": true, "Config.Inbox.Clients[].Sources": true,
		"Config.Inbox.Origins": true, "Config.Integrations.GitHub.Enabled": true,
		"Config.Integrations.Linear.Enabled":     true,
		"Config.Integrations.Reviews.Commenters": true, "Config.Integrations.Reviews.Enabled": true,
		"Config.Integrations.Reviews.Models": true, "Config.Integrations.Reviews.Orgs": true,
		"Config.Integrations.Reviews.Prepare": true, "Config.Integrations.Reviews.ResolveConflicts": true,
		"Config.Integrations.Reviews.Tools": true, "Config.Integrations.Reviews.Triggers": true,
		"Config.MergeGate.Authors": true, "Config.MergeGate.ExcludeRepos": true, "Config.MergeGate.Repos": true,
		"Config.MergeGate.Owners": true, "Config.Naming.Ask": true,
		"Config.OpenCode.Setup": true, "Config.OutboxProbeTargets": true,
		"Config.PiAutoMode.OwnHosts": true, "Config.PiAutoMode.Warn": true,
		"Config.PiOperationRules.LinearIssueCreate": true, "Config.PiOperationRules.PullRequestCreate": true,
		"Config.PiOperationRules.PushRepositories": true, "Config.Providers": true,
		"Config.Providers[].Headers": true, "Config.Providers[].ModelInfo": true,
		"Config.Providers[].ModelInfo[].Images": true, "Config.Providers[].ModelInfo[].Reasoning": true,
		"Config.Providers[].Models": true, "Config.ReadyAgent.Enabled": true, "Config.RemoteLaunch": true,
		"Config.Tools": true, "Config.Tools[].ClearInputKeys": true,
		"Config.Tools[].CompactWindow": true, "Config.Tools[].DismissKeys": true,
		"Config.Tools[].ForkDialogKeys": true, "Config.Tools[].HoldEffort": true,
		"Config.Tools[].InterruptKeys": true, "Config.Tools[].Models": true,
		"Config.Tools[].Rules": true, "Config.Tools[].StashInputKeys": true,
		"Config.Tools[].TypedPromptPrefixes": true, "Config.Tracing.ReadableRepos": true,
		"Config.Work.ArtifactHosts": true, "Config.Work.PRFeedback": true,
		"Config.FinishCheck.Closeout": true,
	}
	onStack := map[reflect.Type]bool{}
	var walk func(typ reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Map, reflect.Slice, reflect.Pointer:
			if !handled[path] {
				t.Errorf("mutable %s (%s) is not cloned by cloneConfig", path, typ)
			}
			if onStack[typ] {
				return
			}
			onStack[typ] = true
			suffix := "[]"
			if typ.Kind() == reflect.Pointer {
				suffix = "*"
			}
			walk(typ.Elem(), path+suffix)
			delete(onStack, typ)
		case reflect.Interface:
			if !handled[path] {
				t.Errorf("mutable %s (%s) is not cloned by cloneConfig", path, typ)
			}
		case reflect.Struct:
			if onStack[typ] {
				return
			}
			onStack[typ] = true
			for i := range typ.NumField() {
				f := typ.Field(i)
				walk(f.Type, path+"."+f.Name)
			}
			delete(onStack, typ)
		}
	}
	walk(reflect.TypeOf(Config{}), "Config")
}

var cloneSink Config

// BenchmarkCloneConfig is one LoadDir cache hit's clone, over a config
// with every mutable field populated. CI never runs benchmarks; this
// reproduces the numbers in the PR that added it.
func BenchmarkCloneConfig(b *testing.B) {
	cfg := cloneFixtureConfig()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		cloneSink = cloneConfig(cfg)
	}
}
