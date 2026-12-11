package sysstat

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func requireProcStat(t testing.TB) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc on this machine")
	}
}

func dropHeld(t testing.TB) {
	t.Helper()
	held.Lock()
	for path, h := range held.fds {
		syscall.Close(h.fd)
		delete(held.fds, path)
	}
	held.Unlock()
}

// heldCount is how many descriptors are kept, for tests.
func heldCount() int {
	held.Lock()
	defer held.Unlock()
	return len(held.fds)
}

// heldStat reads pid's stat through the kept-descriptor path.
func heldStat(pid int) (procInfo, bool) {
	var info procInfo
	parsed := false
	read := withProcFile("/proc/"+strconv.Itoa(pid)+"/stat", func(raw []byte) {
		info, parsed = parseProcStat(string(raw))
	})
	return info, read && parsed
}

func TestOnlyRealProcStatFilesAreHeld(t *testing.T) {
	for path, want := range map[string]bool{
		"/proc/42/stat":                 true,
		"/proc/42/statm":                false,
		"/proc/42/cmdline":              false,
		"/proc/42/task/42/children":     false,
		"/proc/42/smaps_rollup":         false,
		"/proc/self/stat":               false,
		"/proc/thread-self/stat":        false,
		"/tmp/fixture/proc/42/stat":     false,
		filepath.Join(t.TempDir(), "x"): false,
	} {
		if got := holdable(path); got != want {
			t.Errorf("holdable(%q) = %v, want %v", path, got, want)
		}
	}
}

// A kept descriptor has to answer what a fresh open would: a read at offset
// 0 re-renders the process, so a state change since the last read shows.
func TestAHeldStatSeesTheProcessChange(t *testing.T) {
	requireProcStat(t)
	dropHeld(t)
	// fixtureguard: startFixture's watchdog kills this group once the test binary exits.
	cmd := startFixture(t, `sleep 60`)
	pid := cmd.Process.Pid
	before, ok := heldStat(pid)
	if !ok || before.stopped {
		t.Fatalf("first read of %d: ok %v, stopped %v", pid, ok, before.stopped)
	}
	if heldCount() == 0 {
		t.Fatal("the stat descriptor was not kept")
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(pid, syscall.SIGCONT)
	deadline := time.Now().Add(10 * time.Second)
	for {
		after, ok := heldStat(pid)
		if !ok {
			t.Fatalf("held read of a live, stopped %d failed", pid)
		}
		if after.stopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the held descriptor never showed %d stopped: it is replaying an old rendering", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Once the process is reaped, the kept descriptor fails and is dropped, and
// the read reports the process gone, as a failed open did.
func TestAHeldStatReportsAReapedProcessGone(t *testing.T) {
	requireProcStat(t)
	dropHeld(t)
	// fixtureguard: startFixture's watchdog kills this group once the test binary exits.
	cmd := startFixture(t, `sleep 60`)
	pid := cmd.Process.Pid
	if _, ok := heldStat(pid); !ok {
		t.Fatalf("first read of %d failed", pid)
	}
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	held.Lock()
	_, kept := held.fds[path]
	held.Unlock()
	if !kept {
		t.Fatal("the stat descriptor was not kept")
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	_ = cmd.Wait()
	if _, ok := heldStat(pid); ok {
		t.Fatalf("a reaped %d still reads as alive through its kept descriptor", pid)
	}
	held.Lock()
	_, kept = held.fds[path]
	held.Unlock()
	if kept {
		t.Error("the dead process's descriptor is still kept")
	}
}

// A sweep closes what nothing read since the one before it, and keeps what
// was read.
func TestTheSweepClosesIdleDescriptors(t *testing.T) {
	requireProcStat(t)
	dropHeld(t)
	self := os.Getpid()
	if _, ok := heldStat(self); !ok || heldCount() != 1 {
		t.Fatalf("own stat not kept: %d held", heldCount())
	}
	held.Lock()
	sweepHeld()
	held.Unlock()
	if heldCount() != 1 {
		t.Fatal("a descriptor read since the last sweep was closed")
	}
	held.Lock()
	sweepHeld()
	held.Unlock()
	if heldCount() != 0 {
		t.Fatal("a descriptor nothing read for a whole sweep was kept")
	}
}

// The held path and the open-read-close path read the same bytes: the
// fields that do not move while the process lives agree exactly.
func TestAHeldStatAgreesWithAFreshOne(t *testing.T) {
	requireProcStat(t)
	dropHeld(t)
	self := os.Getpid()
	path := "/proc/" + strconv.Itoa(self) + "/stat"
	var fresh procInfo
	readFresh(path, func(raw []byte) { fresh, _ = parseProcStat(string(raw)) })
	for range 3 {
		got, ok := heldStat(self)
		if !ok {
			t.Fatal("held read of own stat failed")
		}
		if got.startSeconds != fresh.startSeconds || got.stopped != fresh.stopped {
			t.Fatalf("held %+v, fresh %+v", got, fresh)
		}
	}
}

// BenchmarkStatRead is one stat read of this process, opened fresh each time
// against read through a kept descriptor.
func BenchmarkStatRead(b *testing.B) {
	requireProcStat(b)
	path := "/proc/" + strconv.Itoa(os.Getpid()) + "/stat"
	parse := func([]byte) {}
	b.Run("fresh", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			readFresh(path, parse)
		}
	})
	b.Run("held", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			readHeld(path, parse)
		}
	})
}
