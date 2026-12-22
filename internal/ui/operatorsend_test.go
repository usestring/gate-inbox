package ui

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// finishSends runs what a key returned the way the runtime would, as far as
// the operator's sends go: each send on the line goes out, and each message
// the command produces is applied through Update. What those messages ask for
// next (a landing's looks) is returned unrun.
func (m *Model) finishSends(t testing.TB, cmd tea.Cmd) []tea.Cmd {
	t.Helper()
	if cmd == nil {
		return nil
	}
	var next []tea.Cmd
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, sub := range msg {
			next = append(next, m.finishSends(t, sub)...)
		}
	default:
		updated, follow := m.Update(msg)
		*m = *updated.(*Model)
		if follow != nil {
			next = append(next, follow)
		}
	}
	return next
}

// heldPane stands in for a pane that takes its time over a send: each paste
// it is handed waits until the test lets it go. It records what it was given,
// in the order the pastes began, along with anything typed into it without
// Enter.
type heldPane struct {
	mu      sync.Mutex
	log     []string
	entered chan string
	hold    chan struct{}
	err     error
}

// holdSends puts a heldPane behind the operator's send line for the rest of
// the test. Every pane reads as alive, so what the line does with a send is
// all the test sees.
func holdSends(t *testing.T) *heldPane {
	t.Helper()
	pane := &heldPane{entered: make(chan string, 16), hold: make(chan struct{})}
	sendWas, aliveWas, typeWas := sendTextTo, paneAlive, pasteFocused
	sendTextTo = func(_ *tmux.Driver, _, text string) error {
		pane.mu.Lock()
		pane.log = append(pane.log, text)
		err := pane.err
		pane.mu.Unlock()
		pane.entered <- text
		<-pane.hold
		return err
	}
	paneAlive = func(*tmux.Driver, string) bool { return true }
	pasteFocused = func(_ *tmux.Driver, _, text string) error {
		pane.mu.Lock()
		defer pane.mu.Unlock()
		pane.log = append(pane.log, "typed "+text)
		return nil
	}
	t.Cleanup(func() { sendTextTo, paneAlive, pasteFocused = sendWas, aliveWas, typeWas })
	return pane
}

// next waits for the pane to be handed a send and reports which.
func (p *heldPane) next(t *testing.T) string {
	t.Helper()
	select {
	case text := <-p.entered:
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("no send reached the pane")
		return ""
	}
}

// release lets the send the pane is holding finish.
func (p *heldPane) release(t *testing.T) {
	t.Helper()
	select {
	case p.hold <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("the pane was holding no send to release")
	}
}

func (p *heldPane) given() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}

// runAsync runs cmd on a goroutine of its own, as the runtime does.
func runAsync(cmd tea.Cmd) <-chan tea.Msg {
	out := make(chan tea.Msg, 1)
	go func() { out <- cmd() }()
	return out
}

func awaitMsg(t *testing.T, out <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-out:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("the send's command never finished")
		return nil
	}
}

func (m *Model) apply(msg tea.Msg) tea.Cmd {
	updated, cmd := m.Update(msg)
	*m = *updated.(*Model)
	return cmd
}

