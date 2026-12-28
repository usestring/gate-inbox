package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// Outside tmux and with no UTF-8 locale, tmux prints a tab in a read as "_".
// Every read split on tabs then parsed nothing, and Kill, finding no window of
// the agent's own, renamed its session away with the agent still running.
func TestReadsKeepTheirTabsWithNoUTF8Locale(t *testing.T) {
	for _, direct := range []string{"0", "1"} {
		t.Run("direct="+direct, func(t *testing.T) {
			t.Setenv(directKillSwitch, direct)
			t.Setenv("LC_ALL", "")
			t.Setenv("LC_CTYPE", "")
			t.Setenv("LANG", "C")
			driver := requireTmux(t)
			id := createManaged(t, driver, "nolocale"+direct, "cat")
			before := DirectCounts()["display-message"]
			out, err := driver.run("display-message", "-p", "-t", "="+SessionName(id)+":", "#{session_name}\t#{window_id}")
			if err != nil {
				t.Fatalf("display-message: %v", err)
			}
			if !strings.Contains(out, "\t") {
				t.Fatalf("display-message printed %q, its tab lost", out)
			}
			if direct == "1" && DirectCounts()["display-message"] == before {
				t.Fatal("the read did not go through the direct client")
			}

			own, err := driver.PaneID(id)
			if err != nil {
				t.Fatalf("PaneID: %v", err)
			}
			if err := driver.Kill(id); err != nil {
				t.Fatalf("Kill: %v", err)
			}
			waitGone(t, driver, id)
			if paneAlive(t, driver, own) {
				t.Fatalf("Kill left the agent's pane %s running", own)
			}
			if leftoverExists(driver, id) {
				t.Fatalf("Kill renamed the session to %s instead of ending it", leftoverName(id))
			}
		})
	}
}

// The flag is the reading client's alone. A server the board starts keeps the
// environment it was started in, which every pane begins from, and a client
// on the operator's terminal keeps tmux's own UTF-8 rule.
func TestUTF8ReadsLeaveSessionsAndTerminalsAlone(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")
	t.Setenv("LANG", "C")
	requireTmux(t)
	driver, err := NewWithSocket(tmuxtest.Socket(t, "localeenv"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.CloseCaptureClients)
	id := createManaged(t, driver, "localeenv", "cat")
	out, err := tmuxOn(driver.socket, "show-environment", "-g").Output()
	if err != nil {
		t.Fatalf("show-environment: %v", err)
	}
	if got, want := localeVars(strings.Split(string(out), "\n")), localeVars(tmuxtest.Environ()); !slices.Equal(got, want) {
		t.Fatalf("the server's locale is %q, want the board's %q", got, want)
	}
	if args := driver.AttachCommand(id).Args; slices.Contains(args, utf8Client) {
		t.Fatalf("the attach %q forces UTF-8 on the operator's terminal", args)
	}
}

func localeVars(environ []string) []string {
	var vars []string
	for _, kv := range environ {
		if strings.HasPrefix(kv, "LANG=") || strings.HasPrefix(kv, "LC_") {
			vars = append(vars, kv)
		}
	}
	slices.Sort(vars)
	return vars
}

// A window list Kill cannot read is a failure, not a session whose own window
// has closed: reading it as one renames a live agent away.
func TestKillRefusesAWindowListItCannotRead(t *testing.T) {
	t.Setenv(directKillSwitch, "0")
	driver := requireTmux(t)
	id := createManaged(t, driver, "killunread", "cat")
	own, err := driver.PaneID(id)
	if err != nil {
		t.Fatalf("PaneID: %v", err)
	}
	shim := filepath.Join(t.TempDir(), "tmux")
	script := "#!/bin/sh\nout=$(" + ShellQuote(driver.bin) + " \"$@\" 2>&1)\nrc=$?\nprintf '%s\\n' \"$out\" | tr '\\t' _\nexit $rc\n"
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	real := driver.bin
	driver.bin = shim
	err = driver.Kill(id)
	driver.bin = real
	if err == nil {
		t.Fatal("Kill succeeded on a window list it could not read")
	}
	if !paneAlive(t, driver, own) {
		t.Fatal("Kill ended the pane after failing")
	}
	if leftoverExists(driver, id) {
		t.Fatalf("Kill renamed the session to %s", leftoverName(id))
	}
}
