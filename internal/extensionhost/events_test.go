package extensionhost

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
)

func within(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestBoardDeliversTransitionsInOrderWithTheirKind(t *testing.T) {
	board := NewEvents(NewBoard("/config", nil), nil)
	host, release := board.For("ext")
	defer release()
	if host.ConfigDir() != "/config" {
		t.Fatalf("ConfigDir = %q", host.ConfigDir())
	}
	var got []extension.StatusEvent
	done := make(chan struct{})
	host.Subscribe(func(e extension.StatusEvent) {
		got = append(got, e)
		if len(got) == 3 {
			close(done)
		}
	})
	at := time.Unix(100, 0)
	board.Transition("a", "working", "finished", at)
	board.Transition("a", "finished", "waiting", at)
	board.Transition("b", "working", "idle", at)
	within(t, "three events", done)
	want := []extension.StatusEvent{
		{SessionID: "a", From: "working", To: "finished", Kind: extension.EventStop, At: at},
		{SessionID: "a", From: "finished", To: "waiting", Kind: extension.EventAsk, At: at},
		{SessionID: "b", From: "working", To: "idle", At: at},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestBoardContainsAPanickingSubscriber(t *testing.T) {
	var mu sync.Mutex
	var reported []string
	board := NewEvents(NewBoard("", nil), func(owner string, err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, owner+": "+err.Error())
	})
	bad, releaseBad := board.For("bad")
	defer releaseBad()
	good, releaseGood := board.For("good")
	defer releaseGood()
	bad.Subscribe(func(extension.StatusEvent) { panic("boom") })
	done := make(chan struct{}, 2)
	good.Subscribe(func(extension.StatusEvent) { done <- struct{}{} })

	board.Transition("a", "working", "errored", time.Now())
	board.Transition("a", "errored", "working", time.Now())
	within(t, "the first event", done)
	within(t, "the second event", done)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(reported)
		mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 2 || !strings.Contains(reported[0], "bad: a board subscriber panicked: boom") {
		t.Fatalf("reported = %q, want each panic reported against its extension, and the subscriber kept", reported)
	}
}

func TestBoardReleaseEndsEverySubscriptionOfThatExtension(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	host, release := board.For("ext")
	other, releaseOther := board.For("other")
	defer releaseOther()
	calls := make(chan string, 16)
	host.Subscribe(func(extension.StatusEvent) { calls <- "event" })
	host.OnPass(func(extension.Pass) { calls <- "pass" })
	seen := make(chan struct{}, 1)
	other.Subscribe(func(extension.StatusEvent) { seen <- struct{}{} })

	release()
	// A goroutine the extension left behind cannot subscribe again.
	host.Subscribe(func(extension.StatusEvent) { calls <- "late" })
	board.Transition("a", "working", "finished", time.Now())
	board.Pass(time.Now(), []store.Session{{ID: "a", Status: "finished"}}, nil, nil, nil)
	within(t, "the other extension's event", seen)
	select {
	case call := <-calls:
		t.Fatalf("a released extension was still called: %s", call)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestBoardASlowSubscriberDelaysOnlyItself(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	slow, releaseSlow := board.For("slow")
	fast, releaseFast := board.For("fast")
	unblock := make(chan struct{})
	defer func() {
		close(unblock)
		releaseSlow()
		releaseFast()
	}()
	slow.Subscribe(func(extension.StatusEvent) { <-unblock })
	done := make(chan struct{})
	count := 0
	fast.Subscribe(func(extension.StatusEvent) {
		if count++; count == 100 {
			close(done)
		}
	})
	returned := make(chan struct{})
	go func() {
		for range 100 {
			board.Transition("a", "working", "finished", time.Now())
		}
		close(returned)
	}()
	within(t, "the poll side to return", returned)
	within(t, "the fast subscriber", done)
}

func TestBoardPassesSkipArchivedAndCoalesceToTheNewest(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	host, release := board.For("ext")
	defer release()
	entered := make(chan struct{})
	unblock := make(chan struct{})
	var mu sync.Mutex
	var got []extension.Pass
	first := true
	done := make(chan struct{})
	host.OnPass(func(p extension.Pass) {
		if first {
			first = false
			close(entered)
			<-unblock
		}
		mu.Lock()
		got = append(got, p)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			close(done)
		}
	})
	board.Pass(time.Unix(1, 0), []store.Session{{ID: "a", Status: "working", Group: "ops/fixes", Priority: priority.Low}, {ID: "z", Status: "idle", Archived: true}}, map[string]priority.Tier{"ops": priority.Urgent},
		map[string]store.Sizing{"a": {Tier: priority.Urgent, LowersTo: priority.Medium, LowersAt: time.Unix(60, 0)}}, nil)
	within(t, "the first pass", entered)
	board.Pass(time.Unix(2, 0), nil, nil, nil, nil)
	board.Pass(time.Unix(3, 0), []store.Session{{ID: "a", Status: "finished"}}, nil, nil, nil)
	close(unblock)
	within(t, "the newest pass", done)
	mu.Lock()
	defer mu.Unlock()
	if len(got[0].Sessions) != 1 || got[0].Sessions[0] != (extension.SessionStatus{ID: "a", Status: "working", Priority: "urgent", SizingTier: "urgent", LowersTo: "medium", LowersAt: time.Unix(60, 0)}) {
		t.Fatalf("first pass = %+v, want the archived row left out, its group's tier over its own and its sizing hold", got[0])
	}
	if !got[1].At.Equal(time.Unix(3, 0)) || got[1].Sessions[0].Status != "finished" {
		t.Fatalf("second delivery = %+v, want only the newest pass", got[1])
	}
}

func TestBoardDropsTheOldestEventsOfAStuckSubscriber(t *testing.T) {
	reported := make(chan error, 1)
	board := NewEvents(NewBoard("", nil), func(_ string, err error) {
		select {
		case reported <- err:
		default:
		}
	})
	host, release := board.For("ext")
	defer release()
	entered := make(chan struct{})
	unblock := make(chan struct{})
	held := false
	host.Subscribe(func(extension.StatusEvent) {
		if !held {
			held = true
			close(entered)
			<-unblock
		}
	})
	board.Transition("held", "working", "finished", time.Now())
	within(t, "the held event", entered)
	for range maxQueued + 3 {
		board.Transition("a", "working", "finished", time.Now())
	}
	close(unblock)
	select {
	case err := <-reported:
		if !strings.Contains(err.Error(), "3 event(s) dropped") {
			t.Fatalf("reported %v, want 3 dropped", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dropped events were not reported")
	}
}

// The operator's input reaches every extension that asked for it, in order,
// and stops at unsubscribe; a panicking subscriber is reported and kept.
func TestBoardDeliversOperatorInputInOrder(t *testing.T) {
	var mu sync.Mutex
	var reported []string
	board := NewEvents(NewBoard("", nil), func(owner string, err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, owner+": "+err.Error())
	})
	host, release := board.For("ext")
	defer release()
	host.OnOperator(func(extension.OperatorInput) { panic("boom") })
	var got []extension.OperatorInput
	done := make(chan struct{})
	unsubscribe := host.OnOperator(func(in extension.OperatorInput) {
		got = append(got, in)
		if len(got) == 2 {
			close(done)
		}
	})
	at := time.Unix(100, 0)
	first := extension.OperatorInput{SessionID: "a", Via: extension.OperatorPrompt, Text: "go on", At: at}
	second := extension.OperatorInput{SessionID: "a", Via: extension.OperatorPane, Dialog: true, At: at}
	board.Operator(first)
	board.Operator(second)
	within(t, "two inputs", done)
	if got[0] != first || got[1] != second {
		t.Fatalf("got %+v, want %+v then %+v", got, first, second)
	}
	unsubscribe()
	board.Operator(first)
	time.Sleep(50 * time.Millisecond)
	if len(got) != 2 {
		t.Fatalf("an unsubscribed callback was still called: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 || !strings.Contains(reported[0], "ext: a board subscriber panicked") {
		t.Fatalf("reported = %v, want the panic reported against its extension", reported)
	}
}

// Where the operator is reaches a host's view subscribers in order.
func TestBoardDeliversViewEventsInOrder(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	host, release := board.For("ext")
	defer release()
	source, ok := host.(extension.ViewSource)
	if !ok {
		t.Fatal("the board's host does not report views")
	}
	var got []extension.ViewEvent
	done := make(chan struct{})
	source.OnView(func(e extension.ViewEvent) {
		got = append(got, e)
		if len(got) == 2 {
			close(done)
		}
	})
	at := time.Unix(100, 0)
	first := extension.ViewEvent{Kind: extension.ViewChanged, Visible: true, Place: extension.ViewList, At: at}
	second := extension.ViewEvent{Kind: extension.ViewCursor, Visible: true, Place: extension.ViewList, SessionID: "a", Rows: -1, At: at}
	board.View(first)
	board.View(second)
	within(t, "two view events", done)
	if got[0] != first || got[1] != second {
		t.Fatalf("got %+v", got)
	}
}

// What reaches a session's pane reaches a host's pane input subscribers in
// order, and stops reaching one that unsubscribed.
func TestBoardDeliversPaneInputInOrder(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	host, release := board.For("ext")
	defer release()
	source, ok := host.(extension.PaneInputSource)
	if !ok {
		t.Fatal("the board's host does not report pane input")
	}
	var got []extension.PaneInput
	done := make(chan struct{})
	unsubscribe := source.OnPaneInput(func(in extension.PaneInput) {
		got = append(got, in)
		if len(got) == 2 {
			close(done)
		}
	})
	at := time.Unix(100, 0)
	first := extension.PaneInput{SessionID: "a", Text: "o", At: at}
	second := extension.PaneInput{SessionID: "a", Key: "Enter", Sends: true, Ready: at, At: at.Add(time.Second)}
	board.PaneInput(first)
	board.PaneInput(second)
	within(t, "two pane inputs", done)
	if got[0] != first || got[1] != second {
		t.Fatalf("got %+v", got)
	}
	unsubscribe()
	board.mu.Lock()
	left := len(board.paneInputs)
	board.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d pane input subscriptions left after unsubscribing", left)
	}
}

// Each live session on a pass carries its process tree as the board last read
// it, so an extension can say where the machine's memory and CPU go per
// session without walking /proc itself; a session the board has not read
// carries none.
func TestBoardPassesCarryEachSessionsProcessUsage(t *testing.T) {
	board := NewEvents(NewBoard("", nil), nil)
	host, release := board.For("ext")
	defer release()
	got := make(chan extension.Pass, 1)
	host.OnPass(func(p extension.Pass) { got <- p })

	read := time.Unix(50, 0)
	usage := extension.SessionUsage{RSSBytes: 512 << 20, CPUSeconds: 12.5, Procs: 4, At: read}
	board.Pass(time.Unix(60, 0), []store.Session{{ID: "a", Status: "working"}, {ID: "b", Status: "idle"}}, nil, nil,
		func(id string) (extension.SessionUsage, bool) {
			if id == "a" {
				return usage, true
			}
			return extension.SessionUsage{}, false
		})
	var pass extension.Pass
	select {
	case pass = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the pass")
	}
	if len(pass.Sessions) != 2 {
		t.Fatalf("pass = %+v, want both sessions", pass)
	}
	if pass.Sessions[0].Usage != usage {
		t.Errorf("a's usage = %+v, want %+v", pass.Sessions[0].Usage, usage)
	}
	if pass.Sessions[1].Usage != (extension.SessionUsage{}) {
		t.Errorf("b was never read, so it must carry no usage: %+v", pass.Sessions[1].Usage)
	}
}
