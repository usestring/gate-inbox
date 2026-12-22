package ui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// carryOnLabel is what Claude Code 2.1.322 drew for a twelve-line notice the
// board pasted, and drew again when Escape stopped that notice's turn before
// its first output and the prompt came back to the composer.
const carryOnLabel = "[Pasted text #7 +11 lines]"

// ownTextTool gives composer-tool keys that tell the outcomes apart: the
// clear keys empty the stand-in's line, and the stash keys do nothing, so a
// draft sent to the stash stays standing and holds whatever waits on it.
func ownTextTool(m *Model) {
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-u"}
}

// handBack leaves text in the composer the way the tool does when it hands a
// prompt back: nobody typed it, and nothing has held the queue yet.
func handBack(t *testing.T, m *Model, sess store.Session, text string) string {
	t.Helper()
	settledPane(t, m, sess.ID, "❯")
	if err := m.tmux.Paste(sess.ID, text); err != nil {
		t.Fatalf("paste: %v", err)
	}
	return settledPane(t, m, sess.ID, text)
}

// A notice the board pasted had its turn stopped by the board's own Escape,
// for a message sent with interrupt, and Claude Code put the notice back in
// the composer as the label it had drawn for the paste. The board read its
// own text as somebody's draft: the message waited out the two-minute hold
// behind it, and the stash then handed it back to stand there for good. It is
// cleared at once, and not kept.
func TestInboxClearsItsOwnPasteHandedBackAsALabel(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	ownTextTool(m)
	m.poller.noteTyped(sess.ID, "a twelve-line notice", []string{carryOnLabel}, time.Now())
	queueMessage(t, m, sess.ID, "keep the pull request open")
	pane := handBack(t, m, sess, carryOnLabel)

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the board's own paste, handed back, held the message behind it")
	}
	if after := settledPane(t, m, sess.ID, "keep the pull request open"); strings.Contains(after, carryOnLabel) {
		t.Fatalf("the board's own paste was kept instead of cleared:\n%s", after)
	}
}

// A label proves nothing by itself: a person's paste draws one too. One the
// board's paste did not draw stays that person's draft, held and not cleared.
func TestInboxKeepsAPasteLabelItDidNotDraw(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	ownTextTool(m)
	m.poller.noteTyped(sess.ID, "a twelve-line notice", []string{carryOnLabel}, time.Now())
	queueMessage(t, m, sess.ID, "keep the pull request open")
	const theirs = "[Pasted text #8 +11 lines]"
	pane := handBack(t, m, sess, theirs)

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
		t.Fatal("a message went in over a paste the board did not make")
	}
	settledPane(t, m, sess.ID, theirs)
}

// The same hand-back with the prompt written out: the composer shows the end
// of the message, down to its closing fence, with the caret after it. This
// one goes through a real delivery, so what the board remembers typing is
// what it typed.
func TestInboxClearsItsOwnMessageHandedBackWrittenOut(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	// The second prompt's marker is typed by the test, so the clear keys rub
	// out the characters handed back, one each, and leave the marker.
	const shown = 40
	m.poller.clearInputKeys["composer-tool"] = slices.Repeat([]string{"BSpace"}, shown)
	queueMessage(t, m, sess.ID, "NOTICE memory use is high on this host")
	pane := settledPane(t, m, sess.ID, "❯")
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("deliver the notice: %v", err)
	}
	m.poller.mu.Lock()
	typed := squeezed(m.poller.typed[sess.ID].text)
	m.poller.mu.Unlock()
	if !strings.Contains(typed, "NOTICEmemoryuse") {
		t.Fatalf("the board did not record the notice it typed: %q", typed)
	}
	// The composer shows as much of the message as it has rows for: here its
	// last forty characters.
	tail := string([]rune(typed)[len([]rune(typed))-shown:])
	settledPane(t, m, sess.ID, "memory use is high")
	if err := m.tmux.SendKeys(sess.ID, "❯ "); err != nil {
		t.Fatal(err)
	}
	if err := m.tmux.Paste(sess.ID, tail); err != nil {
		t.Fatal(err)
	}
	pane = settledPane(t, m, sess.ID, "❯ "+tail)

	queueMessage(t, m, sess.ID, "stop and use the other host")
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("deliver over the hand-back: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the board's own message, handed back, held the next one behind it")
	}
	if after := settledPane(t, m, sess.ID, "stop and use the other host"); strings.Contains(after, "❯ "+tail) {
		t.Fatalf("the board's own message was kept instead of cleared:\n%s", after)
	}
}

