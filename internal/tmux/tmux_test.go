// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// testSocket is an isolated tmux server for this package's tests, so they
// never touch the default socket where the user's shell tmux and live agents
// live. TestMain tears it down before and after the run, so the name must be
// unique per process: a fixed one let concurrent checkouts kill-server each
// other's tests, which reads as an unrelated flake.
var testSocket = tmuxtest.NewSocket("tmux")

// TestMain kills any leftover test server so each run starts and ends clean.
// The anchor session then holds the server up for the whole run: tests kill
// their sessions in cleanup, and a server whose last session dies begins an
// exit-empty shutdown that takes the next test's fresh session down with it
// ("server exited unexpectedly").
func TestMain(m *testing.M) {
	// A re-run of this binary as one of the login-probe helpers ends here.
	runLaunchshellHelper()
	// startOtherProcess runs this binary again as a second Gate Inbox
	// process, with the tmux binary, the session and the socket as its
	// arguments.
	if action := os.Getenv(otherProcessEnv); action != "" {
		os.Exit(repeatUntilStdinCloses(&Driver{bin: os.Args[1], socket: os.Args[3]}, action, os.Args[2]))
	}
	// Every pane here runs its launch script under $SHELL, so the operator's
	// own interactive shell decides what a captured pane contains: a themed
	// zsh paints a prompt over the marker a test is looking for, and one
	// sourcing oh-my-zsh chdirs while it starts, so #{pane_current_path}
	// answers ~/.oh-my-zsh to whoever reads it first. A login /bin/sh draws
	// nothing and never moves.
	os.Setenv("SHELL", "/bin/sh")
	// The test server copies this process's environment into its global one,
	// and a terminal that exports COLORFGBG -- 15;0 is a common dark theme --
	// then fails TestUnownedThemeLandsOnTheSessionAlone, which reads that
	// global value to prove a theme push never wrote it.
	os.Unsetenv("COLORFGBG")
	// tmuxtest.Guard clears the inherited TMUX/TMUX_PANE -- which would
	// otherwise point Resize, PrepareAttach and the visibility read at the
	// operator's own pane on tmux's default server -- sweeps strays from
	// earlier runs, and afterwards takes this run's server down along with
	// the control clients that outlive it. A client is a process and
	// kill-server cannot collect one whose server has already gone, which is
	// why this package kept leaving them behind.
	// TestNoInheritedTmuxEnvironment keeps the environment half honest.
	os.Exit(tmuxtest.Guard(testSocket, func() int {
		// Without tmux the run still starts: each test skips through its
		// own requireTmux. With tmux, a run that could not plant the
		// anchor would pass or flake on luck, so it stops instead.
		if _, err := exec.LookPath("tmux"); err == nil {
			if out, err := tmuxCmd("new-session", "-d", "-s", "anchor").CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "anchor session: %v: %s\n", err, out)
				os.Exit(1)
			}
		}
		return m.Run()
	}))
}

// tmuxCmd builds a raw tmux command aimed at the test socket.
func tmuxCmd(args ...string) *exec.Cmd {
	return tmuxOn(testSocket, args...)
}

func requireTmux(t *testing.T) *Driver {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	driver, err := NewWithSocket(testSocket)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Every capture opens a pooled control-mode client -- a process -- and
	// the driver holds it until this runs. Registered here rather than at
	// each call site because that is where it kept being forgotten.
	t.Cleanup(driver.CloseCaptureClients)
	return driver
}

