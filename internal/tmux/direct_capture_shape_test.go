package tmux

// What the read helpers hand a caller for a capture, pinned against tmux run
// by hand on the same server, the way direct_shape_test.go pins every other
// read. A capture's reply is the largest any read gets: a screen of text with
// its escapes, or a whole history that takes several writes to arrive.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// captureScript fills a pane with text a capture has to carry unchanged:
// more history than one 16 KiB write holds, SGR colors of every kind, a line
// wider than the pane so -J has something to join, multi-byte UTF-8 and a tab.
// The pane then sits still, so the fork and the helper see the same screen.
// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
const captureScript = `i=1
while [ $i -le 600 ]; do
	printf 'history %04d ................................................................\n' "$i"
	i=$((i+1))
done
printf '\033[31mred\033[0m \033[1;44mbold on blue\033[0m \033[38;5;208mindexed\033[0m \033[38;2;10;20;30mrgb\033[0m\n'
printf 'wide é✓ 漢 '; printf '%0250d\n' 0
printf 'tab\there\n'
exec sleep 3600
`

// captureServer starts a private server with n panes, each running
// captureScript, and returns once every pane's whole history has stopped
// changing.
func captureServer(t *testing.T, name string, n int) (*Driver, string, []string) {
	t.Helper()
	d, socket, panes := readServer(t, name, n, t.TempDir())
	script := filepath.Join(t.TempDir(), "fill.sh")
	if err := os.WriteFile(script, []byte(captureScript), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, pane := range panes {
		if out, err := tmuxOn(socket, "respawn-pane", "-k", "-t", pane, "sh "+script).CombinedOutput(); err != nil {
			t.Fatalf("respawn-pane %s: %v: %s", pane, err, out)
		}
	}
	var last string
	steady := 0
	for deadline := time.Now().Add(10 * time.Second); steady < 3 && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		var now strings.Builder
		for _, pane := range panes {
			out, _ := tmuxOn(socket, "capture-pane", "-p", "-e", "-S", "-", "-t", pane).Output()
			now.Write(out)
		}
		// capture-pane prints the tab as spaces, so the last line is
		// matched by its word.
		if now.String() == last && strings.Contains(last, "here\n") {
			steady++
		} else {
			last, steady = now.String(), 0
		}
	}
	if steady < 3 {
		t.Fatal("the panes never settled on the script's text")
	}
	return d, socket, panes
}

// captureChainArgv is the command list chainCapture sends for targets: each
// capture followed by a separator line, with the pane's state after it when
// state is set.
func captureChainArgv(targets []string, sep string, state bool, flags ...string) []string {
	var argv []string
	for i, target := range targets {
		if i > 0 {
			argv = append(argv, ";")
		}
		argv = append(argv, "capture-pane", "-p")
		argv = append(argv, flags...)
		argv = append(argv, "-t", target, ";", "display-message", "-p")
		if state {
			argv = append(argv, "-t", target, sep+" "+captureStateFormat)
		} else {
			argv = append(argv, sep)
		}
	}
	return argv
}

// captureCases are the captures the board makes -- the poll pass's chain,
// the focused pane, a scrolled region, the naming sweep's history -- plus a
// chain that stops at a closed pane and a capture of a pane that is gone.
func captureCases(panes []string) []readCase {
	const sep = "\x1fgi-capture-sep"
	return []readCase{
		{"visible", []string{"capture-pane", "-p", "-t", panes[0]}},
		{"colors", []string{"capture-pane", "-p", "-e", "-t", panes[0]}},
		{"region", []string{"capture-pane", "-p", "-e", "-t", panes[0], "-S", "-20", "-E", "5"}},
		{"all history", []string{"capture-pane", "-p", "-S", "-", "-t", panes[0]}},
		{"all history colors", []string{"capture-pane", "-p", "-e", "-S", "-", "-t", panes[1]}},
		{"joined history", []string{"capture-pane", "-p", "-J", "-S", "-300", "-t", panes[1]}},
		{"chain of three with state", captureChainArgv(panes, sep, true, "-e")},
		{"sweep chain", captureChainArgv(panes, sep, false, "-J", "-S", "-200")},
		{"chain past a closed pane", captureChainArgv([]string{panes[0], "%9999", panes[1]}, sep, true, "-e")},
		{"closed pane", []string{"capture-pane", "-p", "-t", "%9999"}},
	}
}

func TestCaptureHelpersReturnWhatTmuxPrints(t *testing.T) {
	requireTmux(t)
	d, socket, panes := captureServer(t, "dcapshape", 3)
	before := serverPID(t, d, socket)

	// A reply this size has to cross more than one write, or the case below
	// proves nothing about a long reply.
	if all := runRef(t, d, d.args("capture-pane", "-p", "-e", "-S", "-", "-t", panes[1])); len(all.stdout) <= 16<<10 {
		t.Fatalf("whole history is %d bytes, want more than 16 KiB", len(all.stdout))
	}
	if colors := runRef(t, d, d.args("capture-pane", "-p", "-e", "-t", panes[0])); !bytes.Contains(colors.stdout, []byte("\x1b[")) {
		t.Fatalf("capture -e carried no escapes: %q", colors.stdout)
	}

	for _, env := range shapeEnvs(socketPathFromEnv(socket), panes[1]) {
		for _, tc := range captureCases(panes) {
			t.Run(env.name+"/"+tc.name, func(t *testing.T) {
				for _, kv := range env.set {
					key, value, _ := strings.Cut(kv, "=")
					t.Setenv(key, value)
				}
				checkReadHelpers(t, d, d.args(tc.argv...))
			})
		}
	}
	if after := serverPID(t, d, socket); after != before {
		t.Fatalf("server pid %d -> %d: the server restarted under the captures", before, after)
	}
}
