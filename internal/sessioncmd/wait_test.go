// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package sessioncmd

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestWaitReturnsAsSoonAsTheSessionRests(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Create leaves the row on starting; the manager would move it on. Here
	// the test plays the manager.
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = h.store.UpdateStatus(created.ID, status.Finished)
	}()

	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Status != status.Finished {
		t.Fatalf("wait result = %+v", result)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("wait did not return promptly: %s", elapsed)
	}
}

// A status lands on the board's pass, on a clock the wait does not share. A
// wait that looked once per pass interval answered an arrival up to two
// seconds after it was there to see, a second on average.
func TestWaitAnswersAnArrivalWithinAQuarterSecondOrSo(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	var lags []time.Duration
	for i := range 5 {
		if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
			t.Fatal(err)
		}
		// Each arrival lands at a different point of the wait's own clock.
		after := 300*time.Millisecond + time.Duration(i)*370*time.Millisecond
		landed := make(chan time.Time, 1)
		go func() {
			time.Sleep(after)
			_ = h.store.UpdateStatus(created.ID, status.Finished)
			landed <- time.Now()
		}()
		result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Timeout: 10 * time.Second})
		returned := time.Now()
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if !result.Reached {
			t.Fatalf("wait %d result = %+v", i, result)
		}
		lags = append(lags, returned.Sub(<-landed))
	}
	slices.Sort(lags)
	t.Logf("arrival to answer: %v", lags)
	if median := lags[len(lags)/2]; median > 600*time.Millisecond {
		t.Fatalf("half the waits answered more than %s after the arrival: %v", median, lags)
	}
}

func TestWaitTimesOutWithTheCurrentStateRatherThanAnError(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	// Shorter than the poll interval, so a wait that only wakes on the tick
	// overruns the timeout its caller asked for.
	asked := 300 * time.Millisecond
	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Timeout: asked})
	if err != nil {
		t.Fatalf("a timeout must not be an error: %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("a %s wait took %s", asked, elapsed)
	}
	if result.Reached || result.Outcome != WaitTimedOut || result.Session.Status != status.Working {
		t.Fatalf("timeout result = %+v", result)
	}
	for _, timeout := range []time.Duration{-time.Second, MaxWaitTimeout + time.Second} {
		if _, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Timeout: timeout}); err == nil ||
			!strings.Contains(err.Error(), "outside 0 to "+MaxWaitTimeout.String()) {
			t.Fatalf("a %s wait = %v, want a refusal naming the bound", timeout, err)
		}
	}
}

func TestWaitSeesAKilledSessionAsDeadWithoutTheManager(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Kill(created.ID); err != nil {
		t.Fatal(err)
	}
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Until: []string{"dead"}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Running {
		t.Fatalf("killed session result = %+v", result)
	}
}

// A worker that crashes mid-turn is dead from the first tick, and its
// stored status will never move again. Parking the whole timeout to say
// "timed out" hides a death the wait had already seen.
func TestWaitReportsAnObservedDeathWithoutWaitingOut(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Kill(created.ID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Until: []string{"finished"}, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Outcome != WaitDied || result.Reached {
		t.Fatalf("a session that died while working = %+v", result)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("the wait sat on a death it could already see for %s", elapsed)
	}
	// Waiting for the death itself is still an ordinary arrival.
	awaited, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Until: []string{"dead"}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait for dead: %v", err)
	}
	if awaited.Outcome != WaitReached || !awaited.Reached {
		t.Fatalf("awaiting dead = %+v", awaited)
	}
}

func TestWaitRefusesSelfAndUnknownStates(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{h.caller.ID}, Timeout: time.Second}); err == nil ||
		!strings.Contains(err.Error(), "cannot wait on itself") {
		t.Fatalf("self wait error = %v", err)
	}
	if _, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Until: []string{"done"}, Timeout: time.Second}); err == nil ||
		!strings.Contains(err.Error(), "unknown state") {
		t.Fatalf("unknown state error = %v", err)
	}
}

func TestWaitHonoursCancellation(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	if _, err := h.sessions.Wait(ctx, h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Timeout: time.Minute}); err == nil {
		t.Fatal("a cancelled wait should report the cancellation")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancellation was not honoured promptly: %s", elapsed)
	}
}