// waitForDriverPane blocks until a managed pane has drawn want, which is how
// a test waits for the program in it to have reached a known point rather
// than for a duration that happened to be long enough once.
func waitForDriverPane(t *testing.T, driver *Driver, id, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var pane string
	for time.Now().Before(deadline) {
		var err error
		if pane, err = driver.CapturePane(id); err == nil && strings.Contains(pane, want) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("pane %s never drew %q:\n%s", id, want, pane)
}

func windowSizeOption(t *testing.T, id string) string {
	t.Helper()
	out, err := tmuxCmd("show-window-options", "-v", "-t", "gi_"+id, "window-size").CombinedOutput()
	if err != nil {
		t.Fatalf("show-window-options: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// The delivery gate asks tmux whether a person has typed into a session
// lately, so the answer must not be moved by what the manager itself does
// to the pane: a paste and a send-keys are how a message is delivered, and
// they would otherwise hold the next one. A session that no client has
// touched reports no keystroke at all rather than its creation time.
func TestSessionInputAtIgnoresWhatTheManagerTypes(t *testing.T) {
	driver := requireTmux(t)
	id := "input" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 100, 30); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if at, err := driver.SessionInputAt(id); err != nil || !at.IsZero() {
		t.Fatalf("a session nobody touched reports input at %v, err %v", at, err)
	}
	// The stamp has one-second resolution, so a keystroke in the creation
	// second would be indistinguishable from none; a real one cannot be
	// sent from here, but the manager's own writes can, past that second.
	time.Sleep(1100 * time.Millisecond)
	if err := driver.SendKeys(id, "x"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := driver.Paste(id, "pasted"); err != nil {
		t.Fatalf("Paste: %v", err)
	}
	if at, err := driver.SessionInputAt(id); err != nil || !at.IsZero() {
		t.Fatalf("the manager's own writes moved the session's input stamp to %v, err %v", at, err)
	}
}

// Resize pins the detached window to a manual size for the preview, and
// PrepareAttach flips it back to auto so the attaching client fills it
// instead of leaving tmux's dotted out-of-bounds overlay on the right.
func TestPrepareAttachRestoresAutoSize(t *testing.T) {
	driver := requireTmux(t)
	id := "attach" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 100, 30); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if err := driver.Resize(id, 80, 24); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if got := windowSizeOption(t, id); got != "manual" {
		t.Fatalf("after Resize, window-size = %q, want manual", got)
	}

	if err := driver.PrepareAttach(id); err != nil {
		t.Fatalf("PrepareAttach: %v", err)
	}
	want := "latest"
	if driver.attachSizeLargest.Load() {
		want = "largest"
	}
	if got := windowSizeOption(t, id); got != want {
		t.Fatalf("after PrepareAttach, window-size = %q, want %q", got, want)
	}
}

// A pre-3.1 server rejects window-size "latest" with "unknown value";
// PrepareAttach must retry with "largest" and remember the verdict. A stub
// tmux that rejects "latest" stands in for the old server and logs its
// calls, so the test also proves the second attach skips the doomed try.
func TestPrepareAttachFallsBackWhenLatestRejected(t *testing.T) {
	dir := t.TempDir()
	callLog := dir + "/calls"
	stub := dir + "/tmux"
	script := "#!/bin/sh\necho \"$@\" >> " + callLog + "\ncase \"$*\" in *latest*) echo 'unknown value: latest' >&2; exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	driver := &Driver{bin: stub, socket: testSocket}

	if err := driver.PrepareAttach("x1"); err != nil {
		t.Fatalf("PrepareAttach with rejecting server: %v", err)
	}
	if err := driver.PrepareAttach("x1"); err != nil {
		t.Fatalf("second PrepareAttach: %v", err)
	}
	logged, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	calls := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(calls) != 3 {
		t.Fatalf("got %d tmux calls, want 3 (latest, largest, largest):\n%s", len(calls), logged)
	}
	for i, wantValue := range []string{"latest", "largest", "largest"} {
		if !strings.HasSuffix(calls[i], "window-size "+wantValue) {
			t.Fatalf("call %d = %q, want window-size %s", i, calls[i], wantValue)
		}
	}
}

// resolvedOption's global fallback can fail on its own (no server, a
// stale socket); that error must reach the caller, not just the
// session-scoped read's.
func TestResolvedOptionPropagatesTheGlobalFallbackError(t *testing.T) {
	dir := t.TempDir()
	stub := dir + "/tmux"
	script := "#!/bin/sh\ncase \"$*\" in *'-g -v prefix'*) echo 'no server running' >&2; exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	driver := &Driver{bin: stub, socket: testSocket}

	if _, err := driver.resolvedOption("x1", "prefix"); err == nil {
		t.Fatal("resolvedOption should propagate the global fallback's error")
	}
}

// With no server up, list-keys still answers from a server that exits
// straight after, and only the command list finds none. That is not an
// error: Create installs the bindings once a session starts the server.
func TestEnsureBindingsIgnoresAMissingServer(t *testing.T) {
	dir := t.TempDir()
	stub := dir + "/tmux"
	script := "#!/bin/sh\ncase \"$*\" in *list-keys*) exit 0;; esac\necho 'no server running on /tmp/gate-inbox' >&2; exit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	driver := &Driver{bin: stub, socket: testSocket}

	if err := driver.EnsureBindings(); err != nil {
		t.Fatalf("EnsureBindings with no server: %v", err)
	}
}

func TestSetLabelNeutralizesFormatStrings(t *testing.T) {
	driver := requireTmux(t)
	id := "lbl" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	marker := "/tmp/gi-injection-" + id
	if err := driver.SetLabel(id, "evil #(touch "+marker+") name"); err != nil {
		t.Fatalf("SetLabel: %v", err)
	}
	rendered, err := tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-left}").CombinedOutput()
	if err != nil {
		t.Fatalf("display-message: %v", err)
	}
	if !strings.Contains(string(rendered), "#(touch") {
		t.Fatalf("format string should render literally, got %q", rendered)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		os.Remove(marker)
		t.Fatal("injection executed: marker file was created")
	}
}

func TestSendText(t *testing.T) {
	driver := requireTmux(t)
	id := "send" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "cat", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if err := driver.SendText(id, "hello world"); err != nil {
		t.Fatalf("SendText: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var pane string
	for time.Now().Before(deadline) {
		var err error
		pane, err = driver.CapturePane(id)
		if err != nil {
			t.Fatalf("CapturePane: %v", err)
		}
		if strings.Contains(pane, "hello world") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(pane, "hello world") {
		t.Fatalf("cat should echo the sent line, pane: %q", pane)
	}
}

// pasteReady follows the paste-mode request, so a pane showing it has bracketed paste on.
const pasteReady = "paste-ready"

func TestSendTextKeepsEnterOutsideBracketedPaste(t *testing.T) {
	driver := requireTmux(t)
	id := "bracket" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	marker := "/tmp/gi-bracket-" + id
	t.Cleanup(func() { os.Remove(marker) })

	text := "hello world"
	want := "\x1b[200~" + text + "\x1b[201~\r"
	// The pane prints a marker immediately after asking for bracketed-paste
	// mode. tmux consumes that pty stream in order, so the marker appearing
	// on screen is proof it has already applied the mode -- which a fixed
	// sleep only guessed at, and guessed wrong on a loaded CI runner, where
	// the message went out before the shell had run the printf at all.
	const ready = "bracket-ready"
	command := "stty raw -echo; printf '\\033[?2004h'; printf '" + ready + "\\r\\n'; dd bs=1 count=" +
		strconv.Itoa(len(want)) + " of=" + ShellQuote(marker) + " 2>/dev/null"
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	waitForDriverPane(t, driver, id, ready)
	if err := driver.SendText(id, text); err != nil {
		t.Fatalf("SendText: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := os.ReadFile(marker)
		if err == nil && string(got) == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, _ := os.ReadFile(marker)
	t.Fatalf("pane input = %q, want bracketed paste followed by Enter %q", got, want)
}

// A pane too busy to read between the two writes takes the carriage return
// as part of the bracketed paste, so the Enter has to reach it as a read of
// its own, however late the pane gets around to reading.
func TestSendTextSubmitsIntoAPaneThatReadsLate(t *testing.T) {
	driver := requireTmux(t)
	id := "late" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	reads := "/tmp/gi-late-" + id
	t.Cleanup(func() { os.Remove(reads) })

	// Opens on a blank line, which still has to be waited for.
	text := "\nhello world"
	// Stalls before its first read, then logs each read between pipes and
	// echoes it back so the pane shows what it took.
	// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
	command := "stty raw -echo; printf '\\033[?2004h" + pasteReady + "'; sleep 0.4; " +
		"while :; do dd bs=4096 count=1 2>/dev/null | tee -a " + ShellQuote(reads) +
		"; printf '|' >> " + ShellQuote(reads) + "; done"
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	waitForDriverPane(t, driver, id, pasteReady)
	if err := driver.SendText(id, text); err != nil {
		t.Fatalf("SendText: %v", err)
	}

	want := "\x1b[201~|\r"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(reads); err == nil && strings.Contains(string(got), want) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, _ := os.ReadFile(reads)
	t.Fatalf("pane reads = %q, want the paste to end a read (%q) before the Enter", got, want)
}

// A capture that fails leaves no baseline to measure the paste against, and
// text already on screen would pass for it, so the Enter waits the window out
// rather than matching against nothing.
func TestSendTextWaitsOutTheWindowWhenTheBaselineCaptureFails(t *testing.T) {
	dir := t.TempDir()
	callLog := dir + "/calls"
	stub := dir + "/tmux"
	// Fails the first capture, then answers every later one with a pane that
	// already holds the message.
	script := "#!/bin/sh\necho \"$@\" >> " + callLog + "\n" +
		"case \"$*\" in *capture-pane*)\n" +
		"  [ \"$(grep -c capture-pane " + callLog + ")\" = 1 ] && exit 1\n" +
		"  echo 'hello world';;\nesac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	// Overridden rather than waited out; the production length is pinned by
	// TestPasteWindowDefaultsToTheProductionEchoWait. The floor is the
	// ~100ms SendText spends forking this stub: a window under that would be
	// satisfied by the overhead alone and would hold with the wait deleted.
	// The ceiling is what catches that happening on a slower machine.
	window := 500 * time.Millisecond
	driver := &Driver{bin: stub, socket: testSocket, echoWaitOverride: window}

	start := time.Now()
	if err := driver.SendText("x1", "hello world"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < window {
		t.Fatalf("Enter went out after %v, want the pane to get its full %v", elapsed, window)
	}
	if elapsed > window+400*time.Millisecond {
		t.Fatalf("SendText took %v for a %v window: the overhead can now satisfy the lower bound by itself, so this can no longer tell a waited window from a deleted one", elapsed, window)
	}
	logged, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	if !strings.Contains(string(logged), "send-keys -t gi_x1 Enter") {
		t.Fatalf("Enter never sent, calls:\n%s", logged)
	}
}

// The override above only means anything while a Driver nobody overrode
// still gives the pane the production window, so that default is pinned
// here. The length is pinned too: overriding it in the one test that used to
// wait it out means a bad edit to the constant would otherwise stall every
// send with nothing left in the suite to notice.
func TestPasteWindowDefaultsToTheProductionEchoWait(t *testing.T) {
	var driver Driver
	if got := driver.pasteWindow(); got != echoWait {
		t.Fatalf("a Driver with no override gives the pane %v, want the production %v", got, echoWait)
	}
	if echoWait != time.Second {
		t.Fatalf("echoWait = %v: a pane that never echoes blocks a send for this long, so changing it is a deliberate act", echoWait)
	}
}

// A clipboard paste forwarded into a focused pane must arrive inside the
// pane's bracketed-paste markers with no Enter after it, so agent composers
// keep multi-line text instead of submitting on the first newline.
func TestPasteDeliversWithoutSubmitting(t *testing.T) {
	driver := requireTmux(t)
	id := "paste" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	marker := "/tmp/gi-paste-nosubmit-" + id
	t.Cleanup(func() { os.Remove(marker) })

	text := "first line\nsecond line\n"
	// paste-buffer converts newlines to carriage returns, the same bytes a
	// terminal emits when pasting; composers read them as line breaks.
	want := "\x1b[200~first line\rsecond line\r\x1b[201~"
	command := "stty raw -echo; printf '\\033[?2004h" + pasteReady + "'; dd bs=1 count=" +
		strconv.Itoa(len(want)+1) + " of=" + ShellQuote(marker) + " 2>/dev/null"
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	waitForDriverPane(t, driver, id, pasteReady)
	if err := driver.Paste(id, text); err != nil {
		t.Fatalf("Paste: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := os.ReadFile(marker)
		if err == nil && string(got) == want {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got, _ := os.ReadFile(marker); string(got) != want {
		t.Fatalf("pane input = %q, want bracketed paste %q", got, want)
	}
	// dd is still waiting for one more byte; a stray Enter would land now.
	time.Sleep(300 * time.Millisecond)
	if got, _ := os.ReadFile(marker); string(got) != want {
		t.Fatalf("pane received extra input after the paste: %q", got)
	}
}

// A board extension's message runs to 64 KiB; a paste that size has to
// arrive whole, where send-keys would have stopped at around a kilobyte.
func TestPasteDeliversALargeMessageWhole(t *testing.T) {
	driver := requireTmux(t)
	id := "bigpaste" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	marker := filepath.Join(t.TempDir(), "pane-input")

	text := strings.Repeat("a line the extension has to send\n", (64<<10)/33+1)
	want := "\x1b[200~" + strings.ReplaceAll(text, "\n", "\r") + "\x1b[201~"
	command := "stty raw -echo; printf '\\033[?2004h'; head -c " +
		strconv.Itoa(len(want)) + " > " + ShellQuote(marker)
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	time.Sleep(100 * time.Millisecond)
	if err := driver.Paste(id, text); err != nil {
		t.Fatalf("Paste: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(marker); err == nil && len(got) == len(want) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, _ := os.ReadFile(marker)
	if string(got) != want {
		t.Fatalf("pane read %d bytes of a %d byte paste", len(got), len(want))
	}
}

// tmux keeps paste buffers per server, where the manager and every agent's MCP
// process paste side by side.
func TestPasteBufferNamesDifferAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	callLog := dir + "/calls"
	stub := dir + "/tmux"
	script := "#!/bin/sh\n[ \"$1\" = -u ] && shift\ncase \"$3\" in load-buffer) echo \"$5\" >> " + callLog + ";; esac\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatalf("stub: %v", err)
	}
	driver := &Driver{bin: stub, socket: testSocket}
	for range 2 {
		if err := <-startOtherProcess(t, driver, "paste", "x1"); err != nil {
			t.Fatalf("other process: %v", err)
		}
	}
	loaded := map[string]bool{}
	for _, name := range readCalls(t, callLog) {
		if loaded[name] {
			t.Fatalf("two pastes loaded buffer %s", name)
		}
		loaded[name] = true
	}
}

// Create used to type the launch line with send-keys, which silently
// truncates around 1024 bytes and left long first prompts as a broken
// shell command. paste-buffer must deliver the full line.
func TestCreateDeliversLongCommand(t *testing.T) {
	driver := requireTmux(t)
	id := "long" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	marker := "/tmp/gi-long-" + id
	t.Cleanup(func() { os.Remove(marker) })

	payload := strings.Repeat("x", 1500)
	command := "printf '%s' '" + payload + "' > " + marker
	if len(command) < 1024 {
		t.Fatalf("test command must exceed the old 1024-byte send-keys limit, got %d", len(command))
	}
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(marker)
		if err == nil && string(data) == payload {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	pane, _ := driver.CapturePane(id)
	got, _ := os.ReadFile(marker)
	t.Fatalf("long launch command truncated or failed; wrote %d bytes, want %d; pane:\n%s", len(got), len(payload), pane)
}

func TestDetachRequestRoundTrip(t *testing.T) {
	driver := requireTmux(t)
	// A live server is needed for global options to stick.
	id := "rev" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	t.Cleanup(func() {
		if err := driver.ClearRequest(); err != nil {
			t.Errorf("ClearRequest: %v", err)
		}
	})

	if err := driver.ClearRequest(); err != nil {
		t.Fatalf("ClearRequest: %v", err)
	}
	request, err := driver.PendingRequest()
	if err != nil {
		t.Fatalf("PendingRequest: %v", err)
	}
	if request != "" {
		t.Fatalf("no request expected on a clean marker, got %q", request)
	}

	for _, want := range []string{"editor"} {
		if _, err := tmuxCmd("set-option", "-g", requestOption, want).CombinedOutput(); err != nil {
			t.Fatalf("set marker: %v", err)
		}
		request, err = driver.PendingRequest()
		if err != nil {
			t.Fatalf("PendingRequest: %v", err)
		}
		if request != want {
			t.Fatalf("marker reads as %q, want %q", request, want)
		}

		if err := driver.ClearRequest(); err != nil {
			t.Fatalf("ClearRequest: %v", err)
		}
		request, err = driver.PendingRequest()
		if err != nil {
			t.Fatalf("PendingRequest: %v", err)
		}
		if request != "" {
			t.Fatalf("clear should drop the marker, got %q", request)
		}
	}
}

// The editor key sat on C-o, then F3, then M-o, and the action is gone now.
// A server that predates any of those still carries the old binding, so
// EnsureBindings drops all three.
func TestEnsureBindingsDropsTheEditorKeys(t *testing.T) {
	driver := requireTmux(t)
	for _, stale := range []string{"C-o", "F3", "M-o"} {
		if out, err := tmuxCmd("bind-key", "-n", stale, "display-message", "stale").CombinedOutput(); err != nil {
			t.Fatalf("seed the old %s binding: %v: %s", stale, err, out)
		}
	}

	if err := driver.EnsureBindings(); err != nil {
		t.Fatalf("EnsureBindings: %v", err)
	}

	bound, err := tmuxCmd("list-keys", "-T", "root").CombinedOutput()
	if err != nil {
		t.Fatalf("list root keys: %v: %s", err, bound)
	}
	for _, line := range strings.Split(string(bound), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		switch fields[3] {
		case "C-o", "F3", "M-o":
			t.Fatalf("%s should be unbound, got %q", fields[3], line)
		}
	}
}

// C-r used to detach a session and ask the manager to open the review. The
// review is gone, so a server that predates its removal must have that
// binding dropped rather than left detaching people into nothing.
func TestEnsureBindingsDropsTheReviewKey(t *testing.T) {
	driver := requireTmux(t)
	if out, err := tmuxCmd("bind-key", "-n", "C-r", "display-message", "stale").CombinedOutput(); err != nil {
		t.Fatalf("seed the old binding: %v: %s", err, out)
	}

	if err := driver.EnsureBindings(); err != nil {
		t.Fatalf("EnsureBindings: %v", err)
	}

	bound, err := tmuxCmd("list-keys", "-T", "root").CombinedOutput()
	if err != nil {
		t.Fatalf("list root keys: %v: %s", err, bound)
	}
	for _, line := range strings.Split(string(bound), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[3] == "C-r" {
			t.Fatalf("C-r should be unbound, got %q", line)
		}
	}
}

func TestEnsureBindingsRestoresPrefixDetach(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() {
		if out, err := tmuxCmd("bind-key", "-T", "prefix", "d", "detach-client").CombinedOutput(); err != nil {
			t.Errorf("restore prefix d: %v: %s", err, out)
		}
	})
	if out, err := tmuxCmd("unbind-key", "-T", "prefix", "d").CombinedOutput(); err != nil {
		t.Fatalf("unbind prefix d: %v: %s", err, out)
	}

	if err := driver.EnsureBindings(); err != nil {
		t.Fatalf("EnsureBindings: %v", err)
	}
	bound, err := tmuxCmd("list-keys", "-T", "prefix").CombinedOutput()
	if err != nil {
		t.Fatalf("list prefix d: %v: %s", err, bound)
	}
	found := false
	for _, line := range strings.Split(string(bound), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[0] == "bind-key" && fields[1] == "-T" && fields[2] == "prefix" && fields[3] == "d" && fields[4] == "detach-client" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("prefix d should detach, got %q", bound)
	}
}

func TestRefreshChromeKeepsLabelAndAddsSessionHints(t *testing.T) {
	driver := requireTmux(t)
	id := "chr" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if err := driver.SetLabel(id, "my-session"); err != nil {
		t.Fatalf("SetLabel: %v", err)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix", `C-\`).CombinedOutput(); err != nil {
		t.Fatalf("set prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome: %v", err)
	}

	right, err := tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("status-right: %v", err)
	}
	if strings.Contains(strings.ToLower(string(right)), "review") {
		t.Fatalf("footer still advertises a review key, got %q", right)
	}
	if !strings.Contains(string(right), `C-\ d = back`) {
		t.Fatalf("footer should advertise the configured-prefix escape, got %q", right)
	}
	if !strings.Contains(string(right), `Ctrl+q / C-\ d = back`) {
		t.Fatalf("footer should advertise the available direct escape, got %q", right)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix", "C-q").CombinedOutput(); err != nil {
		t.Fatalf("set conflicting prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome with conflicting prefix: %v", err)
	}
	right, err = tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("conflicting status-right: %v", err)
	}
	if strings.Contains(string(right), "Ctrl+q /") {
		t.Fatalf("footer should hide a direct shortcut claimed by the prefix, got %q", right)
	}
	if !strings.Contains(string(right), "C-q d = back") {
		t.Fatalf("footer should retain the prefix escape, got %q", right)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix", `C-\`).CombinedOutput(); err != nil {
		t.Fatalf("restore primary prefix: %v: %s", err, out)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix2", "C-q").CombinedOutput(); err != nil {
		t.Fatalf("set conflicting secondary prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome with conflicting secondary prefix: %v", err)
	}
	right, err = tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("secondary-prefix status-right: %v", err)
	}
	if strings.Contains(string(right), "Ctrl+q /") {
		t.Fatalf("footer should hide a direct shortcut claimed by prefix2, got %q", right)
	}
	if !strings.Contains(string(right), `C-\ d = back`) {
		t.Fatalf("footer should retain the primary-prefix escape, got %q", right)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix", "None").CombinedOutput(); err != nil {
		t.Fatalf("disable prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome without prefix: %v", err)
	}
	right, err = tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("prefix-free status-right: %v", err)
	}
	if strings.Contains(string(right), "Ctrl+q") {
		t.Fatalf("footer should hide a direct shortcut claimed by prefix2, got %q", right)
	}
	if !strings.Contains(string(right), "C-q d = back") {
		t.Fatalf("footer should show prefix2 when the primary prefix is disabled, got %q", right)
	}
	if out, err := tmuxCmd("set-option", "-t", "gi_"+id, "prefix2", "None").CombinedOutput(); err != nil {
		t.Fatalf("disable secondary prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome without either prefix: %v", err)
	}
	right, err = tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("prefix-free status-right: %v", err)
	}
	if strings.Contains(string(right), "None d") || !strings.Contains(string(right), "Ctrl+q = back") {
		t.Fatalf("footer should retain only the direct escape without prefixes, got %q", right)
	}
	length, err := tmuxCmd("show-option", "-t", "gi_"+id, "-v", "status-right-length").CombinedOutput()
	if err != nil {
		t.Fatalf("status-right-length: %v", err)
	}
	if strings.TrimSpace(string(length)) != "100" {
		t.Fatalf("status-right-length should fit the footer, got %q", length)
	}
	left, err := tmuxCmd("display-message", "-p", "-t", "gi_"+id, "#{T:status-left}").CombinedOutput()
	if err != nil {
		t.Fatalf("status-left: %v", err)
	}
	if !strings.Contains(string(left), "my-session") {
		t.Fatalf("re-styling should keep the name label, got %q", left)
	}
}

// A tmux.conf almost always sets the prefix with "set -g", which
// TestRefreshChromeKeepsLabelAndAddsSessionHints never exercises (it
// always overrides "-t <session>" directly).
func TestRefreshChromeResolvesAGloballySetPrefix(t *testing.T) {
	driver := requireTmux(t)
	original, err := tmuxCmd("show-options", "-g", "-v", "prefix").CombinedOutput()
	if err != nil {
		t.Fatalf("show-options prefix: %v: %s", err, original)
	}
	snapshot := strings.TrimSpace(string(original))
	t.Cleanup(func() {
		if out, err := tmuxCmd("set-option", "-g", "prefix", snapshot).CombinedOutput(); err != nil {
			t.Errorf("restore prefix: %v: %s", err, out)
		}
	})

	id := "globalprefix" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if out, err := tmuxCmd("set-option", "-g", "prefix", "C-q").CombinedOutput(); err != nil {
		t.Fatalf("set global prefix: %v: %s", err, out)
	}
	if err := driver.RefreshChrome(id); err != nil {
		t.Fatalf("RefreshChrome: %v", err)
	}

	right, err := tmuxCmd("display-message", "-p", "-t", sessionName(id), "#{T:status-right}").CombinedOutput()
	if err != nil {
		t.Fatalf("status-right: %v", err)
	}
	if strings.Contains(string(right), "Ctrl+q =") {
		t.Fatalf("footer should hide the default detach key claimed by a globally-set prefix, got %q", right)
	}
	if !strings.Contains(string(right), "C-q d = back") {
		t.Fatalf("footer should advertise the prefix escape for a globally-set prefix, got %q", right)
	}
}

// clearPaneTheme drops the server-global colors a pane-theme test left
// behind, so the rest of the package sees an unstyled server.
func clearPaneTheme(t *testing.T) {
	t.Helper()
	tmuxCmd("set-option", "-gu", "window-style").Run()
	tmuxCmd("set-environment", "-gu", "COLORFGBG").Run()
}

func waitForFile(t *testing.T, driver *Driver, id, path string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return string(data)
		}
		time.Sleep(50 * time.Millisecond)
	}
	pane, _ := driver.CapturePane(id)
	t.Fatalf("pane never wrote %s; pane:\n%s", path, pane)
	return ""
}

// An agent that auto-detects its palette asks the terminal for its
// background with OSC 11. Nothing answers that on this server — the only
// client is in control mode and has no tty — unless the pane carries an
// explicit background of its own, which is what the pane theme sets.
func TestCreateAnswersBackgroundQuery(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() { clearPaneTheme(t) })
	driver.PublishPaneTheme(PaneTheme{Background: "#1e1e2e", ColorFgBg: "15;0"})

	id := "osc" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	reply := t.TempDir() + "/reply"
	// tmux delivers the answer on the pane's input, so the query and the
	// read both happen inside the pane. Raw mode keeps the line discipline
	// from holding a reply that ends in ST rather than a newline.
	command := "stty raw; printf '\\033]11;?\\033\\\\'; cat > " + reply
	if err := driver.Create(id, "/tmp", command, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	got := waitForFile(t, driver, id, reply)
	if want := "]11;rgb:1e1e/1e1e/2e2e"; !strings.Contains(got, want) {
		t.Fatalf("OSC 11 reply = %q, want one carrying %q", got, want)
	}
}

// COLORFGBG is the fallback for agents that read the environment instead of
// querying, and nothing in a pane's environment carries it otherwise.
func TestCreateExportsColorFgBg(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() { clearPaneTheme(t) })
	driver.PublishPaneTheme(PaneTheme{Background: "#1e1e2e", ColorFgBg: "15;0"})

	id := "fgbg" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	marker := t.TempDir() + "/env"
	if err := driver.Create(id, "/tmp", "printenv COLORFGBG > "+marker, nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if got := strings.TrimSpace(waitForFile(t, driver, id, marker)); got != "15;0" {
		t.Fatalf("COLORFGBG in pane = %q, want %q", got, "15;0")
	}
}

func globalWindowStyle(t *testing.T) string {
	t.Helper()
	out, err := tmuxCmd("show-options", "-gv", "window-style").CombinedOutput()
	if err != nil {
		t.Fatalf("show-options window-style: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// A session created after a theme is published, but before any push has run,
// still opens on that theme: Create applies the recorded value in its own
// command list rather than relying on a separate push having landed.
func TestCreateAppliesPublishedThemeWithoutAPush(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() { clearPaneTheme(t) })
	driver.PublishPaneTheme(PaneTheme{Background: "#1e1e2e", ColorFgBg: "15;0"})

	id := "pub" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if got, want := globalWindowStyle(t), "bg=#1e1e2e"; got != want {
		t.Fatalf("window-style = %q, want %q", got, want)
	}
}

// Concurrent pushes are latest-wins: whichever runs last writes the theme
// published last, not an older one it was spawned for. The lock serializes
// the writes and each push sends the current published value, so the server
// settles on the final publish however the goroutines interleave.
func TestPushPaneThemeIsLatestWins(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() { clearPaneTheme(t) })

	// A session with no windows exits at once, so one holds the server up
	// for the global option to stick to.
	id := "race" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	driver.PublishPaneTheme(PaneTheme{Background: "#101010", ColorFgBg: "15;0"})
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	backgrounds := []string{"#111111", "#222222", "#333333", "#444444", "#eff1f5"}
	var wg sync.WaitGroup
	for _, bg := range backgrounds {
		driver.PublishPaneTheme(PaneTheme{Background: bg, ColorFgBg: "15;0"})
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := driver.PushPaneTheme(); err != nil {
				t.Errorf("PushPaneTheme: %v", err)
			}
		}()
	}
	wg.Wait()

	last := backgrounds[len(backgrounds)-1]
	if got, want := globalWindowStyle(t), "bg="+last; got != want {
		t.Fatalf("window-style = %q, want the last published theme %q", got, want)
	}
}

// Create shares the push lock with PushPaneTheme, so a session opened while a
// newer theme is being pushed cannot reset the server to the theme Create
// loaded. The seam runs while Create holds the lock: it publishes a newer
// theme and starts a push, which blocks on the lock until Create's write
// lands, then writes the newer theme last. Without the shared lock the push
// runs during the seam and Create's stale write clobbers it.
func TestCreateSerializesWithPushPaneTheme(t *testing.T) {
	driver := requireTmux(t)
	t.Cleanup(func() { clearPaneTheme(t) })

	stamp := strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	hold := "hold" + stamp
	driver.PublishPaneTheme(PaneTheme{Background: "#101010", ColorFgBg: "15;0"})
	if err := driver.Create(hold, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create hold session: %v", err)
	}
	t.Cleanup(func() { driver.Kill(hold) })

	const newer = "#eff1f5"
	var pushed sync.WaitGroup
	afterCreateThemeLoad = func() {
		driver.PublishPaneTheme(PaneTheme{Background: newer, ColorFgBg: "0;15"})
		pushed.Add(1)
		go func() {
			defer pushed.Done()
			if err := driver.PushPaneTheme(); err != nil {
				t.Errorf("PushPaneTheme: %v", err)
			}
		}()
		// Give the push goroutine time to reach the lock, so the serialization
		// under test is what orders the two writes rather than this timing.
		time.Sleep(100 * time.Millisecond)
	}
	t.Cleanup(func() { afterCreateThemeLoad = nil })

	raced := "raced" + stamp
	if err := driver.Create(raced, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create raced session: %v", err)
	}
	t.Cleanup(func() { driver.Kill(raced) })
	pushed.Wait()

	if got, want := globalWindowStyle(t), "bg="+newer; got != want {
		t.Fatalf("window-style = %q, want the newer pushed theme %q", got, want)
	}
}

func TestLifecycle(t *testing.T) {
	driver := requireTmux(t)
	id := "test" + time.Now().Format("150405.000000")
	id = strings.ReplaceAll(id, ".", "")

	if err := driver.Create(id, "/tmp", "printf 'hello-pane-marker'", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	if !driver.Exists(id) {
		t.Fatal("session should exist after Create")
	}

	pid, err := driver.PanePID(id)
	if err != nil || pid <= 0 {
		t.Fatalf("PanePID: pid=%d err=%v", pid, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var pane string
	for time.Now().Before(deadline) {
		pane, err = driver.CapturePane(id)
		if err != nil {
			t.Fatalf("CapturePane: %v", err)
		}
		if strings.Contains(pane, "hello-pane-marker") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(pane, "hello-pane-marker") {
		t.Fatalf("captured pane missing marker: %q", pane)
	}

	panes, err := driver.Panes()
	if err != nil {
		t.Fatalf("Panes: %v", err)
	}
	if panes[id] <= 0 {
		t.Fatalf("Panes should map %q to a pane pid, got %v", id, panes)
	}

	if err := driver.Kill(id); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if driver.Exists(id) {
		t.Fatal("session should be gone after Kill")
	}
	if err := driver.Kill(id); err != nil {
		t.Fatalf("Kill on missing session should be a no-op, got %v", err)
	}
}

func TestCommandListSeparatesCommands(t *testing.T) {
	if got := commandList(); got != nil {
		t.Fatalf("no commands = %q, want nil", got)
	}
	if got := commandList([]string{"set-option", "@one", "alpha"}); !slices.Equal(got, []string{"set-option", "@one", "alpha"}) {
		t.Fatalf("one command should reach tmux unchanged, got %q", got)
	}
	got := commandList(
		[]string{"set-option", "@one", "alpha"},
		[]string{"set-option", "@two", "beta"},
		[]string{"set-option", "@three", "gamma"},
	)
	want := []string{
		"set-option", "@one", "alpha", ";",
		"set-option", "@two", "beta", ";",
		"set-option", "@three", "gamma",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("commands should be separated by a lone %q, got %q", ";", got)
	}
}

// The separator is what tmux itself reads, so the encoding has to hold against
// a real server: a value carrying its own semicolon keeps it, and a command
// that fails takes the rest of the list down with it.
func TestCommandListRunsAgainstTmux(t *testing.T) {
	driver := requireTmux(t)
	id := "cmdlist" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })
	name := "gi_" + id

	if _, err := driver.run(commandList(
		[]string{"set-option", "-t", name, "@first", `alpha\;`},
		[]string{"set-option", "-t", name, "@second", "beta"},
	)...); err != nil {
		t.Fatalf("run command list: %v", err)
	}
	if got := sessionOption(t, name, "@first"); got != "alpha;" {
		t.Fatalf("@first = %q, want the escaped semicolon kept", got)
	}
	if got := sessionOption(t, name, "@second"); got != "beta" {
		t.Fatalf("@second = %q, want the command after the separator to run", got)
	}

	if _, err := driver.run(commandList(
		[]string{"set-option", "-t", "gi_no_such_session", "@third", "gamma"},
		[]string{"set-option", "-t", name, "@fourth", "delta"},
	)...); err == nil {
		t.Fatal("a list whose first command fails should report the failure")
	}
	if got := sessionOption(t, name, "@fourth"); got != "" {
		t.Fatalf("@fourth = %q, want the command after a failure skipped", got)
	}
}

func sessionOption(t *testing.T, name, option string) string {
	t.Helper()
	out, err := tmuxCmd("show-options", "-v", "-t", name, option).CombinedOutput()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// An inherited backdrop means the panes carry none of ours. Unsetting is
// what clears a window-style an earlier, painting run left behind: the
// option outlives the process that wrote it, so skipping the write would
// leave that session painted for as long as it lives.
func TestPaneThemeArgsUnsetsAnInheritedBackground(t *testing.T) {
	got := paneThemeArgs(PaneTheme{ColorFgBg: "15;0"}, "-g")
	want := []string{"set-option", "-g", "-u", "window-style", ";", "set-environment", "-g", "COLORFGBG", "15;0"}
	if !slices.Equal(got, want) {
		t.Errorf("paneThemeArgs = %q, want %q", got, want)
	}
}

// A background of our own is still written, at the scope it was given.
func TestPaneThemeArgsWritesAChosenBackground(t *testing.T) {
	got := paneThemeArgs(PaneTheme{Background: "#0f1115", ColorFgBg: "15;0"}, "-t", "gi_x")
	want := []string{
		"set-option", "-t", "gi_x", "window-style", "bg=#0f1115",
		";", "set-environment", "-t", "gi_x", "COLORFGBG", "15;0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("paneThemeArgs = %q, want %q", got, want)
	}
}

// A terminal pane carries no session id in its environment, so the CLI
// running in one asks which managed session tmux filed that pane under.
func TestSessionOfPaneResolvesAManagedPane(t *testing.T) {
	driver := requireTmux(t)
	id := "pane" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	pane := paneID(t, id)
	got, err := driver.SessionOfPane(tmuxEnv(t, driver), pane)
	if err != nil {
		t.Fatalf("SessionOfPane: %v", err)
	}
	if got != id {
		t.Fatalf("SessionOfPane = %q, want %q", got, id)
	}

	// A $TMUX naming another server belongs to the user's own tmux, whose
	// pane ids mean nothing here.
	got, err = driver.SessionOfPane("/tmp/tmux-999/somebody-else,"+serverPid(t)+",0", pane)
	if err != nil {
		t.Fatalf("SessionOfPane on a foreign socket: %v", err)
	}
	if got != "" {
		t.Fatalf("a foreign socket resolved to %q", got)
	}

	if got, err := driver.SessionOfPane("", pane); err != nil || got != "" {
		t.Fatalf("an empty TMUX resolved to %q, err %v", got, err)
	}
}

// An adopted row names its server by -L name only, so the start time a
// caller's pane is checked against comes only from the server that name
// reaches, and only when it is the one the caller's $TMUX names.
func TestPaneServerStartedNeedsTheCallersServer(t *testing.T) {
	driver := requireTmux(t)
	id := "start" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	pane := paneID(t, id)
	started, ok := driver.PaneServerStarted(tmuxEnv(t, driver), pane)
	if !ok || started.After(time.Now()) {
		t.Fatalf("PaneServerStarted = %v, %v; want a past start, true", started, ok)
	}
	if _, ok := driver.PaneServerStarted("/tmp/tmux-999/"+driver.SocketName()+","+serverPid(t)+",0", pane); ok {
		t.Fatal("a same-named socket in another directory answered")
	}
	if _, ok := driver.PaneServerStarted(testSocketPath(t)+",1,0", pane); ok {
		t.Fatal("a server pid from before a restart answered")
	}
	if _, ok := driver.PaneServerStarted(tmuxEnv(t, driver), "not-a-pane"); ok {
		t.Fatal("a malformed pane id answered")
	}
}

// Muse starts an MCP server with none of the pane's environment, so the
// server can only find its session by walking up to the pane's process.
func TestSessionOfProcessWalksUpToAManagedPane(t *testing.T) {
	driver := requireTmux(t)
	id := "proc" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "sleep 60", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	out, err := tmuxCmd("display-message", "-p", "-t", sessionName(id), "#{pane_pid}").CombinedOutput()
	if err != nil {
		t.Fatalf("pane pid: %v: %s", err, out)
	}
	panePID := strings.TrimSpace(string(out))
	// The launch script runs the agent under the operator's shell, so the
	// agent is a descendant of the pane process rather than its child.
	root, _ := strconv.Atoi(panePID)
	var child int
	for deadline := time.Now().Add(5 * time.Second); child == 0 && time.Now().Before(deadline); {
		out, _ := exec.Command("pgrep", "-x", "sleep").Output()
		parents, _ := processParents()
		for _, field := range strings.Fields(string(out)) {
			pid, _ := strconv.Atoi(field)
			for p, steps := pid, 0; p > 1 && steps < 64; p, steps = parents[p], steps+1 {
				if p == root {
					child = pid
					break
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if child == 0 {
		t.Fatalf("no sleep process under pane pid %s", panePID)
	}

	if got, err := driver.SessionOfProcess(child); err != nil || got != id {
		t.Fatalf("SessionOfProcess(pane child) = %q, %v; want %q", got, err, id)
	}
	if got, err := driver.SessionOfProcess(os.Getpid()); err != nil || got != "" {
		t.Fatalf("SessionOfProcess(test process) = %q, %v; want no session", got, err)
	}
}

// A session outside the gi_ namespace is one the user started on this
// server themselves, not a managed session the CLI may act as.
func TestSessionOfPaneIgnoresAnUnmanagedSession(t *testing.T) {
	driver := requireTmux(t)
	name := "unmanaged" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if out, err := tmuxCmd("new-session", "-d", "-s", name).CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { tmuxCmd("kill-session", "-t", name).Run() })

	out, err := tmuxCmd("display-message", "-p", "-t", name, "#{pane_id}").CombinedOutput()
	if err != nil {
		t.Fatalf("pane id: %v: %s", err, out)
	}
	pane := strings.TrimSpace(string(out))
	got, err := driver.SessionOfPane(tmuxEnv(t, driver), pane)
	if err != nil {
		t.Fatalf("SessionOfPane: %v", err)
	}
	if got != "" {
		t.Fatalf("an unmanaged session resolved to %q", got)
	}
}

// tmux reports the socket with its symlinks resolved, and a $TMUX copied
// out of a pane can name the same file through a symlinked directory: on
// macOS /tmp is itself a link to /private/tmp. The two still have to meet.
func TestSessionOfPaneMatchesASymlinkedSocketPath(t *testing.T) {
	driver := requireTmux(t)
	id := "link" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	socket := testSocketPath(t)
	link := filepath.Join(t.TempDir(), "socketdir")
	if err := os.Symlink(filepath.Dir(socket), link); err != nil {
		t.Fatalf("symlink the socket directory: %v", err)
	}
	through := filepath.Join(link, filepath.Base(socket))
	got, err := driver.SessionOfPane(through+","+serverPid(t)+",0", paneID(t, id))
	if err != nil {
		t.Fatalf("SessionOfPane: %v", err)
	}
	if got != id {
		t.Fatalf("SessionOfPane through a symlink = %q, want %q", got, id)
	}
}

// tmux reads a target it cannot parse as the current session and exits 0,
// so anything that is not a pane id has to answer empty before tmux sees it.
func TestSessionOfPaneRejectsAMalformedPaneID(t *testing.T) {
	driver := requireTmux(t)
	id := "bad" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	for _, pane := range []string{"", "-X", ".", ":", "%", "%1x", sessionName(id)} {
		got, err := driver.SessionOfPane(tmuxEnv(t, driver), pane)
		if err != nil || got != "" {
			t.Fatalf("pane %q resolved to %q, err %v", pane, got, err)
		}
	}
}

// A restarted server keeps its socket path but numbers panes from %0 again,
// so a $TMUX left over from the previous server must not name a session on
// this one.
func TestSessionOfPaneIgnoresAnotherServerOnTheSameSocket(t *testing.T) {
	driver := requireTmux(t)
	id := "pid" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 80, 24); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { driver.Kill(id) })

	pid, err := strconv.Atoi(serverPid(t))
	if err != nil {
		t.Fatalf("server pid: %v", err)
	}
	stale := testSocketPath(t) + "," + strconv.Itoa(pid+1) + ",0"
	got, err := driver.SessionOfPane(stale, paneID(t, id))
	if err != nil {
		t.Fatalf("SessionOfPane: %v", err)
	}
	if got != "" {
		t.Fatalf("a $TMUX from another server resolved to %q", got)
	}
}

func tmuxEnv(t *testing.T, _ *Driver) string {
	t.Helper()
	return testSocketPath(t) + "," + serverPid(t) + ",0"
}

func serverPid(t *testing.T) string {
	t.Helper()
	out, err := tmuxCmd("display-message", "-p", "#{pid}").CombinedOutput()
	if err != nil {
		t.Fatalf("server pid: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func paneID(t *testing.T, id string) string {
	t.Helper()
	out, err := tmuxCmd("display-message", "-p", "-t", sessionName(id), "#{pane_id}").CombinedOutput()
	if err != nil {
		t.Fatalf("pane id for %s: %v: %s", id, err, out)
	}
	return strings.TrimSpace(string(out))
}

func testSocketPath(t *testing.T) string {
	t.Helper()
	out, err := tmuxCmd("display-message", "-p", "#{socket_path}").CombinedOutput()
	if err != nil {
		t.Fatalf("socket path: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// A manager run in a window of its own inside a managed session lost C-q and
// C-\ to tmux: the root binding detached the whole client in any gi_ session.
// Only the session's home window detaches now.
func TestLeaveKeysDetachOnlyFromTheHomeWindow(t *testing.T) {
	driver := requireTmux(t)
	id := "lk" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := driver.Create(id, "/tmp", "", nil, 0, 0); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = driver.Kill(id) })
	out, err := tmuxCmd("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "="+SessionName(id)+":").CombinedOutput()
	if err != nil {
		t.Fatalf("new-window: %v: %s", err, out)
	}
	extra := strings.TrimSpace(string(out))
	home, err := tmuxCmd("list-panes", "-t", "="+SessionName(id)+":"+"{start}", "-F", "#{pane_id}").CombinedOutput()
	if err != nil {
		t.Fatalf("home pane: %v: %s", err, home)
	}
	for pane, want := range map[string]string{strings.Fields(string(home))[0]: "1", extra: "0"} {
		got, err := tmuxCmd("display-message", "-p", "-t", pane, leaveCondition).CombinedOutput()
		if err != nil {
			t.Fatalf("display-message: %v: %s", err, got)
		}
		if strings.TrimSpace(string(got)) != want {
			t.Fatalf("pane %s: leave condition = %q, want %q", pane, got, want)
		}
	}
}

// A shared server keeps a key someone already bound, but the leave keys an
// earlier run bound with the every-window condition are ours to replace.
func TestSharedBindingsReplaceTheLegacyLeaveKeys(t *testing.T) {
	driver := requireTmux(t)
	driver.owned = false
	t.Cleanup(func() { driver.owned = true })
	if out, err := tmuxCmd("bind-key", "-n", "C-q", "if-shell", "-F", legacyLeaveCondition, "detach-client", "send-keys C-q").CombinedOutput(); err != nil {
		t.Fatalf("seed legacy C-q: %v: %s", err, out)
	}
	if out, err := tmuxCmd("bind-key", "-n", `C-\`, "display-message", "theirs").CombinedOutput(); err != nil {
		t.Fatalf("seed foreign C-\\: %v: %s", err, out)
	}
	if err := driver.EnsureBindings(); err != nil {
		t.Fatalf("EnsureBindings: %v", err)
	}
	bound, _, err := driver.rootKeys(driver.socket)
	if err != nil {
		t.Fatalf("rootKeys: %v", err)
	}
	if !strings.Contains(bound["C-q"], "#{&&:") {
		t.Fatalf("legacy C-q not replaced: %q", bound["C-q"])
	}
	if !strings.Contains(bound[`C-\`], "theirs") {
		t.Fatalf("foreign C-\\ overwritten: %q", bound[`C-\`])
	}
}
