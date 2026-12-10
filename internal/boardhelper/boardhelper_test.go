package boardhelper

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/singleton"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// roleEnv makes the test binary a stand-in process: a helper that records
// itself, or a board that only has to be alive. Either leaves once the test
// that started it is gone, so a killed run leaves neither behind.
const roleEnv = "BOARDHELPER_TEST_ROLE"

func TestMain(m *testing.M) {
	switch os.Getenv(roleEnv) {
	case "helper":
		h, err := Register(os.Getenv("BOARDHELPER_TEST_DIR"), os.Getenv("BOARDHELPER_TEST_KIND"))
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		fmt.Println("ready")
		waitForParent()
		h.Close()
		return
	case "board":
		fmt.Println("ready")
		waitForParent()
		return
	}
	tmuxtest.Main(m)
}

func waitForParent() {
	parent := os.Getppid()
	for os.Getppid() == parent {
		time.Sleep(50 * time.Millisecond)
	}
}

// start runs a stand-in and waits until it is ready.
func start(t *testing.T, role, dir, kind string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(tmuxtest.Environ(), roleEnv+"="+role, "BOARDHELPER_TEST_DIR="+dir, "BOARDHELPER_TEST_KIND="+kind)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	line, _ := bufio.NewReader(out).ReadString('\n')
	if line != "ready\n" {
		t.Fatalf("%s did not start: %q", role, line)
	}
	return cmd
}

func setBoard(t *testing.T, dir string, pid int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, singleton.FileName), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exited(cmd *exec.Cmd, limit time.Duration) bool {
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

func find(recs []Record, pid int) (Record, bool) {
	for _, rec := range recs {
		if rec.PID == pid {
			return rec, true
		}
	}
	return Record{}, false
}

// A record is proof only while its helper holds it. One a helper left when
// it was killed is not a helper: Live drops it, and a pid the system hands to
// another process later can never be signalled through it.
func TestOnlyALiveHelperIsLive(t *testing.T) {
	dir := t.TempDir()
	board := start(t, "board", dir, "")
	setBoard(t, dir, board.Process.Pid)
	helper := start(t, "helper", dir, "mcp-serve")

	rec, ok := find(Live(dir), helper.Process.Pid)
	if !ok {
		t.Fatalf("a running helper is not live: %+v", Live(dir))
	}
	if rec.Kind != "mcp-serve" || rec.Board != board.Process.Pid {
		t.Errorf("the record says %+v, want kind mcp-serve following board %d", rec, board.Process.Pid)
	}

	helper.Process.Kill()
	helper.Wait()
	if live := Live(dir); len(live) != 0 {
		t.Errorf("a killed helper is still live: %+v", live)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, dirName, "*")); len(left) != 0 {
		t.Errorf("a killed helper's record was left: %v", left)
	}
}

// A board started after one that was killed takes over the helpers it left,
// rather than ending what every attached session is using; of two helpers of
// one kind, only the newer is reached, so the older one goes.
func TestABoardAdoptsTheHelpersTheLastOneLeft(t *testing.T) {
	dir := t.TempDir()
	first := start(t, "board", dir, "")
	setBoard(t, dir, first.Process.Pid)
	older := start(t, "helper", dir, "opencode-serve")
	newer := start(t, "helper", dir, "opencode-serve")
	shared := start(t, "helper", dir, "mcp-serve")
	first.Process.Kill()
	first.Wait()

	next := os.Getpid()
	got := Adopt(dir, next)

	if _, ok := find(got.Reaped, older.Process.Pid); !ok || len(got.Reaped) != 1 {
		t.Errorf("reaped %+v, want only the older opencode-serve (%d)", got.Reaped, older.Process.Pid)
	}
	if !exited(older, 10*time.Second) {
		t.Errorf("the superseded helper %d is still running", older.Process.Pid)
	}
	for _, cmd := range []*exec.Cmd{newer, shared} {
		rec, ok := find(Live(dir), cmd.Process.Pid)
		if !ok {
			t.Errorf("helper %d did not survive the new board", cmd.Process.Pid)
			continue
		}
		if rec.Board != next {
			t.Errorf("helper %d follows board %d, want the new board %d", rec.PID, rec.Board, next)
		}
	}
}

// A helper outlives its board by the grace and no longer: long enough for a
// restart, which it is adopted by, not so long it runs on for days after the
// board is gone.
func TestAHelperExitsOnceItsBoardHasBeenGoneForTheGrace(t *testing.T) {
	dir := t.TempDir()
	first := start(t, "board", dir, "")
	setBoard(t, dir, first.Process.Pid)
	h, err := Register(dir, "mcp-serve")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if h.Board() != first.Process.Pid {
		t.Fatalf("registered following %d, want %d", h.Board(), first.Process.Pid)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const grace = 400 * time.Millisecond
	gone := h.Follow(ctx, 20*time.Millisecond, grace)

	// A restart within the grace is followed, not exited on.
	first.Process.Kill()
	first.Wait()
	next := start(t, "board", dir, "")
	setBoard(t, dir, next.Process.Pid)
	deadline := time.Now().Add(10 * time.Second)
	for h.Board() != next.Process.Pid {
		select {
		case <-gone:
			t.Fatal("exited across a board restart")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("never followed the new board %d; follows %d", next.Process.Pid, h.Board())
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec, ok := find(Live(dir), os.Getpid())
	if !ok || rec.Board != next.Process.Pid {
		t.Errorf("the record does not name the new board: %+v", rec)
	}

	next.Process.Kill()
	next.Wait()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("still running long after its board was gone")
	}
}

// A helper a launch started with no board running has never had a board to
// follow; it keeps running, as every helper did before boards tracked them.
func TestAHelperThatNeverSawABoardKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	setBoard(t, dir, deadPID(t))
	h, err := Register(dir, "mcp-serve")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gone := h.Follow(ctx, 5*time.Millisecond, 10*time.Millisecond)
	select {
	case <-gone:
		t.Fatal("exited without ever having a board")
	case <-time.After(200 * time.Millisecond):
	}
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(tmuxtest.Environ(), roleEnv+"=exit")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err == nil {
		t.Skip("the exited process's pid was reused at once")
	}
	return cmd.Process.Pid
}