func TestWaitSeparatesADeathFromATimeout(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(created.ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	if err := h.driver.Kill(created.ID); err != nil {
		t.Fatal(err)
	}
	// The stored status says finished, which is awaited, but the pane is gone.
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{created.ID}, Until: []string{"finished"}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Reached || result.Outcome != WaitDied {
		t.Fatalf("a session that died before the awaited state = %+v", result)
	}
}

// spawnChildren gives the caller a fan-out to wait on, since every test
// below is about the set rather than about any one member of it.
func spawnChildren(t *testing.T, h *sessionHarness, names ...string) []Session {
	t.Helper()
	children := make([]Session, 0, len(names))
	for _, name := range names {
		created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: name})
		if err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		if created.ParentID != h.caller.ID {
			t.Fatalf("%s landed under %q, not under the caller", name, created.ParentID)
		}
		if err := h.store.UpdateStatus(created.ID, status.Working); err != nil {
			t.Fatal(err)
		}
		children = append(children, created)
	}
	return children
}

func standingFor(result WaitResult, id string) (WaitStanding, bool) {
	for _, standing := range result.Standing {
		if standing.Session.ID == id {
			return standing, true
		}
	}
	return WaitStanding{}, false
}

// The shape the fan-out actually needs: one call over five children that
// comes back on the first one to arrive, carrying what the other four are
// doing. A parent that had to ask afterwards would be back to a list per
// wait, which is the cost this replaces.
func TestWaitOnChildrenEndsOnTheFirstArrivalAndReportsTheWholeSet(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two", "worker-three")
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = h.store.UpdateStatus(children[1].ID, status.Finished)
	}()

	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{Children: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("the wait sat through an arrival it could see for %s", elapsed)
	}
	if !result.Reached || result.Outcome != WaitReached {
		t.Fatalf("wait over the fan-out = %+v", result)
	}
	// The set's answer leads with whoever moved, not with whoever the
	// board happened to list first.
	if result.Session.ID != children[1].ID || result.Session.Status != status.Finished {
		t.Fatalf("the call was decided by %+v, want %s", result.Session, children[1].ID)
	}
	if len(result.Standing) != len(children) {
		t.Fatalf("standing covers %d of %d children: %+v", len(result.Standing), len(children), result.Standing)
	}
	for index, child := range children {
		standing, ok := standingFor(result, child.ID)
		if !ok {
			t.Fatalf("child %s is missing from the standing: %+v", child.ID, result.Standing)
		}
		want := WaitTimedOut
		if index == 1 {
			want = WaitReached
		}
		if standing.Outcome != want {
			t.Fatalf("child %s stands at %q, want %q", child.ID, standing.Outcome, want)
		}
		// The delta is only worth having if it says what the others are
		// doing, not merely that they are not done.
		if want == WaitTimedOut && standing.Session.Status != status.Working {
			t.Fatalf("child %s carries status %q rather than what it was doing", child.ID, standing.Session.Status)
		}
	}
}

// One child dying is not a reason to stop waiting on the four still
// working, and a wave that leaves a dead row behind would otherwise make
// every later children wait useless: it would return that same death the
// instant it was asked, forever. The death is reported, not answered with.
func TestADeadSiblingDoesNotEndAWaitTheRestAreStillRunning(t *testing.T) {
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two")
	if err := h.driver.Kill(children[0].ID); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = h.store.UpdateStatus(children[1].ID, status.Finished)
	}()
	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		SessionIDs: []string{children[0].ID, children[1].ID},
		Until:      []string{"finished"},
		Timeout:    10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	// It waited past the death for the sibling that was still working, and
	// still came back on that sibling rather than on the timeout.
	if elapsed := time.Since(started); elapsed < 300*time.Millisecond {
		t.Fatalf("the death ended the wait after %s, before the sibling could arrive", elapsed)
	}
	if !result.Reached || result.Session.ID != children[1].ID {
		t.Fatalf("a set holding a death = %+v", result)
	}
	dead, _ := standingFor(result, children[0].ID)
	if dead.Outcome != WaitDied || dead.Session.Running {
		t.Fatalf("the death was not reported alongside the arrival: %+v", dead)
	}
}

