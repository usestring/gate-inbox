// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
)

// placingModel is a model with one worker to place launches on, locally
// saturated so placement picks the worker whenever it answers at all.
// options is the fake worker's launch-options answer; "" is a worker
// that never answers, so the launch stays here.
func placingModel(t *testing.T, options string) (*Model, string) {
	t.Helper()
	m := buildModel(t)
	m.autoPlacement = true
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	m.cfg.Hosts = map[string]config.Host{"worker": {SSH: "worker", LaunchTokenFile: "worker-token"}}
	m.snap.CPUOK, m.snap.CPUPercent = true, 95
	requestFile := fakeAutoHost(t, m.hooks.ConfigDir(), options, "")
	return m, requestFile
}

// submitToPlacing opens the box on tool and submits it, holding the
// placement command unrun: the state a launch is in while the workers
// are being asked.
func submitToPlacing(t *testing.T, m *Model, tool string) func() (msg any) {
	t.Helper()
	m.openAgentPick()
	m.setAgentPick(tool)
	_, place := m.submitAgentPick()
	if place == nil || m.mode != modePlacing {
		t.Fatalf("submit held %v autoRouting=%v, want the holding box waiting on placement (err %q)", m.mode, m.autoRouting, m.errBar.text)
	}
	return func() any { return place() }
}

func typeText(t *testing.T, m *Model, s string) {
	t.Helper()
	for _, r := range s {
		pressKey(t, m, key(string(r)))
	}
}

// A prompt typed into the holding box while placement is being asked
// rides the local launch: the agent meets it as its first message.
func TestTheHoldingBoxPromptRidesALocalLaunch(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	typeText(t, m, "do the thing")
	pressKey(t, m, enterKey())
	if m.mode != modePlacing || len(m.sessionRows()) != 0 {
		t.Fatalf("enter before placement answered started mode=%v rows=%d, want the box still holding", m.mode, len(m.sessionRows()))
	}

	// Placement answering fires the launch in a background command:
	// land it before looking for the row.
	_, cmd := m.update(place())
	if cmd != nil {
		m.applyCmd(t, cmd)
	}
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the launch placement settled (err %q)", len(rows), m.errBar.text)
	}
	stored, err := m.store.Get(rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored.LaunchPrompt, "do the thing") {
		t.Fatalf("launch prompt = %q, want the holding box's text", stored.LaunchPrompt)
	}
}

// Placement answering while the box is still being typed into does not
// fire the launch under the operator's fingers: the box keeps the
// decision, says where the session will start, and Enter starts it with
// the finished prompt.
func TestTheHoldingBoxWaitsForEnterWhenPlacementAnswersMidTyping(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	typeText(t, m, "hold on")
	_, _ = m.update(place())
	if m.mode != modePlacing || m.placing.fire == nil || len(m.sessionRows()) != 0 {
		t.Fatalf("placement answering mid-typing: mode=%v decided=%v rows=%d, want the decision held in the box", m.mode, m.placing.fire != nil, len(m.sessionRows()))
	}
	if !strings.Contains(m.placing.status, "starting here") {
		t.Fatalf("holding status = %q, want where the session will start", m.placing.status)
	}

	pressKey(t, m, enterKey())
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the held launch started on enter (err %q)", len(rows), m.errBar.text)
	}
	stored, err := m.store.Get(rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored.LaunchPrompt, "hold on") {
		t.Fatalf("launch prompt = %q, want the finished box text", stored.LaunchPrompt)
	}
}

// Esc in the holding box cancels the launch: the late placement answer
// is dropped rather than fired behind the operator's back.
func TestTheHoldingBoxEscCancelsTheLaunch(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	typeText(t, m, "never mind")
	pressKey(t, m, key("esc"))
	if m.mode != modeList {
		t.Fatalf("esc left mode=%v, want the list back", m.mode)
	}

	_, _ = m.update(place())
	if len(m.sessionRows()) != 0 || m.autoRouting {
		t.Fatalf("a cancelled launch fired anyway: rows=%d routing=%v", len(m.sessionRows()), m.autoRouting)
	}
}

