package opencode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A warmed standby records itself only once its provider has loaded,
// refuses the wrong provider without being consumed, is claimed by
// exactly one launch, and ends with that session.
func TestStandbyClaimAttachAndStop(t *testing.T) {
	bin, requests := fakeOpencode(t)
	home := t.TempDir()
	t.Setenv(PasswordEnv, "standby-pw")
	t.Setenv(fakeProviderEnv, "acme")
	t.Setenv(fakeProviderEnv+"_DELAY", "200ms")
	t.Setenv("GATE_INBOX_SESSION_ID", "rowA")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- SuperviseStandby(ctx, home, bin, "/shared/config.json", "acme", "sum1") }()

	waitFor(t, "the standby to be recorded", func() bool {
		_, ok := StandbyStateAt(home)
		return ok
	})
	if _, err := ClaimStandby(ctx, home, "other", "sum1"); err == nil {
		t.Fatal("claimed a standby for the wrong provider")
	}
	if _, err := ClaimStandby(ctx, home, "acme", "sum2"); err == nil {
		t.Fatal("claimed a standby wired from another profile")
	}
	if _, ok := StandbyStateAt(home); !ok {
		t.Fatal("a refused claim consumed the standby")
	}
	sb, err := ClaimStandby(ctx, home, "acme", "sum1")
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop()
	if _, err := ClaimStandby(ctx, home, "acme", "sum1"); err == nil {
		t.Fatal("claimed the same standby twice")
	}
	if !ClaimedStandbyPID(home, sb.PID) || ClaimedStandbyPID(home, sb.PID+1) {
		t.Fatal("ClaimedStandbyPID does not name exactly the claimed server")
	}
	if sb.Supervisor <= 0 || !StandbyClaimedFrom(home, sb.Supervisor) || StandbyClaimedFrom(home, sb.Supervisor+1) {
		t.Fatalf("StandbyClaimedFrom does not name exactly the claimed standby's supervisor %d", sb.Supervisor)
	}

	attach := Attach{Home: home, Exe: testExe(t), Row: "rowA", Model: "acme/model-x", Dir: "/work/a", Argv: []string{bin}}
	argv, env, err := attach.OnStandby(ctx, sb.Server())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{bin, "--session", "ses_fake1", "--server", sb.URL}; !slices.Equal(argv, want) {
		t.Fatalf("argv = %q, want %q", argv, want)
	}
	if env[PasswordEnv] != "standby-pw" {
		t.Fatalf("TUI env = %v", env)
	}
	if row, ok := BoundRow(home, "ses_fake1"); !ok || row != "rowA" {
		t.Fatalf("BoundRow = %q %v, want rowA", row, ok)
	}
	if raw, err := os.ReadFile(requests); err != nil || len(raw) == 0 {
		t.Fatalf("session requests = %q, %v", raw, err)
	}

	sb.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervisor = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not exit after the standby stopped")
	}
	if _, ok := StandbyStateAt(home); ok {
		t.Fatal("standby state survived its server")
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "opencode-standby.*.claimed")); len(matches) != 0 {
		t.Fatalf("claimed files survived: %v", matches)
	}
	if ClaimedStandbyPID(home, sb.PID) {
		t.Fatal("a stopped standby is still named a claimed server")
	}
	// A claim the warmer missed is still its warm's success once the
	// session has ended.
	if !StandbyClaimedFrom(home, sb.Supervisor) {
		t.Fatal("the claim record did not outlive the claimed standby")
	}
}

// With nothing recorded, or a recorded server that is not serving, a
// claim fails and leaves nothing claimed behind.
func TestClaimStandbyMissingOrDead(t *testing.T) {
	home := t.TempDir()
	if _, err := ClaimStandby(context.Background(), home, "acme", ""); err == nil {
		t.Fatal("claimed a standby that was never recorded")
	}
	st := StandbyState{PID: 1, URL: "http://127.0.0.1:1", Password: "pw", Provider: "acme"}
	raw, _ := json.Marshal(st)
	if err := os.WriteFile(standbyStatePath(home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimStandby(context.Background(), home, "acme", ""); err == nil {
		t.Fatal("claimed a dead standby")
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "opencode-standby.*.claimed")); len(matches) != 0 {
		t.Fatalf("a failed claim left claimed files: %v", matches)
	}
	if _, err := os.Stat(standbyLastClaimPath(home)); err == nil {
		t.Fatal("a failed claim was recorded as a claim")
	}
}

// A standby wired from a profile since changed is retired: its server
// ends, its supervisor exits cleanly, and nothing records it as a claim.
func TestRetireStandby(t *testing.T) {
	bin, _ := fakeOpencode(t)
	home := t.TempDir()
	t.Setenv(PasswordEnv, "standby-pw")
	t.Setenv(fakeProviderEnv, "acme")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- SuperviseStandby(ctx, home, bin, "/shared/config.json", "acme", "old") }()

	var st StandbyState
	waitFor(t, "the standby to be recorded", func() bool {
		var ok bool
		st, ok = StandbyStateAt(home)
		return ok
	})
	if st.Fingerprint != "old" {
		t.Fatalf("recorded fingerprint = %q, want old", st.Fingerprint)
	}
	RetireStandby(home, st.PID+1)
	if _, ok := StandbyStateAt(home); !ok {
		t.Fatal("retiring another pid touched this standby")
	}
	RetireStandby(home, st.PID)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervisor = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not exit after the standby was retired")
	}
	if st.Alive(context.Background()) {
		t.Fatal("a retired standby's server is still serving")
	}
	if _, ok := StandbyStateAt(home); ok {
		t.Fatal("a retired standby is still recorded")
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "opencode-standby.*.claimed")); len(matches) != 0 {
		t.Fatalf("a retired standby left claimed files: %v", matches)
	}
	if StandbyClaimedFrom(home, st.Supervisor) {
		t.Fatal("a retired standby was recorded as claimed")
	}
}
