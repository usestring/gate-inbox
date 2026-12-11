package tmux

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// BenchmarkDirectReplies is directReplies reading one screen's capture, the
// reply the focused view asks for on every frame, from a connection that
// already holds it: the client's own cost, without the server's.
func BenchmarkDirectReplies(b *testing.B) {
	screen := bytes.Repeat([]byte("history 0001 ........................................................\n"), 160)
	var reply []byte
	reply = appendMessage(reply, msgWriteOpen, append(int32Bytes(1), append(int32Bytes(1), int32Bytes(0)...)...))
	reply = appendMessage(reply, msgWrite, append(int32Bytes(1), screen...))
	reply = appendMessage(reply, msgWriteClose, int32Bytes(1))
	reply = appendMessage(reply, msgExit, int32Bytes(0))
	conn := &replayConn{}
	b.ReportAllocs()
	for b.Loop() {
		conn.Reset(reply)
		out, _, exit, err := directReplies(context.Background(), conn, true)
		if err != nil || exit != 0 || len(out) != len(screen) {
			b.Fatalf("exit %d, err %v, %d bytes of %d", exit, err, len(out), len(screen))
		}
	}
}

// replayConn answers reads from a canned reply and swallows writes.
type replayConn struct {
	net.Conn
	bytes.Reader
}

func (c *replayConn) Read(p []byte) (int, error)  { return c.Reader.Read(p) }
func (c *replayConn) Write(p []byte) (int, error) { return len(p), nil }

// BenchmarkDirectCapturePane is one capture of a full 200x50 screen over the
// direct client, end to end: the connection, the server's work and the reply.
func BenchmarkDirectCapturePane(b *testing.B) {
	d, err := NewWithSocket(testSocket)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(d.CloseCaptureClients)
	id := "benchdirect" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	script := filepath.Join(b.TempDir(), "fill.sh")
	if err := os.WriteFile(script, []byte(captureScript), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := d.Create(id, b.TempDir(), "sh "+script, nil, 200, 50); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Kill(id) })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if pane, _ := d.CapturePane(id); strings.Contains(pane, "here\n") {
			break
		}
		if time.Now().After(deadline) {
			b.Fatal("the pane never drew the script's text")
		}
	}
	ResetExecCounts()
	b.ReportAllocs()
	reads, writes, counted := procIO()
	for b.Loop() {
		if _, err := d.CapturePane(id); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	// The kernel's own count of this process's read and write syscalls,
	// which wall time on a capture hides behind the server's work.
	if afterReads, afterWrites, ok := procIO(); ok && counted {
		b.ReportMetric(float64(afterReads-reads)/float64(b.N), "readsyscalls/op")
		b.ReportMetric(float64(afterWrites-writes)/float64(b.N), "writesyscalls/op")
	}
	if forks := ExecCounts()["capture-pane"]; forks != 0 {
		b.Fatalf("%d captures forked: this measures the direct client", forks)
	}
}

// procIO is this process's read and write syscall counts from
// /proc/self/io, and false where there is no such file.
func procIO() (reads, writes uint64, ok bool) {
	raw, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		name, value, found := strings.Cut(line, ": ")
		if !found {
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "syscr":
			reads = n
		case "syscw":
			writes = n
		}
	}
	return reads, writes, true
}