// A single named target is the other half of that rule: with nothing else
// in the set, "everything settled" is "this one died", so the wait still
// returns the moment its pane goes.
func TestWaitOnASetEndsWhenEveryTargetHasSettled(t *testing.T) {
	skipWallClockUnderShort(t)
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two")
	for _, child := range children {
		if err := h.driver.Kill(child.ID); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		Children: true,
		Until:    []string{"finished"},
		Timeout:  30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("a wave with nothing left running parked for %s", elapsed)
	}
	if result.Reached || result.Outcome != WaitDied || len(result.Standing) != 2 {
		t.Fatalf("a wave that died out = %+v", result)
	}
	for _, standing := range result.Standing {
		if standing.Outcome != WaitDied {
			t.Fatalf("a member of a dead wave stands at %+v", standing)
		}
	}
}

// An arrival outranks a death: one child crashing must not hide the one
// that produced the result the parent is waiting for.
func TestWaitOnASetPrefersAnArrivalToADeath(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two")
	if err := h.driver.Kill(children[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateStatus(children[1].ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	// Named states rather than the default resting set, which counts dead
	// as an arrival and would make this test agree with itself.
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		Children: true,
		Until:    []string{"finished"},
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.ID != children[1].ID {
		t.Fatalf("an arrival beside a death = %+v", result)
	}
	dead, _ := standingFor(result, children[0].ID)
	if dead.Outcome != WaitDied {
		t.Fatalf("the death was not reported alongside the arrival: %+v", result.Standing)
	}
}

// A timeout over a set is the same normal answer it is over one session,
// and it is the answer that has to carry the most: nobody arrived, so the
// whole value of the call is what each of them was doing instead.
func TestWaitOnASetTimesOutCarryingEveryMembersState(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two")
	if err := h.store.UpdateStatus(children[1].ID, status.Starting); err != nil {
		t.Fatal(err)
	}
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		Children: true,
		Until:    []string{"finished"},
		Timeout:  700 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("a timeout must not be an error: %v", err)
	}
	if result.Reached || result.Outcome != WaitTimedOut || len(result.Standing) != 2 {
		t.Fatalf("timeout over a set = %+v", result)
	}
	working, _ := standingFor(result, children[0].ID)
	starting, _ := standingFor(result, children[1].ID)
	if working.Session.Status != status.Working || starting.Session.Status != status.Starting {
		t.Fatalf("the standing does not carry each state: %+v", result.Standing)
	}
	if !strings.Contains(FormatWaitResult(result), "0 of 2 reached, 2 still working, 0 died") {
		t.Fatalf("the sentence does not summarise the set: %q", FormatWaitResult(result))
	}
}

// An archived child is off the wave rather than a reason to refuse the
// wait, while an archived id somebody named is still the mistake it was.
func TestWaitOnChildrenSkipsAnArchivedChild(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one", "worker-two")
	if _, err := h.sessions.Archive(h.caller.ID, children[0].ID, true); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		Children: true,
		Until:    []string{"finished"},
		Timeout:  600 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(result.Standing) != 1 || result.Standing[0].Session.ID != children[1].ID {
		t.Fatalf("an archived child is still in the wave: %+v", result.Standing)
	}
	if _, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		SessionIDs: []string{children[0].ID},
		Timeout:    time.Second,
	}); err == nil || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("naming an archived session = %v", err)
	}
}

func TestWaitRefusesASetItCannotResolve(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one")
	for _, refusal := range []struct {
		name string
		opts WaitOptions
		want string
	}{
		{"nothing named", WaitOptions{Timeout: time.Second}, "nothing to wait on"},
		{"both at once", WaitOptions{Children: true, SessionIDs: []string{children[0].ID}, Timeout: time.Second}, "not both"},
		{"itself among them", WaitOptions{SessionIDs: []string{children[0].ID, h.caller.ID}, Timeout: time.Second}, "cannot wait on itself"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			if _, err := h.sessions.Wait(context.Background(), h.caller.ID, refusal.opts); err == nil ||
				!strings.Contains(err.Error(), refusal.want) {
				t.Fatalf("error = %v, want one saying %q", err, refusal.want)
			}
		})
	}
	// A session with no fan-out is told what to do instead of being told a
	// wait failed.
	other, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "childless-agent"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := h.sessions.Wait(context.Background(), other.ID, WaitOptions{Children: true, Timeout: time.Second}); err == nil ||
		!strings.Contains(err.Error(), "no children to wait on") {
		t.Fatalf("waiting on an empty fan-out = %v", err)
	}
}

