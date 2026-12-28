package ui

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// deadRows is a session per name in group, each in its own directory, whose
// pane is gone and whose row a refresh has marked dead.
func deadRows(t *testing.T, m *Model, group string, names ...string) []store.Session {
	t.Helper()
	for _, name := range names {
		createSession(t, m, name, t.TempDir(), group)
	}
	for _, name := range names {
		if err := m.tmux.Kill(sessionID(t, m, name)); err != nil {
			t.Fatalf("kill %s: %v", name, err)
		}
	}
	m.applyCmd(t, m.refreshCmd())
	sessions := make([]store.Session, len(names))
	for i, name := range names {
		sessions[i] = sessionNamed(t, m, name)
		if sessions[i].Status != status.Dead {
			t.Fatalf("%s is %s after its pane went, want dead", name, sessions[i].Status)
		}
	}
	return sessions
}

// drainBulk carries a bulk relaunch to its end the way the runtime does:
// each turn the queue answers goes back through Update, which launches it
// and asks for the next.
func (m *Model) drainBulk(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	for steps := 0; m.bulk != nil; steps++ {
		if cmd == nil || steps > 50 {
			t.Fatalf("bulk run stalled after %d steps; status %q", steps, m.errBar.text)
		}
		updated, next := m.Update(cmd())
		*m = *updated.(*Model)
		cmd = next
	}
}

// ask runs cmd off the test's goroutine, as the runtime runs a command off
// the event loop, and hands back its answer.
func ask(cmd tea.Cmd) <-chan tea.Msg {
	answered := make(chan tea.Msg, 1)
	go func() { answered <- cmd() }()
	return answered
}

func awaitAnswer(t *testing.T, answered <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-answered:
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("the relaunch queue never answered")
		return nil
	}
}

// turnQueue is a relaunch queue where a launch holds the queue until the
// test says it has reached its prompt.
type turnQueue struct {
	mu      sync.Mutex
	settled map[string]bool
}

func (q *turnQueue) settle(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.settled[id] = true
}

func (q *turnQueue) pacer(dir string) *launchpace.Pacer {
	return launchpace.New(dir, launchpace.Limits{MinGap: time.Nanosecond}, func(id string, _ time.Time) bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.settled[id]
	})
}

// A revive of many takes one turn in the relaunch queue per session: the
// next starts only once the last has reached its prompt, and each holds the
// queue alone while it starts.
func TestBulkReviveStartsOneSessionPerTurn(t *testing.T) {
	m := buildModel(t)
	m.cfg.Relaunch.ConfirmAbove = 5
	sessions := deadRows(t, m, "", "one", "two", "three")
	turns := &turnQueue{settled: map[string]bool{}}
	pacer := turns.pacer(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return pacer }

	_, cmd := m.reviveAllDead()
	if m.bulk == nil || cmd == nil {
		t.Fatalf("revive all of three started no paced run; status %q", m.errBar.text)
	}
	if got := liveCount(m, sessions); got != 0 {
		t.Fatalf("%d sessions started before the run had a turn", got)
	}
	if !strings.Contains(m.statusLine(), "reviving 1 of 3") {
		t.Fatalf("status = %q, want the run's progress", m.statusLine())
	}

	answered := ask(cmd)
	for turn := 1; ; turn++ {
		updated, next := m.Update(awaitAnswer(t, answered))
		*m = *updated.(*Model)
		if got := liveCount(m, sessions); got != turn {
			t.Fatalf("turn %d left %d sessions started", turn, got)
		}
		inFlight := queuedLaunches(t, m)
		if len(inFlight) != 1 {
			t.Fatalf("queue holds %v after turn %d, want only the launch just started", inFlight, turn)
		}
		if turn == len(sessions) {
			if next != nil || m.bulk != nil {
				t.Fatal("the run went on asking after its last session")
			}
			break
		}
		if next == nil {
			t.Fatalf("the run stopped after turn %d; status %q", turn, m.errBar.text)
		}
		answered = ask(next)
		select {
		case <-answered:
			t.Fatalf("turn %d was given while the launch before it was still starting", turn+1)
		case <-time.After(300 * time.Millisecond):
		}
		turns.settle(inFlight[0])
	}
	if !m.errBar.worked() || m.errBar.text != "revived 3" {
		t.Fatalf("status after a clean run = %q, want the count as an outcome", m.errBar.text)
	}
}

