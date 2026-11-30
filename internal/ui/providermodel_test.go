package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

const (
	composerOnLastUsedModel = "  ┃\n  ┃  Ask anything…\n  ┃\n  ┃  Build auto · DeepSeek V4.1 Flash OpenCode Go · high\n  ╹▀▀▀▀"
	composerOnItsModel      = "  ┃\n  ┃  Ask anything…\n  ┃\n  ┃  Build auto · glm-5.3-flash my-proxy\n  ╹▀▀▀▀"
)

// An opencode session on a provider shows the last model it used for a
// moment after its composer is up. Its launch prompt waits that out: typed
// then, it opens the session on that model, which the session's provider
// settings have disabled, and the first turn fails.
func TestALaunchPromptWaitsForTheSessionsProviderModel(t *testing.T) {
	m := buildModel(t)
	withShippedEngine(t, m)
	sess := spawnedSession(t, m, "opencode")
	sess.Provider = "my-proxy"
	sess.Model = "my-proxy/glm-5.3-flash"
	sess.AgentLaunchedAt = time.Now()
	if err := m.store.QueuePendingInput(sess.ID, "the task"); err != nil {
		t.Fatal(err)
	}
	sess.PendingInputs = []string{"the task"}

	send := func(pane string) (bool, bool) {
		t.Helper()
		sent, err := m.poller.maybeSendPendingInputWhenReady(sess, tmux.Capture{Text: pane, At: time.Now()}, status.Idle, true)
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.store.Get(sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sent, got.PendingInputClaimed
	}
	if sent, claimed := send(composerOnLastUsedModel); sent || claimed {
		t.Fatalf("launch prompt went in on the last-used model: sent %v, claimed %v", sent, claimed)
	}
	if sent, claimed := send(composerOnItsModel); !sent || !claimed {
		t.Fatalf("launch prompt held on the session's own model: sent %v, claimed %v", sent, claimed)
	}

	// A row drawn some other way holds the input only for so long.
	sess.AgentLaunchedAt = time.Now().Add(-providerModelHold - time.Second)
	if m.poller.modelUnsettled(sess, composerOnLastUsedModel) {
		t.Fatal("input stayed held past providerModelHold")
	}
}

func TestOnlyASessionOnAProviderWaitsForItsModel(t *testing.T) {
	m := buildModel(t)
	withShippedEngine(t, m)
	for _, sess := range []store.Session{
		{Tool: "opencode", Model: "glm-5.3-flash", CreatedAt: time.Now()},
		{Tool: "opencode", Provider: "my-proxy", CreatedAt: time.Now()},
		{Tool: "claude", Provider: "my-proxy", Model: "my-proxy/claude-haiku-5-5", CreatedAt: time.Now()},
	} {
		if m.poller.modelUnsettled(sess, composerOnLastUsedModel) {
			t.Errorf("held %+v", sess)
		}
	}
}

// withShippedEngine reads panes with the shipped tool blocks, whose opencode
// block carries the provider_model_line under test.
func withShippedEngine(t *testing.T, m *Model) {
	t.Helper()
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := status.NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.poller.engine = engine
}
