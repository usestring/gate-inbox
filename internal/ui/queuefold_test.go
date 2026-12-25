package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// queueFoldBoard shows both queues: a raised session asking a question, an
// idle one, and two reviews in the batch, the first raised. The second
// review's chat is also waiting, but the Sessions list hides it.
func queueFoldBoard(t *testing.T) *Model {
	t.Helper()
	asking := smartSess("asking-session", status.Waiting, time.Minute)
	asking.Priority = priority.High
	chat := smartSess("review-chat", status.Waiting, time.Minute)
	m := smartFleet(t, asking, smartSess("idle-session", status.Idle, time.Hour), chat)
	showBoth(m)
	m.width, m.height = 120, 60
	urgent := reviewAsk(1, time.Hour)
	urgent.OriginSession = &store.Session{Priority: priority.Urgent}
	chatted := reviewAsk(2, 2*time.Hour)
	chatted.SessionID = chat.ID
	m.reviews = []store.ReviewRequest{urgent, chatted}
	batchEveryReview(m)
	m.rebuildRows()
	return m
}

// The default keys that fold each queue.
const foldSessionsKey, foldReviewsKey = "ctrl+alt+k", "ctrl+alt+b"

func queueRail(m *Model) []string {
	return strings.Split(strings.TrimRight(railLinesText(m.railLines(48, m.listBodyHeight())), "\n"), "\n")
}

func railLineWith(lines []string, part string) int {
	for i, line := range lines {
		if strings.Contains(line, part) {
			return i
		}
	}
	return -1
}

func lastNonBlank(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return i
		}
	}
	return -1
}

// With both shown, each queue folds to its heading by key, the other queue
// takes the rows, both folded give the rail back to its docked panels, and
// the folds survive a restart.
func TestEachQueueFoldsToItsHeadingAndTheOtherTakesTheRows(t *testing.T) {
	m := queueFoldBoard(t)
	rail := queueRail(m)
	for _, want := range []string{"▾ Sessions", "▾ Reviews", "asking-session", "example/api#1", "example/api#2",
		m.cap(keymap.ContextList, keymap.FoldRailSessions), m.cap(keymap.ContextList, keymap.FoldRailReviews)} {
		if railLineWith(rail, want) < 0 {
			t.Fatalf("open queues lack %q:\n%s", want, strings.Join(rail, "\n"))
		}
	}

	pressKey(t, m, key(foldSessionsKey))
	rail = queueRail(m)
	head := railLineWith(rail, "▸ Sessions")
	if head < 0 || railLineWith(rail, "asking-session") >= 0 {
		t.Fatalf("Sessions did not fold to its heading:\n%s", strings.Join(rail, "\n"))
	}
	if railLineWith(rail, "▾ Reviews") != head+1 || railLineWith(rail, "example/api#2") < 0 {
		t.Fatalf("Reviews did not take the rows under the folded Sessions:\n%s", strings.Join(rail, "\n"))
	}

	pressKey(t, m, key(foldReviewsKey))
	pressKey(t, m, key(foldSessionsKey))
	rail = queueRail(m)
	if railLineWith(rail, "example/api#1") >= 0 || railLineWith(rail, "idle-session") < 0 {
		t.Fatalf("Reviews did not fold, or Sessions did not come back:\n%s", strings.Join(rail, "\n"))
	}
	if got := railLineWith(rail, "▸ Reviews"); got < 0 || got != lastNonBlank(rail) {
		t.Fatalf("the folded Reviews heading is on line %d, want the rail's foot:\n%s", got, strings.Join(rail, "\n"))
	}

	pressKey(t, m, key(foldSessionsKey))
	rail = queueRail(m)
	for _, want := range []string{"▸ Sessions", "▸ Reviews", "▾ system"} {
		if railLineWith(rail, want) < 0 {
			t.Fatalf("both folded, the rail lacks %q:\n%s", want, strings.Join(rail, "\n"))
		}
	}
	for _, gone := range []string{"asking-session", "example/api#1"} {
		if railLineWith(rail, gone) >= 0 {
			t.Fatalf("both folded, the rail still lists %q:\n%s", gone, strings.Join(rail, "\n"))
		}
	}
	if folds := storedRailFolds(m.store); !folds[railFoldSessions] || !folds[railFoldReviews] {
		t.Fatalf("queue folds not persisted: %v", folds)
	}
}