// The same id twice is one session, and a set that counted it twice would
// report a three-child wave as four.
func TestWaitDedupesNamedSessions(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	children := spawnChildren(t, h, "worker-one")
	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{
		SessionIDs: []string{children[0].ID, children[0].ID},
		Until:      []string{"finished"},
		Timeout:    600 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(result.Standing) != 1 {
		t.Fatalf("one session named twice = %+v", result.Standing)
	}
}

// A message is typed in only once its recipient rests, and the turn it
// starts shows a poll after that. The rest the row reads until then belongs
// to the turn before, so the sender's wait for its handoff must look past it.
func TestWaitLooksPastTheRestItsOwnQueuedMessageIsAboutToEnd(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "resting", Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, worker.ID, "❯")
	if err := h.store.UpdateStatus(worker.ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	sent, err := h.sessions.Send(h.caller.ID, worker.ID, "run the migration", "", false)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Reached || result.Outcome != WaitTimedOut || result.Session.Status != status.Finished {
		t.Fatalf("the wait took the rest before its own message was typed in: %+v", result)
	}

	// Typed in, with the pass that did it yet to write the status: the row
	// still holds the rest it read before typing.
	if err := h.store.MarkDelivered(sent.MessageID, time.Now()); err != nil {
		t.Fatal(err)
	}
	result, err = h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Reached || result.Outcome != WaitTimedOut {
		t.Fatalf("the wait took a status written before its message was typed in: %+v", result)
	}

	// The turn it started has ended.
	if err := h.store.UpdateStatus(worker.ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	result, err = h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Status != status.Finished {
		t.Fatalf("a delivered message still held the wait: %+v", result)
	}
}

// A message the manager gave up on never reached the prompt, so it started
// no turn for the wait to look past.
func TestWaitTakesTheRestAfterItsOwnMessageWasDropped(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "resting", Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := h.store.UpdateStatus(worker.ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	sent, err := h.sessions.Send(h.caller.ID, worker.ID, "run the migration", "", false)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := h.store.MarkDropped(sent.MessageID, time.Now()); err != nil {
		t.Fatal(err)
	}

	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Status != status.Finished {
		t.Fatalf("a dropped message held the wait: %+v", result)
	}
}

// Only the caller's own message says its handoff has not landed. Another
// session's traffic to the same recipient is for that session to wait on.
func TestWaitTakesTheRestWhileAnotherSendersMessageIsQueued(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "resting", Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, worker.ID, "❯")
	if err := h.store.UpdateStatus(worker.ID, status.Finished); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.Enqueue(store.InboxMessage{
		SessionID:   worker.ID,
		SenderID:    "other001",
		SenderName:  "another-coordinator",
		Body:        "run the migration",
		Fingerprint: "run the migration",
		SentAt:      time.Now(),
	}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}

	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Status != status.Finished {
		t.Fatalf("another sender's message held this caller's wait: %+v", result)
	}
}

// A message the manager will not type in never starts the turn the wait
// would look past, so the recipient's state is the answer: here, the dialog
// the caller has to get answered first.
func TestWaitTakesTheDialogThatHoldsItsOwnMessage(t *testing.T) {
	h := newSessionHarness(t)
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "dialog", Name: "worker"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	waitForSessionOutput(t, h.sessions, h.caller.ID, worker.ID, "Enter to confirm")
	if err := h.store.UpdateStatus(worker.ID, status.Waiting); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sessions.Send(h.caller.ID, worker.ID, "run the migration", "", false); err != nil {
		t.Fatalf("Send: %v", err)
	}

	result, err := h.sessions.Wait(context.Background(), h.caller.ID, WaitOptions{SessionIDs: []string{worker.ID}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !result.Reached || result.Session.Status != status.Waiting {
		t.Fatalf("a message held by a dialog kept the wait from the dialog: %+v", result)
	}
}

func TestWaitMarksOnlyTheChildWhoseDigestItReturns(t *testing.T) {
	t.Parallel()
	h := newSessionHarness(t)
	first := childShowing(t, h, h.caller.ID, "child001", "first", "first child finished\n")
	second := childShowing(t, h, h.caller.ID, "child002", "second", "second child finished\n")
	for _, id := range []string{first.ID, second.ID} {
		if err := h.store.UpdateStatus(id, status.Finished); err != nil {
			t.Fatal(err)
		}
	}

	checkSeen := func(wantID string) {
		t.Helper()
		retirable, err := h.store.RetirableChildren(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if wantID == "" {
			if len(retirable) != 0 {
				t.Fatalf("a wait without a digest marked children seen: %+v", retirable)
			}
		} else if len(retirable) != 1 || retirable[0].ID != wantID || retirable[0].Via != store.AbsorbedByRead {
			t.Fatalf("retirable children = %+v, want only %s seen", retirable, wantID)
		}
	}

	opts := WaitOptions{SessionIDs: []string{second.ID, first.ID}, IncludeDigest: true}
	result, err := h.sessions.Wait(t.Context(), h.caller.ID, WaitOptions{
		SessionIDs: opts.SessionIDs, Timeout: time.Millisecond, Until: []string{status.Working}, IncludeDigest: true,
	})
	if err != nil || result.Outcome != WaitTimedOut || result.Digest != nil {
		t.Fatalf("timed-out wait = %+v, %v", result, err)
	}
	checkSeen("")

	result, err = h.sessions.Wait(t.Context(), h.caller.ID, opts)
	if err != nil || !result.Reached || result.Session.ID != second.ID || result.Digest == nil || result.Digest.Result != "" ||
		len(result.Standing) != 2 || result.Standing[0].Outcome != WaitReached || result.Standing[1].Outcome != WaitReached {
		t.Fatalf("wait with a status-only digest = %+v, %v", result, err)
	}
	checkSeen("")

	const conversation = "example-finished"
	const last = "verified the parser changes"
	if err := h.store.UpdateTool(second.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAgentSessionID(second.ID, conversation); err != nil {
		t.Fatal(err)
	}
	h.sessions.claudeHome = t.TempDir()
	(&transcript{lines: []string{strings.TrimSuffix(assistantRecord(last), "\n")}}).
		write(t, h.sessions.claudeHome, conversation)

	result, err = h.sessions.Wait(t.Context(), h.caller.ID, opts)
	if err != nil || !result.Reached || result.Session.ID != second.ID || result.Digest == nil ||
		result.Digest.Result != last || result.Cursor == "" || result.Degraded != "" {
		t.Fatalf("wait with a result digest = %+v, %v", result, err)
	}
	checkSeen(second.ID)
}

func TestWaitKeepsItsOutcomeWhenDigestCaptureFails(t *testing.T) {
	t.Parallel()
	driver, err := tmux.NewWithSocket(tmuxtest.NewSocket("waitdigest"))
	if err != nil {
		t.Skipf("tmux unavailable: %v", err)
	}
	session := Session{ID: "missing1", Running: true, Status: status.Finished}
	result := WaitResult{
		Session: session, Reached: true, Outcome: WaitReached,
		Standing: []WaitStanding{{Session: session, Outcome: WaitReached}},
	}
	// The observation still says running, but this socket has no pane for it.
	s := &Sessions{}
	s.addWaitDigest(&runtime{driver: driver}, store.Session{}, store.Session{ID: session.ID}, &result)
	if result.Outcome != WaitReached || !result.Reached || result.Digest != nil || len(result.Standing) != 1 ||
		!strings.Contains(result.Degraded, "could not be captured") ||
		!strings.Contains(FormatWaitResult(result), result.Degraded) {
		t.Fatalf("wait after capture failure = %+v", result)
	}
}

func TestAPacedHoldReadForksOncePerSessionPerWindow(t *testing.T) {
	reads := map[string]int{}
	holds := pacedHolds(func(id string) (string, error) {
		reads[id]++
		return "dialog", nil
	}, time.Hour)
	for range 8 {
		for _, id := range []string{"a", "b"} {
			if reason, err := holds(id); reason != "dialog" || err != nil {
				t.Fatalf("holds(%s) = %q, %v", id, reason, err)
			}
		}
	}
	if reads["a"] != 1 || reads["b"] != 1 {
		t.Fatalf("reads = %v; want one per session within the window", reads)
	}

	fresh := pacedHolds(func(id string) (string, error) {
		reads[id]++
		return "", nil
	}, 0)
	fresh("a")
	fresh("a")
	if reads["a"] != 3 {
		t.Fatalf("reads[a] = %d; a spent window must read again", reads["a"])
	}
}
