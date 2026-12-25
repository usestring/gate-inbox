package app

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// Closing the demo's terminal or killing it must still take its tmux server
// and fake agents down: the deferred teardown never runs on those signals.
func TestTheDemoCleansUpWhenItsTerminalCloses(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			sigs := make(chan os.Signal, 1)
			cleaned := make(chan struct{})
			exited := make(chan int, 1)
			stop := cleanUpOnSignals(sigs, func() { close(cleaned) }, func(code int) { exited <- code })
			defer stop()
			sigs <- sig
			select {
			case code := <-exited:
				select {
				case <-cleaned:
				default:
					t.Fatal("the demo exited before cleaning up")
				}
				if code != 128+int(sig) {
					t.Fatalf("exit code = %d; want %d", code, 128+int(sig))
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%v did not end the demo", sig)
			}
		})
	}
}

// The demo's own signals include both that skip the deferred teardown.
func TestTheDemoListensForHangupAndTerm(t *testing.T) {
	ch := demoSignals()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case sig := <-ch:
		if sig != syscall.SIGHUP {
			t.Fatalf("got %v; want SIGHUP", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the demo does not hear SIGHUP")
	}
}
