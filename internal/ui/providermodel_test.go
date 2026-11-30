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

}

// The hold runs from the first frame with a composer, not from the launch:
// a cold start that takes longer than the hold to draw one (a CLI installing
// its provider package) still waits for the model. Once the composer has
// been up for the whole hold, input goes in, and that is reported once.
func TestTheModelHoldRunsFromTheComposer(t *testing.T) {
	m := buildModel(t)
	withShippedEngine(t, m)
	sess := spawnedSession(t, m, "opencode")
	sess.Provider = "my-proxy"
	sess.Model = "my-proxy/glm-5.3-flash"
	sess.AgentLaunchedAt = time.Now().Add(-10 * providerModelHold)

	if m.poller.modelUnsettled(sess, "  Installing @ai-sdk/openai-compatible...") {
		t.Fatal("a pane with no composer started the hold")
	}
	if !m.poller.modelUnsettled(sess, composerOnLastUsedModel) {
		t.Fatal("a cold start's first composer, on the last-used model, let input through")
	}
	got, ok := m.poller.composerUp.Load(launchKey(sess))
	if !ok {
		t.Fatal("the first composer was not recorded")
	}
	seen := got.(*composerSeen)
	backdated := &composerSeen{at: seen.at.Add(-providerModelHold - time.Second)}
	m.poller.composerUp.Store(launchKey(sess), backdated)
	if m.poller.modelUnsettled(sess, composerOnLastUsedModel) {
		t.Fatal("input stayed held past providerModelHold")
	}
	if !backdated.warned.Load() {
		t.Fatal("the hold ran out unreported")
	}
	// A relaunch is a new hold, and the old launch's entry goes with the
	// next pass, as every entry does once its session has ended.
	old := launchKey(sess)
	sess.AgentLaunchedAt = time.Now()
	if !m.poller.modelUnsettled(sess, composerOnLastUsedModel) {
		t.Fatal("a relaunch inherited the last launch's expired hold")
	}
	m.poller.forgetVanished([]store.Session{sess})
	if _, kept := m.poller.composerUp.Load(old); kept {
		t.Fatal("the relaunched session's old hold was kept")
	}
	if _, kept := m.poller.composerUp.Load(launchKey(sess)); !kept {
		t.Fatal("the running launch's hold was dropped")
	}
	m.poller.forgetVanished(nil)
	if _, kept := m.poller.composerUp.Load(launchKey(sess)); kept {
		t.Fatal("an ended session's hold was kept")
	}
}

// A queued message waits for the model too: typed into the composer before
// it settles, it would open the session on the last-used model just as the
// launch prompt would.
func TestAQueuedMessageWaitsForTheSessionsProviderModel(t *testing.T) {
	m := buildModel(t)
	withShippedEngine(t, m)
	sess := spawnedSession(t, m, "opencode")
	sess.Provider = "my-proxy"
	sess.Model = "my-proxy/glm-5.3-flash"
	sess.AgentLaunchedAt = time.Now()
	queueMessage(t, m, sess.ID, "queued task")
	heads, err := m.store.HeadMessages()
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(pane string) bool {
		t.Helper()
		sent, err := m.poller.deliverInboxHead(sess, heads, tmux.Capture{Text: pane, At: time.Now()}, status.Idle, true)
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	if deliver(composerOnLastUsedModel) {
		t.Fatal("the queued message went in on the last-used model")
	}
	if !deliver(composerOnItsModel) {
		t.Fatal("the queued message was held on the session's own model")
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
