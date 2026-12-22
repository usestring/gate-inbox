package tmux

// An in-process tmux client, for reads.
//
// A forked `tmux -L s <command>` does three things: it connects to the
// server's socket, sends a handful of identify messages and one MSG_COMMAND,
// and copies whatever the server writes back to its own stdout and stderr.
// The process around those three steps is what costs ~3 ms of CPU, and the
// board makes tens of these reads a second. This file does the same three
// steps over the same socket from inside the board, so a read costs a connect
// and a few hundred bytes of messages.
//
// Unlike a control-mode client, the server treats this connection exactly as
// it treats a forked client: it is not attached, its replies come back as
// MSG_WRITE file data, and the client and everything it holds are freed when
// the connection closes. So the capture-pane leak in tmux < 3.6 (a control
// client's capture buffer is never freed) does not apply, and neither does
// unbounded buffering for a control client that stops reading.
//
// The protocol is tmux's private one (PROTOCOL_VERSION 8, tmux 3.2 to at
// least 3.8). A server that speaks another version answers MSG_VERSION
// without processing anything; a server before 3.6 that speaks this version
// but is sent a malformed identify message calls fatalx() and exits, taking
// every pane on it down (3.6 and later drop the client instead). Every
// message below is therefore sized exactly as tmux's own client sizes it,
// nothing optional is sent, and directroute.go only lets this client talk to
// a server whose version the parity tests have checked.
//
// tmux 3.6 widened the imsg header's length to 32 bits and moved the
// passed-fd flag into its top bit. For a message that passes no fd, which is
// every message here, the new header has the old one's bytes on a
// little-endian machine, so one framing serves both. On a big-endian machine a
// 3.6 server would reject the length and drop the connection, which backs
// that server off onto forks; every platform this is released for is
// little-endian.

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	directProtocolVersion = 8
	directHeaderSize      = 16
	directMaxMessage      = 16384 // MAX_IMSGSIZE, header included

	msgVersion           = 12
	msgIdentifyFlags     = 100
	msgIdentifyTerm      = 101
	msgIdentifyTTYName   = 102
	msgIdentifyEnviron   = 105
	msgIdentifyDone      = 106
	msgIdentifyClientPID = 107
	msgIdentifyCWD       = 108
	msgIdentifyFeatures  = 109
	msgIdentifyLongFlags = 111

	msgCommand    = 200
	msgDetach     = 201
	msgDetachKill = 202
	msgExit       = 203
	msgExited     = 204
	msgExiting    = 205
	msgFlags      = 218

	msgReadOpen   = 300
	msgReadDone   = 302
	msgWriteOpen  = 303
	msgWrite      = 304
	msgWriteReady = 305
	msgWriteClose = 306
	msgReadCancel = 307

	clientUTF8          = 0x10000
	clientDefaultSocket = 0x8000000
)

var (
	// errDirectNoServer is a socket nobody is listening on. A forked tmux
	// prints "no server running on <path>" and exits 1; the caller that wants
	// that exact text falls back to the fork.
	errDirectNoServer = errors.New("direct tmux: no server running")
	// errDirectVersion is a server speaking another protocol version.
	errDirectVersion = errors.New("direct tmux: protocol version mismatch")
	// errDirectUnsupported is a reply this client will not act on: an
	// attach (MSG_READY), a shell, a shutdown. Nothing a read sends.
	errDirectUnsupported = errors.New("direct tmux: unsupported server message")
	// errDirectLost is a connection that closed before MSG_EXIT.
	errDirectLost = errors.New("direct tmux: server closed the connection")
	// errDirectTooLong is a command list that does not fit one message;
	// tmux's own client refuses it as "command too long".
	errDirectTooLong = errors.New("direct tmux: command too long")
	// errDirectArgument is an argument a C string cannot carry (a NUL).
	errDirectArgument = errors.New("direct tmux: argument holds a NUL")
)

// runDirect runs one command list on the server at socketPath, the way
// `tmux -L <socket> argv...` run with environ would, and returns what that
// process would have written to stdout and stderr and its exit status. With
// combined, both streams land in stdout in the order the server sent them,
// as they would through the one pipe CombinedOutput gives a fork, and stderr
// is nil.
//
// err is non-nil only when the exchange itself failed (no server, version,
// deadline, lost connection). A command that fails on the server -- a bad
// target, a missing session -- is err == nil with exit 1 and tmux's
// complaint in stderr, exactly as a fork reports it.
func runDirect(ctx context.Context, socketPath string, argv, environ []string, combined bool) (stdout, stderr []byte, exit int, err error) {
	request, err := directRequest(argv, environ)
	if err != nil {
		return nil, nil, 1, err
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
			return nil, nil, 1, fmt.Errorf("%w on %s", errDirectNoServer, socketPath)
		}
		return nil, nil, 1, fmt.Errorf("direct tmux: connect %s: %w", socketPath, err)
	}
	defer conn.Close()
	// The AfterFunc ends the wait when ctx ends, by deadline or cancel, as
	// CommandContext kills a fork on either. It runs only once ctx.Err() is
	// set, which is what lets directReplies tell a deadline from a lost
	// server. Setting ctx's deadline on the connection as well would not: the
	// connection's timer can fire before ctx's under load, and the read then
	// fails while ctx.Err() is still nil, which reads as a broken server.
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })()
	// Identify and command go out in one write, as tmux's client flushes
	// them: the server reads them in order before it runs anything.
	if _, err := conn.Write(request); err != nil {
		return nil, nil, 1, fmt.Errorf("direct tmux: send: %w", err)
	}
	return directReplies(ctx, conn, combined)
}