// Waiting for a turn takes nothing from the event loop, even while another
// process holds the queue's lock, and esc stops the run: what has not
// started stays as it is, and the turn that came too late goes back.
func TestBulkReviveWaitsOffTheEventLoopAndEscStopsIt(t *testing.T) {
	m := buildModel(t)
	m.cfg.Relaunch.ConfirmAbove = 5
	sessions := deadRows(t, m, "", "one", "two", "three")
	release := holdQueueLock(t, m.configDir())

	started := make(chan tea.Cmd, 1)
	go func() {
		_, cmd := m.reviveAllDead()
		started <- cmd
	}()
	var cmd tea.Cmd
	select {
	case cmd = <-started:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("starting the run waited on the queue's lock")
	}
	if cmd == nil {
		release()
		t.Fatalf("no turn was asked for; status %q", m.errBar.text)
	}
	answered := ask(cmd)
	select {
	case <-answered:
		release()
		t.Fatal("the queue answered while another process held its lock")
	case <-time.After(200 * time.Millisecond):
	}

	m.pressEsc()
	m.pressEsc()
	if m.bulk != nil {
		release()
		t.Fatal("esc twice left the run going")
	}
	if !strings.Contains(m.errBar.text, "stopped with 3 not started") {
		release()
		t.Fatalf("status after esc = %q", m.errBar.text)
	}

	release()
	updated, _ := m.Update(awaitAnswer(t, answered))
	*m = *updated.(*Model)
	if got := liveCount(m, sessions); got != 0 {
		t.Fatalf("%d sessions started after the run was stopped", got)
	}
	if got := queuedLaunches(t, m); len(got) != 0 {
		t.Fatalf("queue holds %v, want the stopped run's turn given back", got)
	}
}

// One launch that fails leaves the rest of the run to go, and the summary
// names it.
func TestBulkReviveCarriesOnPastAFailedLaunch(t *testing.T) {
	m := buildModel(t)
	m.cfg.Relaunch.ConfirmAbove = 5
	sessions := deadRows(t, m, "", "one", "two", "three")
	broken := sessions[1]
	if err := os.RemoveAll(broken.Cwd); err != nil {
		t.Fatal(err)
	}

	_, cmd := m.reviveAllDead()
	m.drainBulk(t, cmd)

	for _, sess := range sessions {
		if sess.ID != broken.ID && !m.tmux.Exists(sess.ID) {
			t.Fatalf("%s was not revived after another launch failed; status %q", sess.Name, m.errBar.text)
		}
	}
	if m.tmux.Exists(broken.ID) {
		t.Fatal("the session with no directory was started")
	}
	if !strings.Contains(m.errBar.text, "revived 2, 1 failed: two (working directory no longer exists") {
		t.Fatalf("status = %q, want the count and the failure by name", m.errBar.text)
	}
	if slices.Contains(queuedLaunches(t, m), broken.ID) {
		t.Fatal("the failed launch kept its turn in the queue")
	}
}

// Bringing back one session is the operator's own request and goes at once,
// whatever else holds the queue, from its row or from a group holding only
// it.
func TestReviveOneSessionGoesAtOnce(t *testing.T) {
	m := buildModel(t)
	queue := heldQueue(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return queue }
	seedGroups(t, m, "solo")
	sessions := deadRows(t, m, "", "alone")
	sessions = append(sessions, deadRows(t, m, "solo", "grouped")...)
	if _, _, err := queue.Try("elsewhere"); err != nil {
		t.Fatalf("Try: %v", err)
	}

	m.selectSessionRow(t, "alone")
	if m.reviveLanded(t); !m.tmux.Exists(sessions[0].ID) {
		t.Fatalf("a single revive waited; status %q", m.errBar.text)
	}
	m.selectGroupRow(t, "solo")
	if _, _ = m.reviveSelected(); !m.tmux.Exists(sessions[1].ID) {
		t.Fatalf("a group of one waited; status %q", m.errBar.text)
	}
	if m.bulk != nil {
		t.Fatal("a single revive left a run on the board")
	}
	want := []string{"elsewhere", sessions[0].ID, sessions[1].ID}
	if got := queuedLaunches(t, m); !slices.Equal(got, want) {
		t.Fatalf("queue holds %v, want %v: each revive entered behind the launch already there", got, want)
	}
}

