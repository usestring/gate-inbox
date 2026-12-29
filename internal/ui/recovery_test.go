// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestRecoveryAfterBoardRestart(t *testing.T) {
	now := time.Now()
	paused := store.Session{ID: "report", Name: "Weekly report", Tool: "claude", Status: status.Working,
		CreatedAt: now.Add(-time.Hour), LastStatusAt: now.Add(-12 * time.Minute), AgentSessionID: "report-conversation"}
	live := store.Session{ID: "catalog", Name: "Catalog update", Tool: "codex", Status: status.Idle,
		CreatedAt: now.Add(-time.Hour), AgentSessionID: "catalog-conversation"}
	model := &Model{recovery: recoveryView{poll: recoveryPoll{
		startup: map[string]store.Session{paused.ID: paused, live.ID: live},
		live:    map[string]recoveryObservation{},
	}}}
	paused.Status, paused.LastStatusAt = status.Dead, now
	model.sessions = []store.Session{paused, live}
	model.recordStartupRecovery(endLedger{}, nil)
	model.recovery.poll.live[live.ID] = recoveryObservation{
		tool: live.Tool, conversation: live.AgentSessionID, state: status.Idle, launch: live.LaunchTime(),
	}
	if got := model.recoveryFor(paused); got.state != "Paused · no live session" || got.progress.LastStatusAt.Equal(now) {
		t.Fatalf("lost row: %+v", got)
	}
	if got := model.recoveryFor(live); got.state != "Still running" {
		t.Fatalf("surviving row: %+v", got)
	}

	live.AgentLaunchedAt = now
	if got := model.recoveryFor(live); got.state != "Live session unverified" {
		t.Fatalf("relaunch with stale evidence: %+v", got)
	}
	obs := recoveryObservation{tool: live.Tool, conversation: live.AgentSessionID, state: status.Idle, launch: now}
	model.recovery.poll.live[live.ID] = obs
	if got := model.recoveryFor(live); got.state != "Live · resume unconfirmed" {
		t.Fatalf("same conversation without progress: %+v", got)
	}
	obs.state, obs.progressAt = status.Working, now.Add(time.Second)
	model.recovery.poll.live[live.ID] = obs
	if got := model.recoveryFor(live); got.state != "Resumed" {
		t.Fatalf("working on the original conversation: %+v", got)
	}

	live.AgentSessionID = "different-conversation"
	obs.conversation = live.AgentSessionID
	model.recovery.poll.live[live.ID] = obs
	if got := model.recoveryFor(live); got.state != "Live · continuation unverified" {
		t.Fatalf("different conversation: %+v", got)
	}
}

