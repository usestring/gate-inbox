package tmux

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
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
	for b.Loop() {
		if _, err := d.CapturePane(id); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if forks := ExecCounts()["capture-pane"]; forks != 0 {
		b.Fatalf("%d captures forked: this measures the direct client", forks)
	}
}