// directRequest is the identify sequence and the command, framed. It mirrors
// client_send_identify in tmux's client.c minus the two file descriptors
// (STDIN/STDOUT): a forked tmux's stdin is not a terminal either, so the
// server closes the fd it was sent and the client ends up in the same state.
func directRequest(argv, environ []string) ([]byte, error) {
	var buf []byte
	var flags uint64 = clientDefaultSocket
	if directUTF8(environ) {
		flags |= clientUTF8
	}
	buf = appendMessage(buf, msgIdentifyFlags, int32Bytes(int32(uint32(flags))))
	long := make([]byte, 8)
	binary.NativeEndian.PutUint64(long, flags)
	buf = appendMessage(buf, msgIdentifyLongFlags, long)
	buf = appendMessage(buf, msgIdentifyTerm, cString(envValue(environ, "TERM")))
	buf = appendMessage(buf, msgIdentifyFeatures, int32Bytes(0))
	// The server dereferences the tty name unconditionally; "" is what a
	// forked client without a tty sends, and it names the client client-<pid>.
	buf = appendMessage(buf, msgIdentifyTTYName, cString(""))
	buf = appendMessage(buf, msgIdentifyCWD, cString(directCWD()))
	buf = appendMessage(buf, msgIdentifyClientPID, int32Bytes(int32(os.Getpid())))
	// The client's environment is what resolves a command with no -t:
	// cmd_find reads TMUX and TMUX_PANE from it. Sent whole, so an untargeted
	// command finds the same pane the fork would.
	for _, kv := range environ {
		if len(kv)+1 > directMaxMessage-directHeaderSize || !strings.Contains(kv, "=") {
			continue
		}
		buf = appendMessage(buf, msgIdentifyEnviron, cString(kv))
	}
	buf = appendMessage(buf, msgIdentifyDone, nil)

	size := 4
	for _, arg := range argv {
		if strings.IndexByte(arg, 0) >= 0 {
			return nil, fmt.Errorf("%w: %q", errDirectArgument, arg)
		}
		size += len(arg) + 1
	}
	if directHeaderSize+size > directMaxMessage {
		return nil, errDirectTooLong
	}
	command := make([]byte, 0, size)
	command = append(command, int32Bytes(int32(len(argv)))...)
	for _, arg := range argv {
		command = append(command, arg...)
		command = append(command, 0)
	}
	return appendMessage(buf, msgCommand, command), nil
}

// directReaders buffer what directReplies reads off the connection. A reply
// is several messages -- the write open, the screen, the write close, the
// exit -- and tmux sends them back to back, so one read usually carries all
// of them. Reading each message's header and then its body straight off the
// socket cost two reads a message, and at the focused view's capture rate
// those reads were most of the direct client's syscalls after the dial.
//
// The buffer is twice the largest message, so a whole message always fits
// behind whatever partial one the last read left, and is pooled because it
// is 32 KB: allocating it per read was the direct client's biggest
// allocation when it was a 16 KB body, about 26 MB a minute.
const directReaderSize = 2 * directMaxMessage

var directReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, directReaderSize) }}