// A prompt typed in the holding box rides a launch placement sends to a
// worker, in the launch request itself.
func TestTheHoldingBoxPromptRidesAWorkerLaunch(t *testing.T) {
	m, requestFile := placingModel(t, `{"tools":["claude-hooked"],"live_agents":2,"cpu_percent":30}`)
	place := submitToPlacing(t, m, "claude-hooked")

	typeText(t, m, "remote task")
	pressKey(t, m, enterKey())
	_, launch := m.update(place())
	if launch == nil {
		t.Fatalf("placement picked no worker (mode=%v, err %q)", m.mode, m.errBar.text)
	}

	_, _ = m.update(launch())
	if m.mode != modeRemoteSessions || len(m.sessionRows()) != 0 {
		t.Fatalf("after the worker's launch: mode=%v here=%d, want the remote session shown", m.mode, len(m.sessionRows()))
	}
	body, err := os.ReadFile(requestFile)
	if err != nil {
		t.Fatal(err)
	}
	var request sessioncmd.HostLaunchRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	if request.Tool != "claude-hooked" || request.Prompt != "remote task" {
		t.Fatalf("worker launch request = %+v, want the holding box's prompt to ride it", request)
	}
}

// The holding box draws its state: what is being asked, the prompt
// being typed, and where the session will start once placement answers.
func TestTheHoldingBoxDrawsItsPromptAndDecision(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	typeText(t, m, "draw me")
	view := m.View().Content
	if !strings.Contains(view, "asking the workers") || !strings.Contains(view, "draw me") {
		t.Fatalf("holding view before placement:\n%s", view)
	}

	_, _ = m.update(place())
	view = m.View().Content
	if !strings.Contains(view, "starting here") || !strings.Contains(view, "draw me") {
		t.Fatalf("holding view after placement:\n%s", view)
	}
}

// Text typed while the launch itself runs in the background is not
// lost to the list: the box stays up in its starting state, and the
// text pushes into the session as a queued operator message when the
// pane lands.
func TestTheHoldingBoxTypingDuringTheStartPushesOnLanding(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	pressKey(t, m, enterKey())
	_, cmd := m.update(place())
	if cmd == nil || m.mode != modePlacing || !m.placing.starting {
		t.Fatalf("placement answering started mode=%v starting=%v cmd=%v, want the box holding over the running launch", m.mode, m.placing.starting, cmd != nil)
	}

	typeText(t, m, "follow up")
	pressKey(t, m, enterKey())
	m.applyCmd(t, cmd)

	if m.mode != modeFocus {
		t.Fatalf("landing opened %v, want focus in the new session (err %q)", m.mode, m.errBar.text)
	}
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d, want the launched one", len(rows))
	}
	msgs, err := m.store.Inbox(rows[0].ID, store.InboxFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, msg := range msgs {
		if strings.Contains(msg.Body, "follow up") {
			found = true
		}
	}
	if !found {
		t.Fatalf("inbox = %+v, want the text typed during the start queued for the session", msgs)
	}
}

// Esc while the launch runs in the background leaves the session in
// the list when it lands, unfocused: the box it was typed into is
// gone, but the launch it asked for still happened.
func TestTheHoldingBoxEscDuringTheStartLeavesTheSessionInTheList(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	pressKey(t, m, enterKey())
	_, cmd := m.update(place())
	if cmd == nil || !m.placing.starting {
		t.Fatalf("placement answering started starting=%v cmd=%v, want the launch running under the box", m.placing.starting, cmd != nil)
	}
	pressKey(t, m, key("esc"))
	if m.mode != modeList {
		t.Fatalf("esc during the start left mode=%v, want the list back", m.mode)
	}

	m.applyCmd(t, cmd)
	if m.mode != modeList {
		t.Fatalf("landing after esc opened %v, want the list left alone", m.mode)
	}
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 {
		t.Fatalf("sessions = %d, want the launched row in the list (err %q)", len(rows), m.errBar.text)
	}
}

// A holding box nobody types in fires the moment placement answers, as
// the launch always did: promptless, focused, no extra key.
func TestTheHoldingBoxFiresAtOnceWhenNothingIsTyped(t *testing.T) {
	m, _ := placingModel(t, "")
	place := submitToPlacing(t, m, "claude-hooked")

	_, cmd := m.update(place())
	if cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.mode != modeFocus {
		t.Fatalf("untouched box landed on %v, want focus in the new session (err %q)", m.mode, m.errBar.text)
	}
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 {
		t.Fatalf("sessions = %d, want the one placement started", len(rows))
	}
}