// The freeze. A send key used to paste, wait for the pane to draw the paste
// and press Enter inside Update, and the board took no keys and drew nothing
// until the pane let go. Now the key returns having only queued the send:
// the pane has not been handed anything when it does, and is still holding
// the send while the board goes on taking keys.
func TestASendKeyReturnsBeforeThePaneHasTakenTheSend(t *testing.T) {
	m := buildModel(t)
	bindPlusMinus(t, m)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "other": status.Waiting})
	m.rebuildRows()
	m.selectSessionRow(t, "ask")
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)
	snip, ok := m.snippetFor(snippets.PlusMinusKey)
	if !ok {
		t.Fatal("± did not resolve to its snippet")
	}

	start := time.Now()
	_, cmd := m.sendSnippetToSelected(snip)
	key := time.Since(start)
	if cmd == nil {
		t.Fatalf("± queued nothing: %q", m.errBar.text)
	}
	if given := pane.given(); len(given) != 0 {
		t.Fatalf("the key handed the pane %q before returning: the send still runs inside Update", given)
	}
	if !strings.HasPrefix(m.errBar.text, "sending ") {
		t.Fatalf("the key acknowledged nothing while the send is out: %q", m.errBar.text)
	}
	if m.landings[sess.ID] == nil {
		t.Fatal("the key armed no landing; its offsets have to predate the paste")
	}

	out := runAsync(cmd)
	if got := pane.next(t); got != plusMinusText {
		t.Fatalf("the pane was handed %q, want %q", got, plusMinusText)
	}
	// The pane is holding the send. The board takes a key meanwhile.
	m.selectSessionRow(t, "other")
	pane.release(t)
	look := m.apply(awaitMsg(t, out))

	t.Logf("the key returned in %v; the send went out afterwards, off the loop", key)
	want := "sent " + snip.Quoted() + " to " + m.displayName(sess)
	if m.errBar.text != want {
		t.Fatalf("after the send, error bar %q, want %q", m.errBar.text, want)
	}
	if look == nil || m.landings[sess.ID] == nil {
		t.Fatal("the send went out and nothing looks for it to land")
	}
	if given := pane.given(); len(given) != 1 {
		t.Fatalf("the pane was handed %q, want the one send", given)
	}
}

// The runtime starts each command on a goroutine of its own and promises no
// order between them. Two keys to one session still go out in the order they
// were pressed: here the second key's command starts first, and the first
// key's has not started at all while the pane holds what it was handed.
func TestTwoSendsToOneSessionGoOutInTheOrderOfTheirKeys(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)

	first := m.sendSentence(sess, "first", `"first"`, true, false)
	second := m.sendSentence(sess, "second", `"second"`, true, false)
	if first == nil || second == nil {
		t.Fatalf("a key queued nothing: %q", m.errBar.text)
	}
	secondOut := runAsync(second)
	if got := pane.next(t); got != "first" {
		t.Fatalf("the pane was handed %q first, want the first key's sentence", got)
	}
	firstOut := runAsync(first)
	pane.release(t)
	if got := pane.next(t); got != "second" {
		t.Fatalf("the pane was handed %q second, want the second key's sentence", got)
	}
	pane.release(t)
	m.apply(awaitMsg(t, firstOut))
	m.apply(awaitMsg(t, secondOut))

	if given := pane.given(); !slices.Equal(given, []string{"first", "second"}) {
		t.Fatalf("the pane was handed %q, want each sentence once, in key order", given)
	}
}

// A send that fails reports it on the error bar under the session's name:
// the operator has usually moved to another row by the time it does.
func TestAFailedSendReachesTheErrorBarNamingItsSession(t *testing.T) {
	m := buildModel(t)
	bindPlusMinus(t, m)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "other": status.Waiting})
	m.rebuildRows()
	m.selectSessionRow(t, "ask")
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)
	pane.err = errors.New("paste-buffer: can't find pane")
	snip, _ := m.snippetFor(snippets.PlusMinusKey)

	_, cmd := m.sendSnippetToSelected(snip)
	if cmd == nil {
		t.Fatalf("± queued nothing: %q", m.errBar.text)
	}
	out := runAsync(cmd)
	pane.next(t)
	m.selectSessionRow(t, "other")
	pane.release(t)
	if look := m.apply(awaitMsg(t, out)); look != nil {
		t.Fatal("a failed send still looks for its answer to land")
	}

	want := "could not send " + snip.Quoted() + " to " + m.displayName(sess) + ": paste-buffer: can't find pane"
	if m.errBar.text != want {
		t.Fatalf("error bar %q, want %q", m.errBar.text, want)
	}
	if m.landings[sess.ID] != nil {
		t.Fatal("the failed send left its landing armed")
	}
}