func TestRecoveryAcrossManualMigration(t *testing.T) {
	now := time.Now()
	tracker := store.Session{ID: "tracker", Name: "Release coordinator"}
	source := store.Session{ID: "source", Name: "Schema review", MigrationID: "source", Status: status.Finished,
		ParentID: tracker.ID, SpawnedBy: tracker.ID, LastStatusAt: now.Add(-20 * time.Minute)}
	dest := store.Session{ID: "destination", Name: "Schema review on Codex", Tool: "codex", MigrationID: source.ID,
		Status: status.Starting, CreatedAt: now, ParentID: tracker.ID, SpawnedBy: tracker.ID,
		AgentSessionID: "review-conversation"}
	model := &Model{sessions: []store.Session{tracker, source, dest}}
	model.recovery.poll.live = map[string]recoveryObservation{}

	got := model.recoveryFor(dest)
	if got.state != "Destination unverified" || got.owner.ID != source.ID || got.progress.ID != source.ID {
		t.Fatalf("new migration: %+v", got)
	}
	obs := recoveryObservation{tool: dest.Tool, conversation: dest.AgentSessionID, state: status.Idle, launch: now}
	model.recovery.poll.live[dest.ID] = obs
	dest.Status = status.Idle
	got = model.recoveryFor(dest)
	if got.state != "Destination live · awaiting progress" || got.owner.ID != source.ID {
		t.Fatalf("idle destination: %+v", got)
	}
	model.recoveryExpanded = true
	if lines := ansi.Strip(strings.Join(model.recoveryLines(dest, 80), "\n")); !strings.Contains(lines, "tracked by Release coordinator") {
		t.Fatalf("source custody missing:\n%s", lines)
	}
	model.recoveryExpanded = false
	dest.Status = status.Dead
	if got := model.recoveryFor(dest); got.state != "Destination missing" {
		t.Fatalf("missing destination: %+v", got)
	}

	source.Archived, source.ReplacedBy = true, dest.ID
	dest.Status = status.Working
	model.sessions = []store.Session{tracker, dest}
	model.recovery.poll.source = source
	obs.state, obs.progressAt = status.Working, now.Add(time.Second)
	model.recovery.poll.live[dest.ID] = obs
	got = model.recoveryFor(dest)
	if got.state != "Resumed in "+dest.Name || got.owner.ID != dest.ID || !got.source.Archived {
		t.Fatalf("archived source and verified destination: %+v", got)
	}
	delete(model.recovery.poll.live, dest.ID)
	if got := model.recoveryFor(dest); got.state != "Destination unverified" || got.owner.ID != dest.ID {
		t.Fatalf("stored custody without live evidence: %+v", got)
	}
}

const recoveryTrustPane = ` Trust this folder?
 ❯ No, exit
   Yes, I trust this folder

 Enter to confirm · Esc to cancel
`

func TestRecoveryApprovalRequiresLiveDialog(t *testing.T) {
	now := time.Now()
	tracker := store.Session{ID: "tracker", Name: "Release coordinator"}
	source := store.Session{ID: "source", Name: "Schema review", MigrationID: "source", Status: status.Finished}
	dest := store.Session{ID: "destination", Name: "Schema review continuation", Tool: "claude", MigrationID: source.ID,
		Status: status.Waiting, CreatedAt: now.Add(-time.Minute), AgentSessionID: "review-conversation",
		ParentID: tracker.ID, SpawnedBy: tracker.ID}
	p := &poller{}
	var observation recoveryObservation
	p.observeRecovery(&observation, dest, status.Waiting, recoveryTrustPane, nil, now)
	model := &Model{sessions: []store.Session{tracker, source, dest}}
	model.recovery.poll.live = map[string]recoveryObservation{dest.ID: observation}
	got := model.recoveryFor(dest)
	if got.state != "Live destination · waiting for approval" || got.approval != "workspace-trust dialog in "+dest.Name ||
		got.next != "Review approval in "+dest.Name || got.owner.ID != source.ID {
		t.Fatalf("approval: %+v", got)
	}

	model.recovery.startup = map[string]store.Session{dest.ID: dest}
	dest.MigrationID = ""
	got = model.recoveryFor(dest)
	if got.state != "Live · waiting for approval" || got.approval == "" {
		t.Fatalf("startup approval: %+v", got)
	}
	dest.AgentLaunchedAt = now.Add(time.Second)
	got = model.recoveryFor(dest)
	if got.approval != "" {
		t.Fatalf("stale approval: %+v", got)
	}
	p.observeRecovery(&observation, dest, status.Idle, "Ready for input", nil, now.Add(2*time.Second))
	model.recovery.poll.live[dest.ID] = observation
	if got := model.recoveryFor(dest); got.approval != "" || got.state != "Live · resume unconfirmed" {
		t.Fatalf("cleared approval: %+v", got)
	}
}

