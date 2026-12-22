package agentsession

import (
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// startMarkedShell starts a shell carrying the Bash tool mark under this
// process, so both views have something to find.
func startMarkedShell(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sh", "-c", "sleep 30; : /opt/agent/shell-snapshots/snapshot-zsh-1.sh")
	cmd.Env = tmuxtest.Environ()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// The /proc view must say what ps says about the same tree, or switching
// to it would change which children the sweep holds.
func TestProcfsAgreesWithPS(t *testing.T) {
	if !procChildrenSupported() {
		t.Skip("no per-task children files on this host")
	}
	cmd := startMarkedShell(t)
	self := os.Getpid()
	deadline := time.Now().Add(5 * time.Second)
	for {
		fast := procfsTree{}
		out, err := ProcessTable()
		if err != nil {
			t.Fatalf("ps: %v", err)
		}
		slow := ParseTable(out)
		if ClaudeShellsUnder(self, fast) == 1 && ClaudeShellsUnder(self, slow) == 1 &&
			slices.Contains(fast.Children(self), cmd.Process.Pid) &&
			slices.Contains(slow.Children(self), cmd.Process.Pid) &&
			fast.Args(cmd.Process.Pid) == slow.Args(cmd.Process.Pid) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("views disagree: procfs children %v shells %d args %q; ps children %v shells %d args %q",
				fast.Children(self), ClaudeShellsUnder(self, fast), fast.Args(cmd.Process.Pid),
				slow.Children(self), ClaudeShellsUnder(self, slow), slow.Args(cmd.Process.Pid))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Where only ps can answer, a view forks it once, on the first question,
// however many questions the pass asks -- and not at all when none are.
func TestLazyTableReadsOnceAndOnlyWhenAsked(t *testing.T) {
	reads := 0
	view := &lazyTable{read: func() ([]byte, error) {
		reads++
		return []byte("10 1 claude\n11 10 /bin/zsh -c source /x/shell-snapshots/snapshot-1.sh\n12 1 bash\n"), nil
	}}
	if reads != 0 {
		t.Fatalf("read before any question")
	}
	for range 5 {
		if got := ClaudeShellsUnder(10, view); got != 1 {
			t.Fatalf("ClaudeShellsUnder = %d, want 1", got)
		}
		if got := ChildrenOf(12, view); got != 0 {
			t.Fatalf("ChildrenOf = %d, want 0", got)
		}
	}
	if reads != 1 {
		t.Fatalf("reads = %d, want 1", reads)
	}
}

// A pid that has gone answers empty, as an exited row of ps would.
func TestProcfsGonePID(t *testing.T) {
	if runtime.GOOS != "linux" || !procChildrenSupported() {
		t.Skip("procfs only")
	}
	cmd := exec.Command("true")
	cmd.Env = tmuxtest.Environ()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	gone := cmd.Process.Pid
	if kids := (procfsTree{}).Children(gone); len(kids) != 0 {
		t.Fatalf("children of exited pid = %v", kids)
	}
	if args := (procfsTree{}).Args(gone); strings.TrimSpace(args) != "" {
		t.Fatalf("args of exited pid = %q", args)
	}
}

// Before: one ps -A per question, as the sweep asked it. After: the view a
// pass builds, answering the same question. Run with -benchtime and compare
// ns/op; the ps side also costs one fork+exec per op, the procfs side none.
func BenchmarkClaudeShellsUnderPSPerQuestion(b *testing.B) {
	self := os.Getpid()
	for b.Loop() {
		out, _ := ProcessTable()
		ClaudeShellsUnder(self, ParseTable(out))
	}
}

func BenchmarkClaudeShellsUnderProcfs(b *testing.B) {
	if !procChildrenSupported() {
		b.Skip("no per-task children files on this host")
	}
	self := os.Getpid()
	for b.Loop() {
		ClaudeShellsUnder(self, NewProcs())
	}
}
