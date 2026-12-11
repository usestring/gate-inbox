package tmux

import (
	"bytes"
	"context"
	"testing"
)

// countingConn answers reads from a canned reply, at most chunk bytes a read
// when chunk is set, and counts the reads.
type countingConn struct {
	replayConn
	chunk int
	reads int
}

func (c *countingConn) Read(p []byte) (int, error) {
	c.reads++
	if c.chunk > 0 && len(p) > c.chunk {
		p = p[:c.chunk]
	}
	return c.replayConn.Read(p)
}

// captureReply is what a server sends for one capture-pane: the write open,
// the screen (in full-size messages when it is large), the write close and
// the exit.
func captureReply(screen []byte) []byte {
	var reply []byte
	reply = appendMessage(reply, msgWriteOpen, append(int32Bytes(1), append(int32Bytes(1), int32Bytes(0)...)...))
	for rest := screen; len(rest) > 0; {
		n := min(len(rest), directMaxMessage-directHeaderSize-4)
		reply = appendMessage(reply, msgWrite, append(int32Bytes(1), rest[:n]...))
		rest = rest[n:]
	}
	reply = appendMessage(reply, msgWriteClose, int32Bytes(1))
	return appendMessage(reply, msgExit, int32Bytes(0))
}

// A reply the server has already sent in full is read in one go, not a
// header and a body per message, which cost a capture seven reads where it
// now takes two.
func TestDirectRepliesReadsAWholeReplyAtOnce(t *testing.T) {
	screen := bytes.Repeat([]byte("history 0001 ........................................................\n"), 160)
	conn := &countingConn{}
	conn.Reset(captureReply(screen))
	out, _, exit, err := directReplies(context.Background(), conn, true)
	if err != nil || exit != 0 || !bytes.Equal(out, screen) {
		t.Fatalf("reply read as %d bytes, exit %d, err %v", len(out), exit, err)
	}
	if conn.reads != 1 {
		t.Errorf("a four-message reply took %d reads, want 1", conn.reads)
	}
}

// Messages split anywhere across reads, and screens larger than one message,
// still come back byte for byte.
func TestDirectRepliesReassemblesMessagesSplitAcrossReads(t *testing.T) {
	screen := bytes.Repeat([]byte("0123456789abcdef"), 3000) // three full MSG_WRITEs
	for _, chunk := range []int{1, 7, directHeaderSize, 4096, directMaxMessage + 3} {
		conn := &countingConn{chunk: chunk}
		conn.Reset(captureReply(screen))
		out, _, exit, err := directReplies(context.Background(), conn, true)
		if err != nil || exit != 0 || !bytes.Equal(out, screen) {
			t.Fatalf("chunk %d: reply read as %d of %d bytes, exit %d, err %v", chunk, len(out), len(screen), exit, err)
		}
	}
}

// A connection that closes mid-message is a lost server, not a short reply.
func TestDirectRepliesReportsAReplyCutShort(t *testing.T) {
	reply := captureReply([]byte("screen\n"))
	for _, cut := range []int{0, directHeaderSize - 1, directHeaderSize + 2, len(reply) - 1} {
		conn := &countingConn{}
		conn.Reset(reply[:cut])
		if _, _, _, err := directReplies(context.Background(), conn, true); err == nil {
			t.Errorf("a reply cut at byte %d of %d read without error", cut, len(reply))
		}
	}
}