// A message handed back can be taller than one press of the clear keys
// takes: Claude Code's go a fixed number of lines, and a sixteen-row notice
// was more than that. The keys go again for what is left, where one press
// alone would leave a stuck draft for the operator. The stand-in's word
// erase takes one word a press.
func TestInboxClearsItsOwnTextInAsManyPressesAsItTakes(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-w"}
	const tail = "run the suite again </gi-K3QZ8RTA>"
	m.poller.noteTyped(sess.ID, "<gi-K3QZ8RTA>\nrebase on main and "+tail, nil, time.Now())
	queueMessage(t, m, sess.ID, "keep the pull request open")
	pane := handBack(t, m, sess, tail)

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the board's own message, cleared in part, held the next one behind it")
	}
	if after := settledPane(t, m, sess.ID, "keep the pull request open"); strings.Contains(after, "K3QZ8RTA") {
		t.Fatalf("part of the board's own message was left in the composer:\n%s", after)
	}
}

// What stands in a composer is the board's only on proof. Anything short of
// it is somebody's draft, which is held and handed back.
func TestOwnDraftNeedsProofTheTextIsTheBoards(t *testing.T) {
	typedAt := time.Now().Add(-time.Minute)
	const text = "[gate-inbox] m7 from \"payments-fix\" (sender01) 10:04.\n<gi-K3QZ8RTA>\nrebase on main and run the suite again\n</gi-K3QZ8RTA>"
	sess := store.Session{ID: "worker01", AgentLaunchedAt: typedAt.Add(-time.Hour)}
	quiet := tmux.CaptureState{Read: true}
	for _, tc := range []struct {
		name  string
		typed typedText
		sess  store.Session
		state tmux.CaptureState
		draft string
		want  bool
	}{
		{"the end of the message, as the composer wraps it", typedText{text: text, at: typedAt}, sess, quiet,
			"rebase on main and run the\n  suite again\n</gi-K3QZ8RTA>", true},
		{"a line quoted from inside it", typedText{text: text, at: typedAt}, sess, quiet,
			"rebase on main and run the suite again", false},
		{"its end with words added", typedText{text: text, at: typedAt}, sess, quiet,
			"run the suite again\n</gi-K3QZ8RTA> is this done?", false},
		{"too little of its end to tell", typedText{text: text, at: typedAt}, sess, quiet, "K3QZ8RTA>", false},
		{"the label its paste drew", typedText{text: text, labels: []string{carryOnLabel}, at: typedAt}, sess, quiet,
			carryOnLabel, true},
		{"that label after the operator typed in the pane",
			typedText{text: text, labels: []string{carryOnLabel}, at: typedAt, touched: true}, sess, quiet, carryOnLabel, false},
		{"that label after someone typed at a terminal", typedText{text: text, labels: []string{carryOnLabel}, at: typedAt}, sess,
			tmux.CaptureState{Read: true, InputAt: typedAt.Add(10 * time.Second)}, carryOnLabel, false},
		{"that label in an agent launched since", typedText{text: text, labels: []string{carryOnLabel}, at: typedAt},
			store.Session{ID: "worker01", AgentLaunchedAt: typedAt.Add(time.Second)}, quiet, carryOnLabel, false},
		{"a label for a message that drew none", typedText{text: text, at: typedAt}, sess, quiet, carryOnLabel, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &poller{typed: map[string]typedText{tc.sess.ID: tc.typed}}
			if got := p.ownDraft(tc.sess, tc.draft, tc.state); got != tc.want {
				t.Fatalf("ownDraft = %v, want %v", got, tc.want)
			}
		})
	}
}

