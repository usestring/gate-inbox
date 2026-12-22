package ui

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// hookWatchPoller is a poller whose passes have read the hook logs of ids,
// and handed them to the watch.
func hookWatchPoller(t *testing.T, ids ...string) (*poller, *hooks.Manager) {
	t.Helper()
	manager := hooks.NewManager(t.TempDir())
	if err := os.MkdirAll(manager.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &poller{hooks: manager, poke: make(chan struct{}, 1), hookCursor: map[string]int64{}}
	for _, id := range ids {
		p.hookCursor[id] = 0
	}
	p.publishHookLogs()
	return p, manager
}

// appendHook writes a log line the way a hook's printf does.
func appendHook(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func startHookWatch(t *testing.T, p *poller, every time.Duration) {
	t.Helper()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		p.watchHooks(every, stop)
		close(done)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

// A hook that puts a session at rest or on a dialog wakes the pass at once,
// rather than leaving it to the tick, and asks once per line. A turn's
// working lines, the board's own lines and what the log held before the
// watch looked ask for nothing.
func TestAHookThatRestsASessionWakesThePassBeforeTheTick(t *testing.T) {
	p, manager := hookWatchPoller(t, "agent001", "nolog001")
	log := manager.StatusFile("agent001")
	appendHook(t, log, "finished Stop")
	startHookWatch(t, p, 20*time.Millisecond)

	if cause, woke := takePoke(p, 200*time.Millisecond); woke {
		t.Fatalf("the watch asked for a pass (%s) for a log it had not seen grow", cause)
	}
	appendHook(t, log, "working UserPromptSubmit")
	for range 20 {
		appendHook(t, log, "working PreToolUse")
		appendHook(t, log, "working PostToolUse")
	}
	appendHook(t, log, "idle "+hooks.ManagerEvent)
	if cause, woke := takePoke(p, 200*time.Millisecond); woke {
		t.Fatalf("the watch asked for a pass (%s) for working lines and the board's own", cause)
	}

	var waits []time.Duration
	for _, line := range []string{"finished Stop", "waiting Notification", "waiting PreToolUse", "errored StopFailure", "idle " + hooks.HeldPromptEvent} {
		appendHook(t, log, "working UserPromptSubmit")
		wrote := time.Now()
		appendHook(t, log, line)
		cause, woke := takePoke(p, 2*time.Second)
		if !woke {
			t.Fatalf("%q: no pass asked for inside two seconds", line)
		}
		if cause&causeHook == 0 {
			t.Fatalf("%q: the pass was asked for by %s, not the hook", line, cause)
		}
		waits = append(waits, time.Since(wrote))
		if again, woke := takePoke(p, 100*time.Millisecond); woke {
			t.Fatalf("%q: asked for a second pass (%s) for a line it had already woken one for", line, again)
		}
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	t.Logf("hook line to wake: median %s, max %s (look every 20ms)", waits[len(waits)/2], waits[len(waits)-1])
}

// A session relaunched in place has its log removed and written again. The
// watch lets go of the old file, takes the new one's end as history, and
// wakes for the next rest written to it. A log the pass no longer reads is
// closed.
func TestTheHookWatchFollowsALogWrittenAgainAndLetsGoOfOnesThePassDropped(t *testing.T) {
	p, manager := hookWatchPoller(t, "agent001", "agent002")
	log := manager.StatusFile("agent001")
	appendHook(t, log, "finished Stop")
	appendHook(t, manager.StatusFile("agent002"), "finished Stop")
	var w hookWatch
	defer w.close()
	if p.lookHooks(&w) {
		t.Fatal("the first look asked for a pass for what the logs already held")
	}

	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if p.lookHooks(&w) || w.held["agent001"] != nil {
		t.Fatal("the watch kept a removed log, or asked for a pass for its removal")
	}
	appendHook(t, log, "idle SessionStart")
	if p.lookHooks(&w) {
		t.Fatal("the new log's first line, which the pass reads, asked for a pass")
	}
	appendHook(t, log, "working UserPromptSubmit")
	appendHook(t, log, "finished Stop")
	if !p.lookHooks(&w) {
		t.Fatal("a turn ending in the new log asked for no pass")
	}

	delete(p.hookCursor, "agent002")
	p.publishHookLogs()
	p.lookHooks(&w)
	if len(w.held) != 1 || w.held["agent001"] == nil {
		t.Fatalf("held %d logs after the pass dropped agent002, want agent001 alone", len(w.held))
	}
}

// BenchmarkHookWakeLook is one look over 40 sessions' logs, the size of a busy
// board: quiet, where no log has grown, and busy, where one has grown by a
// working line, as one does while an agent works.
func BenchmarkHookWakeLook(b *testing.B) {
	for _, busy := range []bool{false, true} {
		name := "quiet"
		if busy {
			name = "busy"
		}
		b.Run(name, func(b *testing.B) {
			manager := hooks.NewManager(b.TempDir())
			if err := os.MkdirAll(manager.Dir(), 0o755); err != nil {
				b.Fatal(err)
			}
			p := &poller{hooks: manager, hookCursor: map[string]int64{}}
			for i := range 40 {
				id := fmt.Sprintf("agent%03d", i)
				p.hookCursor[id] = 0
				if err := os.WriteFile(manager.StatusFile(id), []byte("idle SessionStart\nfinished Stop\n"), 0o644); err != nil {
					b.Fatal(err)
				}
			}
			p.publishHookLogs()
			var w hookWatch
			p.lookHooks(&w)
			grows, err := os.OpenFile(manager.StatusFile("agent007"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				b.Fatal(err)
			}
			defer grows.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if busy {
					b.StopTimer()
					if _, err := grows.WriteString("working PostToolUse\n"); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if p.lookHooks(&w) {
					b.Fatal("a look over working lines asked for a pass")
				}
			}
		})
	}
}

// A pass that read the same logs as the last one hands the watch nothing new,
// and allocates nothing doing so.
func TestPublishingUnchangedHookLogsAllocatesNothing(t *testing.T) {
	p, _ := hookWatchPoller(t, "agent001", "agent002")
	first := p.hookLogs.Load()
	if allocs := testing.AllocsPerRun(100, p.publishHookLogs); allocs != 0 {
		t.Fatalf("publishing an unchanged set allocated %v times", allocs)
	}
	if p.hookLogs.Load() != first {
		t.Fatal("an unchanged set was published again")
	}
	delete(p.hookCursor, "agent002")
	p.hookCursor["agent003"] = 0
	p.publishHookLogs()
	got := map[string]bool{}
	for _, log := range *p.hookLogs.Load() {
		got[log.id] = true
	}
	if len(got) != 2 || !got["agent001"] || !got["agent003"] {
		t.Fatalf("published %v after the set changed, want agent001 and agent003", got)
	}
}