// directReplies reads the server's messages until it says the command list
// is done.
func directReplies(ctx context.Context, conn net.Conn, combined bool) (stdout, stderr []byte, exit int, err error) {
	var out, errOut []byte
	toErr := &errOut
	if combined {
		toErr = &out
	}
	streams := map[uint32]*[]byte{}
	in := directReaders.Get().(*bufio.Reader)
	in.Reset(conn)
	// Every case below copies what it keeps out of the reader's buffer, so
	// nothing read into it outlives this call, and the pooled reader lets go
	// of the connection.
	defer func() {
		in.Reset(nil)
		directReaders.Put(in)
	}()
	for {
		header, err := in.Peek(directHeaderSize)
		if err != nil {
			if ctx.Err() != nil {
				return out, errOut, 1, fmt.Errorf("direct tmux: %w", ctx.Err())
			}
			return out, errOut, 1, fmt.Errorf("%w: %v", errDirectLost, err)
		}
		kind := binary.NativeEndian.Uint32(header[0:4])
		length := int(binary.NativeEndian.Uint16(header[4:6]))
		if length < directHeaderSize || length > directMaxMessage {
			return out, errOut, 1, fmt.Errorf("direct tmux: bad message length %d", length)
		}
		message, err := in.Peek(length)
		if err != nil {
			return out, errOut, 1, fmt.Errorf("%w: %v", errDirectLost, err)
		}
		data := message[directHeaderSize:]
		// Discarding what Peek just returned cannot fail; data stays valid
		// until the next Peek.
		_, _ = in.Discard(length)
		switch kind {
		case msgVersion:
			return nil, nil, 1, errDirectVersion
		case msgWriteOpen:
			// {stream, fd, flags} then an optional path. Only the client's
			// own stdout and stderr are accepted; a write to a file path
			// (save-buffer, pipe-pane output) is refused as tmux's client
			// refuses a stream it cannot open.
			if len(data) < 12 {
				return out, errOut, 1, fmt.Errorf("direct tmux: short MSG_WRITE_OPEN")
			}
			stream := binary.NativeEndian.Uint32(data[0:4])
			fd := int32(binary.NativeEndian.Uint32(data[4:8]))
			errno := int32(0)
			switch {
			case len(data) != 12:
				errno = int32(syscall.EBADF)
			case fd == 1:
				streams[stream] = &out
			case fd == 2:
				streams[stream] = toErr
			default:
				errno = int32(syscall.EBADF)
			}
			reply := append(int32Bytes(int32(stream)), int32Bytes(errno)...)
			if _, err := conn.Write(appendMessage(nil, msgWriteReady, reply)); err != nil {
				return out, errOut, 1, fmt.Errorf("direct tmux: write ready: %w", err)
			}
		case msgWrite:
			if len(data) < 4 {
				return out, errOut, 1, fmt.Errorf("direct tmux: short MSG_WRITE")
			}
			if target, ok := streams[binary.NativeEndian.Uint32(data[0:4])]; ok {
				*target = append(*target, data[4:]...)
			}
		case msgWriteClose, msgFlags, msgReadCancel:
		case msgReadOpen:
			// A command that wants the client's stdin (load-buffer -,
			// source-file -): there is none. tmux answers a stream it
			// cannot open with READ_DONE and the errno.
			if len(data) < 8 {
				return out, errOut, 1, fmt.Errorf("direct tmux: short MSG_READ_OPEN")
			}
			reply := append(append([]byte(nil), data[0:4]...), int32Bytes(int32(syscall.EBADF))...)
			if _, err := conn.Write(appendMessage(nil, msgReadDone, reply)); err != nil {
				return out, errOut, 1, fmt.Errorf("direct tmux: read done: %w", err)
			}
		case msgExit:
			// {retval} then an optional message, which tmux's client prints
			// to stderr on a line of its own.
			code := 0
			if len(data) >= 4 {
				code = int(int32(binary.NativeEndian.Uint32(data[0:4])))
			}
			if len(data) > 4 {
				message := data[4:]
				if i := strings.IndexByte(string(message), 0); i >= 0 {
					message = message[:i]
				}
				*toErr = append(append(*toErr, message...), '\n')
			}
			return out, errOut, code, nil
		case msgDetach, msgDetachKill:
			if _, err := conn.Write(appendMessage(nil, msgExiting, nil)); err != nil {
				return out, errOut, 1, fmt.Errorf("direct tmux: exiting: %w", err)
			}
		case msgExited:
			return out, errOut, 0, nil
		default:
			return out, errOut, 1, fmt.Errorf("%w: type %d", errDirectUnsupported, kind)
		}
	}
}

// appendMessage frames one imsg the way tmux's proc_send does: peerid is the
// protocol version, pid is -1, no fd.
func appendMessage(buf []byte, kind uint32, data []byte) []byte {
	var header [directHeaderSize]byte
	binary.NativeEndian.PutUint32(header[0:4], kind)
	binary.NativeEndian.PutUint16(header[4:6], uint16(directHeaderSize+len(data)))
	binary.NativeEndian.PutUint16(header[6:8], 0)
	binary.NativeEndian.PutUint32(header[8:12], directProtocolVersion)
	binary.NativeEndian.PutUint32(header[12:16], 0xffffffff)
	buf = append(buf, header[:]...)
	return append(buf, data...)
}

func int32Bytes(v int32) []byte {
	b := make([]byte, 4)
	binary.NativeEndian.PutUint32(b, uint32(v))
	return b
}

func cString(s string) []byte {
	return append([]byte(s), 0)
}

// envValue is getenv over a slice: the first entry for key wins.
func envValue(environ []string, key string) string {
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// directUTF8 is tmux.c's rule for a client that may be sent UTF-8: TMUX is
// set, or the first non-empty of LC_ALL, LC_CTYPE, LANG names UTF-8. It
// decides how display-message and list output is sanitised, so it has to
// match the fork's or the two would print different bytes.
func directUTF8(environ []string) bool {
	has := func(key string) bool {
		for _, kv := range environ {
			if k, _, ok := strings.Cut(kv, "="); ok && k == key {
				return true
			}
		}
		return false
	}
	if has("TMUX") {
		return true
	}
	s := envValue(environ, "LC_ALL")
	if s == "" {
		s = envValue(environ, "LC_CTYPE")
	}
	if s == "" {
		s = envValue(environ, "LANG")
	}
	s = strings.ToUpper(s)
	return strings.Contains(s, "UTF-8") || strings.Contains(s, "UTF8")
}

// directCWD is tmux's find_cwd without the $PWD preference; only commands
// that start something (new-session, new-window without -c) read it.
func directCWD() string {
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "/"
}
