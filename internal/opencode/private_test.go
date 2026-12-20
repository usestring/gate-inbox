package opencode

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A session on a provider gets a private server started ahead of its TUI,
// which opens only once that server serves the provider, so the TUI starts
// on the session's model; the server goes once the TUI is done with it.
func TestThePrivateServerServesTheProviderBeforeTheTUIOpens(t *testing.T) {
	bin, _ := fakeOpencode(t)
	t.Setenv(fakeProviderEnv, "acme")
	t.Setenv(fakeProviderEnv+"_DELAY", "400ms")
	t.Setenv(PasswordEnv, "leaked")
	attach := Attach{Home: t.TempDir(), Row: "rowA", Model: "acme/model-x", Dir: t.TempDir(), Argv: []string{bin, "--auto"}}
	start := time.Now()
	private, err := attach.StartPrivate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 400*time.Millisecond {
		t.Fatalf("StartPrivate returned after %v, before the provider loaded", waited)
	}
	// It answers to the password it was started with, not the one in the
	// launching environment.
	if !private.serves(context.Background(), "acme") || private.Password == "leaked" {
		t.Fatalf("server %+v does not serve acme on its own password", private.Server)
	}
	argv, env := private.TUI(attach.Standalone())
	if want := []string{bin, "--auto", "--server", private.URL}; !slices.Equal(argv, want) {
		t.Fatalf("TUI argv = %q, want %q", argv, want)
	}
	if env[PasswordEnv] != private.Password {
		t.Fatalf("TUI env = %v", env)
	}
	private.Stop()
	if private.serves(context.Background(), "acme") {
		t.Fatal("the server still answers after Stop")
	}
	if _, err := os.Stat(private.log); !os.IsNotExist(err) {
		t.Fatalf("server log left behind: %v", err)
	}
}

func TestAPrivateServerThatCannotStartIsReported(t *testing.T) {
	bin, _ := fakeOpencode(t)
	if _, err := (Attach{Home: t.TempDir(), Model: "model-x", Argv: []string{bin}}).StartPrivate(context.Background()); err == nil {
		t.Error("a model with no provider started a server")
	}
	t.Setenv(fakeProviderEnv+"_EXIT", "1")
	// Its exit is noticed at once, not when the wait for it to load runs out:
	// a context far shorter than that wait bounds the test either way.
	ctx, cancel := context.WithTimeout(context.Background(), privateReady/3)
	defer cancel()
	_, err := (Attach{Home: t.TempDir(), Model: "acme/model-x", Dir: t.TempDir(), Argv: []string{bin}}).StartPrivate(ctx)
	if err == nil || !strings.Contains(err.Error(), "exited at start") {
		t.Errorf("a server that exited at start was reported as %v", err)
	}
	// The reason the server printed goes with the error, not into a log
	// cleanup deletes: it is the only account of the failure the pane
	// shows before its TUI overwrites it.
	if err == nil || !strings.Contains(err.Error(), "cannot load the provider config") {
		t.Errorf("a server that exited at start reported %v, without its log tail", err)
	}
}
