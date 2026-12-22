package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// On a fresh socket no server is listening yet, and if-shell alone fails to
// connect: the probe must start the server and retry, so the answer is
// whether sandbox-exec works on the host, never a connect error. Inside a
// sandbox the pane-side check fails and the probe reports that instead.
func TestProbeHostSandboxExecWithoutRunningServer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS-only")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("probe needs a real tmux")
	}
	dir, err := os.MkdirTemp("/tmp", "giprobe")
	if err != nil {
		t.Skipf("no short socket directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)

	label := fmt.Sprintf("giprobe-%d", os.Getpid())
	d, err := NewWithSocket(label)
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	t.Cleanup(func() {
		kill := exec.Command("tmux", "-L", label, "kill-server")
		_ = kill.Run()
	})

	err = d.ProbeHostSandboxExec()
	if err != nil && !strings.Contains(err.Error(), "cannot apply confinement on the tmux host") {
		t.Fatalf("probe: %v, want nil or a cannot-apply refusal, not a connect failure", err)
	}
}
