package tmux

import (
	"os"
	"strings"
	"testing"
	"time"
)

// panesDriver is a Driver over a tmux whose first capture shows before and
// every later one shows after: the pane as it was ahead of the paste, and as
// it is drawn once the paste lands.
func panesDriver(t *testing.T, window time.Duration, before, after string) (*Driver, string) {
	t.Helper()
	dir := t.TempDir()
	callLog := dir + "/calls"
	stub := dir + "/tmux"
	for name, pane := range map[string]string{"before": before, "after": after} {
		if err := os.WriteFile(dir+"/"+name, []byte(pane), 0o600); err != nil {
			t.Fatalf("pane: %v", err)
		}
	}
	script := "#!/bin/sh\necho \"$@\" >> " + ShellQuote(callLog) + "\n" +
		"case \"$*\" in *capture-pane*)\n" +
		"  if [ \"$(grep -c capture-pane " + ShellQuote(callLog) + ")\" = 1 ]; then cat " + ShellQuote(dir+"/before") +
		"; else cat " + ShellQuote(dir+"/after") + "; fi;;\nesac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	// The direct client would read testSocket's real panes past the stub.
	t.Setenv(directKillSwitch, "0")
	return &Driver{bin: stub, socket: testSocket, echoWaitOverride: window}, callLog
}

// longMessage is long enough that every agent collapses it, so its opening
// never reaches the screen.
var longMessage = strings.Repeat("a message from another agent, long enough to collapse\n", 20)

// An agent that collapses a long paste into a label never shows the text, so
// waiting for the text alone holds every long send for the full window. The
// label is drawn once the paste has been read, which is all the wait is for.
func TestSendTextSubmitsOnceTheAgentDrawsACollapsedPasteLabel(t *testing.T) {
	cases := []struct {
		name          string
		before, after string
	}{
		{"claude", "❯ \n", "❯ [Pasted text #2 +20 lines]\n"},
		{"opencode", "┃  Ask anything\n", "┃  [Pasted ~20 lines]\n"},
		{"codex", "› Ask Codex to do anything\n", "› [Pasted Content 1080 chars]\n"},
		{"pi", "────────\n\n────────\n", "────────\n[paste #1 +20 lines]\n────────\n"},
		{"pi by size", "────────\n\n────────\n", "────────\n[paste #2 1080 chars]\n────────\n"},
		// OpenCode labels two pastes of the same size identically, so only a
		// count tells the second from the first.
		{"opencode second paste", "┃  [Pasted ~20 lines]\n", "┃  [Pasted ~20 lines] [Pasted ~20 lines]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A pane whose label went unnoticed would hold the Enter this long.
			const window = 5 * time.Second
			driver, callLog := panesDriver(t, window, tc.before, tc.after)

			start := time.Now()
			if err := driver.SendText("x1", longMessage); err != nil {
				t.Fatalf("SendText: %v", err)
			}
			if elapsed := time.Since(start); elapsed >= echoWait {
				t.Fatalf("Enter went out after %v, want it well inside the production %v window once the label is drawn", elapsed, echoWait)
			}
			if calls := stubCalls(t, callLog); !strings.Contains(calls, "send-keys -t gi_x1 Enter") {
				t.Fatalf("Enter never sent, calls:\n%s", calls)
			}
		})
	}
}

// Nothing new on screen proves nothing was read: a pane that draws nothing,
// or only a label an earlier paste left in view, still gets the whole window.
func TestSendTextWaitsOutTheWindowWithoutANewLabel(t *testing.T) {
	cases := []struct {
		name          string
		before, after string
	}{
		{"nothing drawn", "❯ \n", "❯ \n"},
		{"earlier label in view", "> [Pasted text #1 +5 lines]\n❯ \n", "> [Pasted text #1 +5 lines]\n❯ \n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Overridden rather than waited out; the production length is
			// pinned by TestPasteWindowDefaultsToTheProductionEchoWait.
			const window = 500 * time.Millisecond
			driver, callLog := panesDriver(t, window, tc.before, tc.after)

			start := time.Now()
			if err := driver.SendText("x1", longMessage); err != nil {
				t.Fatalf("SendText: %v", err)
			}
			if elapsed := time.Since(start); elapsed < window {
				t.Fatalf("Enter went out after %v, want the pane to get its full %v", elapsed, window)
			}
			if calls := stubCalls(t, callLog); !strings.Contains(calls, "send-keys -t gi_x1 Enter") {
				t.Fatalf("Enter never sent, calls:\n%s", calls)
			}
		})
	}
}