// The labels a paste drew are the ones the pane shows before its Enter and
// did not show before the paste. A label an earlier prompt left in view is
// not this paste's.
func TestPasteDrawTellsANewLabelFromOneAlreadyInView(t *testing.T) {
	const earlier = "⏺ read [Pasted text #6 +3 lines] as asked\n"
	for _, tc := range []struct {
		name          string
		before, after string
		want          []string
	}{
		{"a collapsed paste", earlier + "❯ ", earlier + "❯ " + carryOnLabel, []string{carryOnLabel}},
		{"a paste drawn as its text", earlier + "❯ ", earlier + "❯ rebase on main", nil},
		{"the same label a second time", "❯ " + carryOnLabel, "⏺ " + carryOnLabel + "\n❯ " + carryOnLabel, []string{carryOnLabel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var drew pasteDraw
			drew.look(tc.before)
			drew.look(tc.after)
			if got := drew.labels(); strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("labels = %q, want %q", got, tc.want)
			}
		})
	}
	var once pasteDraw
	once.look("❯ " + carryOnLabel)
	if got := once.labels(); got != nil {
		t.Fatalf("a send shown one pane reported %q; it has nothing to compare", got)
	}
}

// A draft nobody would ever clear refused a board command for good: a
// compaction the board had asked for was refused on every try. A command
// gets past it as a queued message does. The draft is held while someone may
// be writing it, then goes into the tool's stash, which hands it back.
func TestACommandSetsAnAbandonedDraftAside(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	// The stand-in's line kill plays the stash; its clear keys would leave
	// the draft standing.
	m.poller.stashInputKeys["composer-tool"] = []string{"C-u"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-g"}
	handBack(t, m, sess, "USERTEXT-half-a-line")

	if err := m.SetDraftAside(sess); !errors.Is(err, extension.ErrNotAtPrompt) {
		t.Fatalf("a draft seen a moment ago: err = %v, want a refusal wrapping ErrNotAtPrompt", err)
	}
	settledPane(t, m, sess.ID, "USERTEXT-half-a-line")

	m.poller.mu.Lock()
	m.poller.draftHeldSince[sess.ID] = time.Now().Add(-draftHoldLimit)
	m.poller.mu.Unlock()
	if err := m.SetDraftAside(sess); err != nil {
		t.Fatalf("an abandoned draft: %v", err)
	}
	if pane := settledPane(t, m, sess.ID, "❯"); strings.Contains(pane, "USERTEXT-half-a-line") {
		t.Fatalf("the draft was not set aside:\n%s", pane)
	}
}

// A message clears somebody's draft and types it back where the tool has no
// stash to take it. A command does not: what it runs can open a dialog, and
// the draft would be typed onto that. The draft stands, however long it has,
// and the command is refused.
func TestACommandLeavesADraftOnlyClearingCouldMove(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	m.poller.clearInputKeys["composer-tool"] = []string{"C-u"}
	leaveDraft(t, m, sess, "USERTEXT-half-a-line")

	if err := m.SetDraftAside(sess); !errors.Is(err, extension.ErrNotAtPrompt) {
		t.Fatalf("err = %v, want a refusal wrapping ErrNotAtPrompt", err)
	}
	settledPane(t, m, sess.ID, "USERTEXT-half-a-line")
}

// The board's own text waits out no hold for a command either.
func TestACommandClearsTheBoardsOwnTextAtOnce(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	ownTextTool(m)
	m.poller.noteTyped(sess.ID, "a twelve-line notice", []string{carryOnLabel}, time.Now())
	handBack(t, m, sess, carryOnLabel)

	if err := m.SetDraftAside(sess); err != nil {
		t.Fatalf("SetDraftAside: %v", err)
	}
	if pane := settledPane(t, m, sess.ID, "❯"); strings.Contains(pane, carryOnLabel) {
		t.Fatalf("the board's own paste was kept:\n%s", pane)
	}
}