// A send whose command the runtime never ran -- the board quit first -- still
// goes out when the board finishes the line on the way out, and only once:
// a command run after that finds its send already made.
func TestQuittingSendsWhatTheRuntimeNeverStartedOnce(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)
	close(pane.hold)

	cmd := m.sendSentence(sess, "wrap up", `"wrap up"`, true, false)
	if cmd == nil {
		t.Fatalf("the key queued nothing: %q", m.errBar.text)
	}
	m.FinishSends(5 * time.Second)
	if given := pane.given(); !slices.Equal(given, []string{"wrap up"}) {
		t.Fatalf("finishing the line handed the pane %q, want the queued send", given)
	}
	if msg, ok := cmd().(operatorSentMsg); !ok || msg.err != nil {
		t.Fatalf("the late command reported %#v", msg)
	}
	if given := pane.given(); len(given) != 1 {
		t.Fatalf("the pane was handed %q: the send went out twice", given)
	}
}

// A snippet that only types its text waits behind a send still going out to
// the same session, rather than landing in the composer ahead of it.
func TestATypedSnippetWaitsBehindASendStillGoingOut(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)

	out := runAsync(m.sendSentence(sess, "first", `"first"`, true, false))
	pane.next(t)
	typed := m.sendSentence(sess, "draft", `"draft"`, false, false)
	if typed == nil {
		t.Fatalf("the typed snippet went into the pane on the loop, ahead of the send: %q", pane.given())
	}
	typedOut := runAsync(typed)
	pane.release(t)
	m.apply(awaitMsg(t, out))
	m.apply(awaitMsg(t, typedOut))

	if given := pane.given(); !slices.Equal(given, []string{"first", "typed draft"}) {
		t.Fatalf("the pane was given %q, want the send and then the typed snippet", given)
	}
	if !strings.Contains(m.errBar.text, "press enter to send") {
		t.Fatalf("error bar %q after the typed snippet", m.errBar.text)
	}
}

// An undo pressed while a send to the same session is still going out would
// interrupt the agent and then hand it the sentence, starting the turn the
// undo meant to stop. It waits for the send instead, and stays armed.
func TestUndoWaitsForASendStillGoingOut(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	sess := sessionNamed(t, m, "ask")
	pane := holdSends(t)

	first := runAsync(m.sendSentence(sess, "first", `"first"`, true, false))
	pane.next(t)
	pane.release(t)
	m.apply(awaitMsg(t, first))
	landAnswer(t, m, sess.ID)
	if m.latestSubmission.sessionID != sess.ID {
		t.Fatalf("the landed send is not the submission to undo: %+v", m.latestSubmission)
	}

	second := runAsync(m.sendSentence(sess, "second", `"second"`, true, false))
	pane.next(t)
	m.rescindLatestSubmission()
	if !strings.Contains(m.errBar.text, "still going out") {
		t.Fatalf("undo during a send said %q", m.errBar.text)
	}
	if m.latestSubmission.sessionID != sess.ID {
		t.Fatal("the undo refused for a send in flight disarmed itself")
	}
	pane.release(t)
	m.apply(awaitMsg(t, second))
	m.rescindLatestSubmission()
	if !strings.HasPrefix(m.errBar.text, "undid the latest submission") {
		t.Fatalf("undo after the send went out said %q", m.errBar.text)
	}
}

// The same, against a real pane that never draws what it is given, which
// costs the driver its whole echo window before it presses Enter. The key
// must return in a fraction of that window, and the window must still be
// spent, off the key, or the fixture is not the deaf pane it claims to be.
func TestASendKeyDoesNotSpendADeafPanesEchoWindow(t *testing.T) {
	needsQuietBox(t)
	m := buildModel(t)
	sess := spawnedSession(t, m, "deaf-tool")

	start := time.Now()
	cmd := m.sendSentence(sess, "rebase on main", `"rebase on main"`, true, false)
	key := time.Since(start)
	if key > handoffBudget {
		t.Fatalf("the key spent %v, over the %v budget: it is waiting out the %v echo window inside Update again",
			key, handoffBudget, productionEchoWait)
	}
	m.finishSends(t, cmd)
	total := time.Since(start)
	t.Logf("the key took %v; the send it queued took %v in total", key, total)
	if total < productionEchoWait-100*time.Millisecond {
		t.Fatalf("the send took %v, less than the %v window: this pane drew the paste, so the test "+
			"would pass with the send back inside the key", total, productionEchoWait)
	}
	if !strings.HasPrefix(m.errBar.text, "sent ") {
		t.Fatalf("error bar %q after the send", m.errBar.text)
	}
}