// A key that would bring back more sessions than relaunch.confirm_above
// asks first, and only a y answers it: enter, or any other letter of a
// sentence typed while the board had the keys, leaves every session where it
// is.
func TestManyRelaunchesAskForAY(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, m *Model) []store.Session
		press func(m *Model) tea.Cmd
		label string
	}{
		{
			name: "group revive",
			setup: func(t *testing.T, m *Model) []store.Session {
				seedGroups(t, m, "urgent")
				return deadRows(t, m, "urgent", "one", "two", "three")
			},
			press: func(m *Model) tea.Cmd {
				for i, r := range m.rows {
					if r.isGroup && r.group == "urgent" {
						m.cursor = i
					}
				}
				_, cmd := m.reviveSelected()
				return cmd
			},
			label: "revive 3 sessions in urgent?",
		},
		{
			name:  "revive all",
			setup: func(t *testing.T, m *Model) []store.Session { return deadRows(t, m, "", "one", "two", "three") },
			press: func(m *Model) tea.Cmd { _, cmd := m.reviveAllDead(); return cmd },
			label: "revive 3 dead sessions?",
		},
		{
			name: "restore all",
			setup: func(t *testing.T, m *Model) []store.Session {
				sessions := deadRows(t, m, "", "one", "two", "three")
				for _, sess := range sessions {
					if err := m.store.SetArchived(sess.ID, true); err != nil {
						t.Fatal(err)
					}
				}
				m.showArchived = true
				m.applyCmd(t, m.refreshCmd())
				return sessions
			},
			press: func(m *Model) tea.Cmd { _, cmd := m.restoreAllDead(); return cmd },
			label: "restore 3 sessions?",
		},
		{
			name: "wake all",
			setup: func(t *testing.T, m *Model) []store.Session {
				return []store.Session{hibernatedRow(t, m, "one"), hibernatedRow(t, m, "two"), hibernatedRow(t, m, "three")}
			},
			press: func(m *Model) tea.Cmd { _, cmd := m.wakeAllHibernated(); return cmd },
			label: "wake 3 hibernated sessions?",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			m.cfg.Relaunch.ConfirmAbove = 2
			sessions := tc.setup(t, m)

			for _, answer := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: 'e', Text: "e"}, {Code: 'n', Text: "n"}} {
				if cmd := tc.press(m); cmd != nil || m.mode != modeConfirmDelete || !m.confirm.onlyY {
					t.Fatalf("three sessions started without asking; mode %v, status %q", m.mode, m.errBar.text)
				}
				if !strings.HasPrefix(m.confirm.label, tc.label) {
					t.Fatalf("question = %q, want it to start %q", m.confirm.label, tc.label)
				}
				updated, cmd := m.handleKey(answer)
				*m = *updated.(*Model)
				if m.mode == modeConfirmDelete {
					t.Fatalf("%q left the question up", answer.String())
				}
				if m.bulk != nil || cmd != nil || liveCount(m, sessions) != 0 {
					t.Fatalf("%q started the run", answer.String())
				}
			}

			tc.press(m)
			updated, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
			*m = *updated.(*Model)
			m.drainBulk(t, cmd)
			if got := liveCount(m, sessions); got != len(sessions) {
				t.Fatalf("y brought back %d of %d; status %q", got, len(sessions), m.errBar.text)
			}
		})
	}
}
