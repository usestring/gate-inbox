package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// takeoverPassNow runs one background pass to the end, its off-loop reads
// included, and says what it did.
func (m *Model) takeoverPassNow(t *testing.T) takeoverResult {
	t.Helper()
	cmd := m.takeoverPass(false)
	if cmd == nil {
		return takeoverResult{owed: len(m.takeover.pending)}
	}
	msg, ok := cmd().(takeoverScannedMsg)
	if !ok {
		t.Fatalf("the pass's command answered %T, want its reads", msg)
	}
	m.takeover.scanning = nil
	return m.applyTakeoverPlans(msg.plans)
}

// adoptPane puts a pane on a foreign server on the board the way the scan
// leaves it: a row carrying the pane's location and a driver resolving the
// id to it. The row starts in the status given.
func adoptForeignPane(t *testing.T, m *Model, id, name, state string) (socket, pane string) {
	t.Helper()
	socket, pane = uiForeignServer(t, "cat")
	if err := m.store.CreateSession(store.Session{
		ID: id, Name: name, Tool: "claude", Cwd: t.TempDir(),
		Status: state, CreatedAt: time.Now(), LastStatusAt: time.Now(),
		TmuxSocket: socket, TmuxPaneID: pane,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := m.tmux.Adopt(id, tmux.Target{Socket: socket, Name: pane}); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	return socket, pane
}

// setStatus pins a row's status in the store and on the model, the way a
// poll pass that read the screen would have.
func setStatus(t *testing.T, m *Model, id, state string) {
	t.Helper()
	if err := m.store.UpdateStatus(id, state); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	for i := range m.sessions {
		if m.sessions[i].ID == id {
			m.sessions[i].Status = state
		}
	}
}

// A real startup takes an adopted pane over without asking: no card, the idle
// pane ended in its own window and back as a board session, and the line on
// the status bar says so.
func TestAnAdoptedPaneIsTakenOverAtStartupWithoutAsking(t *testing.T) {
	m := buildModel(t)
	setMode(t, m, outsidePanesSetting, paneRelaunch)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	m.restoreArmed = true
	m.adoptFirstDone = true

	m.applyCmd(t, nil)
	if m.mode != modeList {
		t.Fatalf("mode = %v, want the list: panes are not asked about", m.mode)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the idle adopted pane is still up in its own window")
	}
	if got, _ := m.store.Get("borrowed"); got.TmuxPaneID != "" || !m.tmux.Exists("borrowed") {
		t.Fatalf("the pane is not a board session now: %+v", got)
	}
	if !strings.Contains(m.errBar.text, "took over 1 adopted session") {
		t.Fatalf("status = %q, want the takeover reported", m.errBar.text)
	}
}

func TestAutoTakeoverWaitsForAnAttachedTmuxClient(t *testing.T) {
	m := buildModel(t)
	setMode(t, m, outsidePanesSetting, paneRelaunch)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	terminal := tmuxtest.Socket(t, "takeoverterminal")
	tmuxOnSocket(terminal, "kill-server").Run()
	t.Cleanup(func() { tmuxOnSocket(terminal, "kill-server").Run() })
	command := "tmux -L " + socket + " attach-session -t user"
	if out, err := tmuxOnSocket(terminal, "new-session", "-d", "-s", "terminal", "-x", "80", "-y", "24", command).CombinedOutput(); err != nil {
		t.Fatalf("attach foreign client: %v: %s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		attached, err := m.tmux.PaneState("borrowed", "#{session_attached}")
		if err == nil && strings.TrimSpace(attached) == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("foreign client did not attach: %q, %v", attached, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.applyCmd(t, nil)
	setStatus(t, m, "borrowed", status.Idle)
	m.restoreArmed = true
	m.adoptFirstDone = true
	if result := m.takeoverPassNow(t); result.taken != 0 || result.owed != 1 {
		t.Fatalf("attached pane was taken: %+v", result)
	}
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("attached pane was ended")
	}
	if err := tmuxOnSocket(terminal, "kill-server").Run(); err != nil {
		t.Fatalf("detach foreign client: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		result := m.takeoverPassNow(t)
		if result.taken == 1 && result.owed == 0 {
			break
		}
		if time.Now().After(deadline) || len(result.failed) > 0 {
			t.Fatalf("detached idle pane was not taken: %+v", result)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A model built without Init takes nothing on its own: a test board, or a
// headless one.
func TestAdoptedPanesAreNotTakenOverUnlessArmed(t *testing.T) {
	m := buildModel(t)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	m.applyCmd(t, nil)
	if m.mode != modeList || !foreignPaneAlive(t, socket, pane) {
		t.Fatalf("an unarmed model acted on the pane, mode = %v", m.mode)
	}
}

// A pane busy at startup is left alone until it rests, and a pane adopted
// later in the run is taken the same way, with no answer from anybody.
func TestAutoTakeoverWaitsForBusyPanesAndCoversLaterOnes(t *testing.T) {
	m := buildModel(t)
	m.adoptFirstDone = true
	setMode(t, m, outsidePanesSetting, paneRelaunch)
	// Each refresh reads the panes' screens, so it runs disarmed and the
	// status the test means is pinned before the armed pass.
	refresh := func(id, state string) {
		m.restoreArmed = false
		m.applyCmd(t, nil)
		setStatus(t, m, id, state)
		m.restoreArmed = true
	}
	socket, pane := adoptForeignPane(t, m, "busy", "busy", status.Working)
	refresh("busy", status.Working)
	if result := m.takeoverPassNow(t); result.taken != 0 || result.owed != 1 {
		t.Fatalf("a working pane was taken: %+v", result)
	}
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("a working pane was ended")
	}
	setStatus(t, m, "busy", status.Idle)
	if result := m.takeoverPassNow(t); result.taken != 1 || result.owed != 0 {
		t.Fatalf("the busy pane was not taken once idle: %+v", result)
	}
	if foreignPaneAlive(t, socket, pane) || !m.tmux.Exists("busy") {
		t.Fatal("the pane that went idle is not a board session")
	}

	// A pane the scan brings in later is taken the same way, unasked.
	socket, pane = adoptForeignPane(t, m, "late", "late", status.Idle)
	refresh("late", status.Idle)
	if result := m.takeoverPassNow(t); result.taken != 1 {
		t.Fatalf("a pane adopted later in the run was not taken: %+v", result)
	}
	if foreignPaneAlive(t, socket, pane) || !m.tmux.Exists("late") {
		t.Fatal("the late pane is not a board session")
	}
}

// Keeping panes as they are is still a setting, and then nothing is taken
// until O asks for it.
func TestKeepAsIsSettingLeavesPanesForO(t *testing.T) {
	m := buildModel(t)
	m.restoreArmed = true
	m.adoptFirstDone = true
	setMode(t, m, outsidePanesSetting, paneAdopt)
	socket, pane := adoptForeignPane(t, m, "kept", "kept", status.Idle)
	m.applyCmd(t, nil)
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("keep as-is should leave the pane where it is")
	}
	bindTestKey(t, m, keymap.TakeOver, "O")
	pressKey(t, m, key("O"))
	if foreignPaneAlive(t, socket, pane) || !m.tmux.Exists("kept") {
		t.Fatal("O should take the kept pane over")
	}
}

// O ends the idle pane in its own window and brings the row back as a gi_
// session the manager owns, on the same id, name and directory.
func TestTakeoverRestartsAnIdlePaneAsAManagedSession(t *testing.T) {
	m := buildModel(t)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	m.applyCmd(t, nil)

	bindTestKey(t, m, keymap.TakeOver, "O")
	pressKey(t, m, key("O"))
	if m.mode != modeList {
		t.Fatalf("O opened %v, want the pass to run without a card", m.mode)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the adopted pane is still up in its own window")
	}
	got, err := m.store.Get("borrowed")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TmuxPaneID != "" || got.TmuxSocket != "" {
		t.Fatalf("row still adopted after the takeover: socket %q pane %q", got.TmuxSocket, got.TmuxPaneID)
	}
	if got.Name != "borrowed" {
		t.Fatalf("takeover renamed the row to %q", got.Name)
	}
	if _, adopted := m.tmux.AdoptedTarget("borrowed"); adopted {
		t.Fatal("the driver still resolves the id to the foreign pane")
	}
	if !m.tmux.Exists("borrowed") {
		t.Fatal("no managed session came up under the row's id")
	}
	if !strings.Contains(m.errBar.text, "took over 1 adopted session") || !m.errBar.worked() {
		t.Fatalf("status = %q, want the takeover reported as done", m.errBar.text)
	}
	if len(m.takeover.pending) != 0 {
		t.Fatalf("nothing should be owed after the only pane moved, pending = %v", m.takeover.pending)
	}
}

// A busy pane is not restarted on O: it is owed, and the refresh that first
// finds it idle is what takes it.
func TestTakeoverWaitsForABusyPaneToGoIdle(t *testing.T) {
	m := buildModel(t)
	socket, pane := adoptForeignPane(t, m, "busy", "busy", status.Working)
	m.applyCmd(t, nil)
	setStatus(t, m, "busy", status.Working)

	bindTestKey(t, m, keymap.TakeOver, "O")
	pressKey(t, m, key("O"))
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("a working pane was ended by O")
	}
	if !m.takeover.pending["busy"] {
		t.Fatal("the busy pane is not owed to the background pass")
	}
	if !strings.Contains(m.errBar.text, "1 waits until its pane is idle and unattended") {
		t.Fatalf("status = %q, want the owed count", m.errBar.text)
	}

	// Still working on the next pass: nothing moves.
	setStatus(t, m, "busy", status.Working)
	if result := m.takeoverPassNow(t); result.taken != 0 || result.owed != 1 {
		t.Fatalf("a working pane was taken: %+v", result)
	}
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("the working pane was ended by a pass")
	}

	setStatus(t, m, "busy", status.Idle)
	if result := m.takeoverPassNow(t); result.taken != 1 || result.owed != 0 {
		t.Fatalf("the idle pane was not taken: %+v", result)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the pane is still up in its own window after going idle")
	}
	if !m.tmux.Exists("busy") {
		t.Fatal("no managed session came up for the pane that went idle")
	}
}

// A tool that resumes by id needs one: without it the relaunch would land on
// the directory's most recent conversation, so the pane is left alone and
// the row says why.
func TestTakeoverLeavesAPaneWhoseConversationCannotBeRead(t *testing.T) {
	m := buildModel(t)
	tool := m.cfg.Tools["claude"]
	tool.ResumeByIDCommand = "cat {id}"
	m.cfg.Tools["claude"] = tool
	socket, pane := adoptForeignPane(t, m, "unread", "unread", status.Idle)
	m.applyCmd(t, nil)

	bindTestKey(t, m, keymap.TakeOver, "O")
	pressKey(t, m, key("O"))
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("a pane with no readable conversation was ended")
	}
	got, _ := m.store.Get("unread")
	if got.TmuxPaneID == "" {
		t.Fatal("the row was promoted without a conversation to resume")
	}
	if !strings.Contains(m.errBar.text, "no conversation id") {
		t.Fatalf("status = %q, want the reason the pane was left", m.errBar.text)
	}
	if m.takeover.pending["unread"] {
		t.Fatal("a refused pane must not be retried on every pass")
	}
	// Armed, the automatic pass does not queue it again either.
	m.restoreArmed = true
	m.takeoverPassNow(t)
	if m.takeover.pending["unread"] || !foreignPaneAlive(t, socket, pane) {
		t.Fatal("the automatic pass retried a pane the takeover refused")
	}
}

func TestTakeoverKeyWithNothingAdoptedSaysSo(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "own", t.TempDir(), "")
	m.applyCmd(t, nil)
	bindTestKey(t, m, keymap.TakeOver, "O")
	pressKey(t, m, key("O"))
	if m.mode != modeList || !strings.Contains(m.errBar.text, "no adopted panes") {
		t.Fatalf("mode = %v status = %q", m.mode, m.errBar.text)
	}
}

// A pane started with its prompt on the command line is filed idle before
// any poll reads its screen. Taking it over then would kill its first
// request, and the resumed conversation would sit at its prompt with that
// request unanswered, so the pass waits for the transcript to close the turn.
func TestTakeoverWaitsForAnOpenTurnInTheTranscript(t *testing.T) {
	m := buildModel(t)
	claudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	transcript := filepath.Join(claudeHome, "projects", "-work", "conv-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	prompt := `{"type":"user","message":{"role":"user","content":"Use the advance-goals skill for scoped goal x."}}` + "\n"
	if err := os.WriteFile(transcript, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	socket, pane := uiForeignServer(t, "cat")
	if err := m.store.CreateSession(store.Session{
		ID: "launched", Name: "launched", Tool: "claude", Cwd: t.TempDir(),
		Status: status.Idle, CreatedAt: time.Now(), LastStatusAt: time.Now(),
		TmuxSocket: socket, TmuxPaneID: pane, AgentSessionID: "conv-1",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := m.tmux.Adopt("launched", tmux.Target{Socket: socket, Name: pane}); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	m.applyCmd(t, nil)
	m.oweTakeover("launched")

	if result := m.takeoverPassNow(t); result.taken != 0 || result.owed != 1 || len(result.failed) != 0 {
		t.Fatalf("a pane with an unanswered prompt was taken: %+v", result)
	}
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("the pane was ended while its first request was in flight")
	}

	reply := `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(prompt+reply), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := m.takeoverPassNow(t); result.taken != 1 || result.owed != 0 {
		t.Fatalf("the pane was not taken once its turn closed: %+v", result)
	}
	if foreignPaneAlive(t, socket, pane) {
		t.Fatal("the pane is still up after its turn closed")
	}
}

// The refresh handler only decides: it hands the takeover's pane reads and
// the hook sync's process walk to commands and returns with the idle pane
// still up. Those commands, run off the loop, do the reads, and the pane is
// taken over and marked when their answers come back.
func TestARefreshLeavesTheAdoptedPaneWorkToItsCommands(t *testing.T) {
	m := buildModel(t)
	setMode(t, m, outsidePanesSetting, paneRelaunch)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	m.restoreArmed = true
	m.adoptFirstDone = true
	walks := 0
	read := readProcTable
	readProcTable = func() *adopt.ProcTable { walks++; return read() }
	t.Cleanup(func() { readProcTable = read })

	updated, _ := m.Update(m.refreshCmd()())
	*m = *updated.(*Model)
	if walks != 0 {
		t.Fatalf("the refresh walked the process table %d times on the loop", walks)
	}
	if m.takeover.scanning == nil || m.adoptedHooks.running == nil {
		t.Fatalf("the refresh started no off-loop work: scan %v, sync %v", m.takeover.scanning, m.adoptedHooks.running)
	}
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("the refresh ended the adopted pane on the loop")
	}
	if got, _ := m.store.Get("borrowed"); got.TmuxPaneID == "" {
		t.Fatal("the refresh promoted the row on the loop")
	}

	m.settleAdopted(t)
	if walks == 0 {
		t.Fatal("the commands never read the process table")
	}
	if foreignPaneAlive(t, socket, pane) || !m.tmux.Exists("borrowed") {
		t.Fatal("the scan's answer did not take the idle pane over")
	}
	if m.takeover.scanning != nil || m.adoptedHooks.running != nil {
		t.Fatalf("work still in flight after it settled: scan %v, sync %v", m.takeover.scanning, m.adoptedHooks.running)
	}
}

// A scan's reads can be stale when they land. A row that went busy
// meanwhile stays up and owed; one archived meanwhile stays up and is owed
// nothing.
func TestATakeoverScanActsOnlyOnRowsStillIdle(t *testing.T) {
	m := buildModel(t)
	setMode(t, m, outsidePanesSetting, paneRelaunch)
	socket, pane := adoptForeignPane(t, m, "borrowed", "borrowed", status.Idle)
	m.applyCmd(t, nil)
	setStatus(t, m, "borrowed", status.Idle)
	m.restoreArmed = true
	m.adoptFirstDone = true

	scanned := func() tea.Msg {
		t.Helper()
		cmd := m.takeoverPass(false)
		if cmd == nil {
			t.Fatal("no scan started for an idle owed pane")
		}
		return cmd()
	}
	answer := scanned()
	setStatus(t, m, "borrowed", status.Working)
	updated, _ := m.Update(answer)
	*m = *updated.(*Model)
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("a pane that went busy while it was read was ended")
	}
	if !m.takeover.pending["borrowed"] || m.takeover.scanning != nil {
		t.Fatalf("the busy pane should stay owed with no scan out: pending %v", m.takeover.pending)
	}

	setStatus(t, m, "borrowed", status.Idle)
	answer = scanned()
	for i := range m.sessions {
		if m.sessions[i].ID == "borrowed" {
			m.sessions[i].Archived = true
		}
	}
	updated, _ = m.Update(answer)
	*m = *updated.(*Model)
	if !foreignPaneAlive(t, socket, pane) {
		t.Fatal("a pane archived while it was read was ended")
	}
	if m.takeover.pending["borrowed"] {
		t.Fatal("an archived row is still owed a takeover")
	}
}