func TestRecoveryRendersInBoardPreview(t *testing.T) {
	m := shotModel()
	sess, ok := m.selected()
	if !ok {
		t.Fatal("no session in synthetic board")
	}
	now := time.Now()
	sess.AgentSessionID = "synthetic-conversation"
	m.sessions[3] = sess
	m.rows[m.cursor].sess = sess
	m.recovery.startup = map[string]store.Session{sess.ID: sess}
	m.recovery.poll.live = map[string]recoveryObservation{
		sess.ID: {tool: sess.Tool, conversation: sess.AgentSessionID, state: status.Working,
			launch: sess.LaunchTime(), progressAt: now.Add(-40 * time.Second)},
	}
	frame := m.frame()
	for _, want := range []string{"Recovery · Board restart · Still running", "→ Open the session", "more"} {
		if !strings.Contains(ansi.Strip(frame), want) {
			t.Fatalf("compact board preview missing %q", want)
		}
	}
	if strings.Contains(ansi.Strip(frame), "Progress") {
		t.Fatal("compact board preview drew the full card")
	}
	m.toggleRecoveryExpanded()
	frame = m.frame()
	for _, want := range []string{"Recovery · Board restart · Still running", "Progress", "Next", "Open the session", "less"} {
		if !strings.Contains(ansi.Strip(frame), want) {
			t.Fatalf("expanded board preview missing %q", want)
		}
	}
	if dir := os.Getenv("GATE_INBOX_RECOVERY_SHOTS"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "restart.ansi"), []byte(frame), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoveryCardCompactsUnlessExpanded(t *testing.T) {
	now := time.Now()
	source := store.Session{ID: "source", Name: "Schema review", MigrationID: "source", Status: status.Finished,
		LastStatusAt: now.Add(-20 * time.Minute)}
	dest := store.Session{ID: "destination", Name: "Schema review on Codex", Tool: "codex", MigrationID: source.ID,
		Status: status.Dead, CreatedAt: now}
	model := &Model{sessions: []store.Session{source, dest}}
	model.recovery.poll.live = map[string]recoveryObservation{}

	compact := model.recoveryLines(dest, 120)
	text := ansi.Strip(strings.Join(compact, "\n"))
	if len(compact) != 3 || !strings.Contains(text, "Destination missing") ||
		!strings.Contains(text, "→ Check the destination or the saved source") || strings.Contains(text, "Owner") {
		t.Fatalf("compact card:\n%s", text)
	}

	model.recoveryExpanded = true
	text = ansi.Strip(strings.Join(model.recoveryLines(dest, 120), "\n"))
	if !strings.Contains(text, "Owner") || !strings.Contains(text, "Next") {
		t.Fatalf("expanded card:\n%s", text)
	}
	// The owner is the pane under the card: its name is already the pane's.
	if text = ansi.Strip(strings.Join(model.recoveryLines(source, 120), "\n")); strings.Contains(text, "Owner") {
		t.Fatalf("owner repeated for its own pane:\n%s", text)
	}
	if narrow := model.recoveryLines(dest, recoveryCardMinWidth-1); len(narrow) != 3 {
		t.Fatalf("narrow pane should stay compact: %q", narrow)
	}
}

func TestRecoveryClearsOnLiveSourceAfterDestinationFiled(t *testing.T) {
	source := store.Session{ID: "source", Name: "Router proxy", MigrationID: "source", Status: status.Working}
	dest := store.Session{ID: "destination", Name: "Router proxy on Codex", MigrationID: source.ID,
		Status: status.Dead, Archived: true}
	model := &Model{sessions: []store.Session{source, dest}}
	model.recovery.poll.live = map[string]recoveryObservation{}

	if got := model.recoveryFor(source); got.kind != "" {
		t.Fatalf("live source with its destination filed still shows recovery: %+v", got)
	}
	if lines := model.recoveryLines(source, 120); lines != nil {
		t.Fatalf("card drawn: %q", lines)
	}
	source.Status = status.Dead
	model.sessions[0] = source
	if got := model.recoveryFor(source); got.state != "Destination missing" {
		t.Fatalf("dead source with no destination should still flag it: %+v", got)
	}
}
