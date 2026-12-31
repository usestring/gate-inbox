package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/opencode"
)

// testWarmer is a warmer on home whose warms are counted, not started,
// with the experiment on and CPU to spare. Its clock starts well past the
// restart grace, so a quiet look can settle at once.
func testWarmer(home string, warms *int) *standbyWarmer {
	w := newStandbyWarmer(home, "acme", func() bool { return true }, func(context.Context, string) (int, error) {
		*warms++
		return 4242, nil
	})
	w.spare = func() bool { return true }
	w.started = time.Now().Add(-time.Hour)
	return w
}

func TestStandbyWarmerNoDemandWarmsNothing(t *testing.T) {
	home := t.TempDir()
	warms := 0
	w := testWarmer(home, &warms)
	w.tick(context.Background())
	w.tick(context.Background())
	if warms != 0 {
		t.Fatalf("a board with no OpenCode launch warmed %d standbys", warms)
	}
	if !w.idle {
		t.Fatal("a quiet board with nothing to retire did not go idle")
	}
}

func TestStandbyWarmerFreshDemandWarms(t *testing.T) {
	home := t.TempDir()
	if err := opencode.TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	warms := 0
	w := testWarmer(home, &warms)
	w.tick(context.Background())
	if warms != 1 || w.warming != 4242 {
		t.Fatalf("warms = %d, warming = %d; want one warm in flight", warms, w.warming)
	}
	// The warm is in flight: the next look waits for it rather than
	// starting another.
	w.tick(context.Background())
	if warms != 1 {
		t.Fatalf("a warm in flight was doubled: %d warms", warms)
	}
}

// A board restarted inside the window keeps warming: the window is the
// marker's time on disk, not the loop's memory.
func TestStandbyWarmerRestartKeepsWindow(t *testing.T) {
	home := t.TempDir()
	if err := opencode.TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	warms := 0
	testWarmer(home, &warms).tick(context.Background())
	restarted := testWarmer(home, &warms)
	restarted.started = time.Now()
	restarted.tick(context.Background())
	if warms != 2 {
		t.Fatalf("warms = %d, want the restarted board to warm too", warms)
	}
}

// When the window closes with a warm still in flight, the warmer starts
// nothing, waits for the warm to record itself and retires it, and only
// then goes idle.
func TestStandbyWarmerExpiredDemandRetiresInFlightWarm(t *testing.T) {
	home := t.TempDir()
	if err := opencode.TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	warms := 0
	w := testWarmer(home, &warms)
	w.tick(context.Background())
	if warms != 1 {
		t.Fatalf("warms = %d, want 1", warms)
	}
	expire(t, home)
	w.tick(context.Background())
	if w.idle || warms != 1 {
		t.Fatalf("idle = %v, warms = %d: the in-flight warm was abandoned or doubled", w.idle, warms)
	}
	// The warm records itself; its server is gone by then, which the
	// retire step treats as a record to forget. A live one ending is
	// opencode.TestRetireIdleStandby.
	recordStandby(t, home, opencode.StandbyState{PID: 1 << 30, URL: "http://127.0.0.1:1", Password: "pw", Supervisor: 4242, Provider: "acme"})
	w.tick(context.Background())
	if _, ok := opencode.StandbyStateAt(home); ok {
		t.Fatal("the warm that finished after the window closed is still recorded")
	}
	w.tick(context.Background())
	if !w.idle || warms != 1 {
		t.Fatalf("idle = %v, warms = %d; want idle with no new warm", w.idle, warms)
	}
}

// Retiring a standby an earlier run left does not end the wait for this
// loop's own warm, which would otherwise record itself after the loop
// went idle and hold its memory until its TTL.
func TestStandbyWarmerQuietKeepsWaitingForOwnWarm(t *testing.T) {
	home := t.TempDir()
	if err := opencode.TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	warms := 0
	w := testWarmer(home, &warms)
	w.tick(context.Background())
	expire(t, home)
	recordStandby(t, home, opencode.StandbyState{PID: 1 << 30, URL: "http://127.0.0.1:1", Password: "pw", Supervisor: 999, Provider: "acme"})
	w.tick(context.Background())
	if w.warmingSince.IsZero() {
		t.Fatal("retiring an earlier run's standby forgot this loop's warm in flight")
	}
	w.tick(context.Background())
	if w.idle {
		t.Fatal("went idle with its own warm still in flight")
	}
}

// A board started inside the restart grace keeps looking for a standby an
// earlier run's warm may yet record, rather than going idle at once.
func TestStandbyWarmerQuietRestartWaitsOutGrace(t *testing.T) {
	home := t.TempDir()
	warms := 0
	w := testWarmer(home, &warms)
	w.started = time.Now()
	w.tick(context.Background())
	if w.idle {
		t.Fatal("went idle before an earlier run's warm could record itself")
	}
	w.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	w.tick(context.Background())
	if !w.idle || warms != 0 {
		t.Fatalf("idle = %v, warms = %d; want idle after the grace with no warm", w.idle, warms)
	}
}

// A launch that could claim the standby touches the demand marker, ready
// standby or not; one on another provider or an unlisted model cannot
// take it and does not.
func TestNoteStandbyDemand(t *testing.T) {
	cfg := config.Config{
		Providers: map[string]config.Provider{
			"acme":  {Models: []string{"m"}, ModelPrefix: "acme/"},
			"other": {Models: []string{"m"}},
		},
		Tools: map[string]config.Tool{"opencode": {Provider: "acme"}},
	}
	for _, model := range []string{"", "acme", "other/m", "acme/unlisted"} {
		home := t.TempDir()
		noteStandbyDemand(home, cfg, model)
		if opencode.StandbyWanted(home, opencode.StandbyDemandWindow, time.Now()) {
			t.Errorf("a launch on %q recorded standby demand", model)
		}
	}
	home := t.TempDir()
	noteStandbyDemand(home, cfg, "acme/m")
	if !opencode.StandbyWanted(home, opencode.StandbyDemandWindow, time.Now()) {
		t.Fatal("a launch that could claim the standby recorded no demand")
	}
}

func expire(t *testing.T, home string) {
	t.Helper()
	old := time.Now().Add(-opencode.StandbyDemandWindow - time.Minute)
	if err := os.Chtimes(filepath.Join(home, "opencode-standby.demand"), old, old); err != nil {
		t.Fatal(err)
	}
}

func recordStandby(t *testing.T, home string, st opencode.StandbyState) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "opencode-standby.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