// A folded heading still says how much it hides and the highest tier in it.
func TestAFoldedQueueHeadingKeepsItsCountAndTopTier(t *testing.T) {
	m := queueFoldBoard(t)
	m.toggleQueueFold(railFoldSessions)
	m.toggleQueueFold(railFoldReviews)
	rail := queueRail(m)
	sessions, reviews := rail[railLineWith(rail, "▸ Sessions")], rail[railLineWith(rail, "▸ Reviews")]
	if !strings.Contains(sessions, m.scale().Clamp(priority.High).Glyph()) || !strings.Contains(sessions, "2 · 1 need you") {
		t.Fatalf("folded Sessions heading = %q, want the high tier and 2 · 1 need you, leaving out the review chat", sessions)
	}
	// The rail is too narrow for the long count beside the key, so the
	// short one stands in.
	if !strings.Contains(reviews, m.scale().Clamp(priority.Urgent).Glyph()+"  2 ") || !strings.Contains(reviews, m.cap(keymap.ContextList, keymap.FoldRailReviews)) {
		t.Fatalf("folded Reviews heading = %q, want the urgent tier, the batch count and the key", reviews)
	}
}

// Folding is the combined view's: with one queue shown the key says so and
// changes nothing.
func TestTheQueueFoldKeyNeedsBothShown(t *testing.T) {
	m := queueFoldBoard(t)
	m.triageContent = triageContentSessions
	pressKey(t, m, key(foldSessionsKey))
	if m.railFolds[railFoldSessions] {
		t.Fatal("the key folded a heading that is not drawn")
	}
	if !strings.Contains(m.errBar.text, "both shown") {
		t.Fatalf("error bar = %q, want it to say folding needs both shown", m.errBar.text)
	}
}

// A click on a queue's heading on the painted board folds it.
func TestClickingAQueueHeadingFoldsIt(t *testing.T) {
	m := queueFoldBoard(t)
	screen := ansi.Strip(m.viewListFrame())
	for y, line := range strings.Split(screen, "\n") {
		i := strings.Index(line, "▾ Reviews")
		if i < 0 {
			continue
		}
		m.handleMouse(tea.MouseClickMsg{X: ansi.StringWidth(line[:i]), Y: y, Button: tea.MouseLeft})
		if !m.railFolds[railFoldReviews] {
			t.Fatal("clicking the Reviews heading did not fold it")
		}
		if strings.Contains(ansi.Strip(m.viewListFrame()), "example/api#2") {
			t.Fatal("the folded Reviews queue still paints its rows")
		}
		return
	}
	t.Fatalf("no Reviews heading on the board:\n%s", screen)
}

// Folding is display only: triage still hands over a review whose queue is
// folded, opening its page, and leaves the fold as the operator set it.
func TestTriageOpensAReviewWhoseQueueIsFolded(t *testing.T) {
	m := buildModel(t)
	review := prepareTestBriefing(t, m)
	showBoth(m)
	m.reviewsTab = false
	m.toggleQueueFold(railFoldSessions)
	m.toggleQueueFold(railFoldReviews)
	m.triage = true

	m.advanceTriage("")
	if !handedReview(m, review.Number) {
		t.Fatalf("triage left mode %v, Reviews tab %t, page open %t; want #%d's page", m.mode, m.onReviewsTab(), m.reviewPageOpen(), review.Number)
	}
	if !m.railFolds[railFoldReviews] || !m.railFolds[railFoldSessions] {
		t.Fatal("handing a review over unfolded a queue")
	}
	if frame := ansi.Strip(m.viewListFrame()); !strings.Contains(frame, review.Title) {
		t.Fatalf("the handed-over page does not show %q:\n%s", review.Title, frame)
	}
}
