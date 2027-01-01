package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// Scheduled follow-ups ship off: off, schedule_follow_up is not in the tool
// list and the instructions do not mention it.
func TestScheduleFollowUpIsOfferedOnlyWithTheExperiment(t *testing.T) {
	off := newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, &fakeSessionCommands{})
	if toolNames(t, off)["schedule_follow_up"] {
		t.Fatal("schedule_follow_up is offered with the experiment off")
	}
	if on := withFollowUps(serverInstructions, true); !strings.Contains(on, "schedule_follow_up") || !strings.HasSuffix(on, careRule) {
		t.Fatalf("instructions with follow-ups on = %q, want the rule ahead of the care rule", on)
	}
	if len(withFollowUps(serverInstructions, true)) >= 2048 {
		t.Fatal("the follow-up rule pushes the instructions past Claude Code's limit")
	}
	on := newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, &fakeSessionCommands{followUpsOn: true})
	if !toolNames(t, on)["schedule_follow_up"] {
		t.Fatal("schedule_follow_up is missing with the experiment on")
	}
}

func TestScheduleFollowUpParsesAConditionForTheCaller(t *testing.T) {
	fake := &fakeSessionCommands{followUpsOn: true}
	session := connectServer(t, newServer(t.TempDir(), "abc123", "test", &fakeTerminalCommands{}, fake))
	asked := time.Now()
	text, isError := callText(t, session, "schedule_follow_up", map[string]any{
		"note": "merge it if green", "in": "10m", "condition": "pr_checks", "target": "octo/app#4", "deadline": "2h",
	})
	if isError {
		t.Fatalf("schedule_follow_up: %s", text)
	}
	spec := fake.followUp.spec
	if spec.Kind != store.FollowUpPRChecks || spec.Target != "octo/app#4" || spec.Note != "merge it if green" {
		t.Fatalf("spec = %+v", spec)
	}
	if first := spec.At.Sub(asked); first < 10*time.Minute || first > 11*time.Minute {
		t.Fatalf("first check in %v, want 10m", first)
	}
	if d := spec.Deadline.Sub(spec.At); d != 2*time.Hour {
		t.Fatalf("deadline %v after the first check, want 2h", d)
	}
	if !strings.Contains(text, "end your turn") {
		t.Fatalf("result = %q, want it to say what happens next", text)
	}
	if text, isError := callText(t, session, "schedule_follow_up", map[string]any{"note": "x", "condition": "shell", "target": "true"}); !isError || !strings.Contains(text, "unknown condition") {
		t.Fatalf("an unknown condition = %q (error %v), want it refused", text, isError)
	}
	if text, isError := callText(t, session, "schedule_follow_up", map[string]any{"cancel": true}); isError || !strings.Contains(text, "cancelled") {
		t.Fatalf("cancel = %q (error %v)", text, isError)
	}
}
