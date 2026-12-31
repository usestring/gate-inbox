package opencode

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// No marker is no demand; a touch opens the window, which closes once
// StandbyDemandWindow has passed without another and opens again on the
// next touch.
func TestStandbyDemandWindow(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	if StandbyWanted(home, StandbyDemandWindow, now) {
		t.Fatal("a board with no demand marker wants a standby")
	}
	if err := TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	if !StandbyWanted(home, StandbyDemandWindow, time.Now()) {
		t.Fatal("a launch just now left no demand")
	}
	if StandbyWanted(home, StandbyDemandWindow, time.Now().Add(StandbyDemandWindow+time.Minute)) {
		t.Fatal("demand outlived its window")
	}
	old := time.Now().Add(-StandbyDemandWindow - time.Minute)
	if err := os.Chtimes(standbyDemandPath(home), old, old); err != nil {
		t.Fatal(err)
	}
	if StandbyWanted(home, StandbyDemandWindow, time.Now()) {
		t.Fatal("an expired marker still wants a standby")
	}
	if err := TouchStandbyDemand(home); err != nil {
		t.Fatal(err)
	}
	if !StandbyWanted(home, StandbyDemandWindow, time.Now()) {
		t.Fatal("a touch did not refresh an expired marker")
	}
}

// Retiring with no demand ends a live unclaimed standby the way
// RetireStandby does, forgets a dead one's record, and reports nothing
// to do when none is recorded.
func TestRetireIdleStandby(t *testing.T) {
	bin, _ := fakeOpencode(t)
	home := t.TempDir()
	t.Setenv(PasswordEnv, "standby-pw")
	t.Setenv(fakeProviderEnv, "acme")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, ok := RetireIdleStandby(ctx, home); ok {
		t.Fatal("retired a standby none recorded")
	}

	done := make(chan error, 1)
	go func() { done <- SuperviseStandby(ctx, home, bin, "/shared/config.json", "acme", "fp") }()
	var st StandbyState
	waitFor(t, "the standby to be recorded", func() bool {
		var ok bool
		st, ok = StandbyStateAt(home)
		return ok
	})
	if retired, ok := RetireIdleStandby(ctx, home); !ok || retired.PID != st.PID {
		t.Fatalf("retired %+v, %v; want the recorded standby", retired.PID, ok)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervisor = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not exit after its idle standby was retired")
	}
	if st.Alive(context.Background()) {
		t.Fatal("a retired idle standby is still serving")
	}
	if StandbyClaimedFrom(home, st.Supervisor) {
		t.Fatal("retiring an idle standby recorded a claim")
	}

	// A record whose server has gone is only forgotten.
	dead := StandbyState{PID: 1 << 30, URL: "http://127.0.0.1:1", Password: "pw", Provider: "acme"}
	writeState(t, home, dead)
	if _, ok := RetireIdleStandby(ctx, home); !ok {
		t.Fatal("a dead standby's record was not reported")
	}
	if _, ok := StandbyStateAt(home); ok {
		t.Fatal("a dead standby is still recorded")
	}
}

func writeState(t *testing.T, home string, st StandbyState) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(standbyStatePath(home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
