package sysstat

import (
	"strings"
	"sync"
	"syscall"
	"time"
)

// A process's stat file is read again on every pass for as long as the
// process lives: by the tree sampler, by the hog sampler and by the adopt
// table, every couple of seconds each. Opening it is most of what reading it
// costs -- the path walk through /proc and the lookup of the pid behind it --
// and the close is a third syscall on top. So the descriptor is kept open and
// read with pread at offset 0, one syscall a read.
//
// That is the same answer a fresh open would give, for three reasons:
//
//   - stat is a seq_file, and a read at offset 0 renders the process afresh.
//     Nothing from an earlier read is replayed.
//   - The descriptor holds the process's struct pid, not its number. Once the
//     process has been reaped a read through it fails with ESRCH, and a new
//     process that is later given the same number has a different struct pid,
//     so a kept descriptor can never answer for it. A failed read closes the
//     descriptor and falls back to opening the path, which reaches whatever
//     now owns the number, or nothing.
//   - Only stat files under the real /proc are kept. A fixture tree of plain
//     files would keep reading a deleted file's old bytes, and the files that
//     pin more than a struct pid (smaps_rollup takes the address space) or
//     read empty rather than failing for a dead task (task/<tid>/children)
//     are left on the open-read-close path.
//
// The cost is a descriptor and a page of seq_file buffer in the kernel per
// kept process. Both are bounded: at most heldCap descriptors are kept, and
// one not read for heldIdle is closed, so a process that left every tree
// stops holding one within a minute or so.

const (
	// heldCap bounds the descriptors kept. A board's session trees run to a
	// few hundred processes; past the cap a stat is read the old way. The
	// cap is also kept under an eighth of RLIMIT_NOFILE, so on a host with a
	// low limit these never crowd out the board's own files and sockets.
	heldCap = 1024
	// heldIdle is how long a kept descriptor may go unread before it is
	// closed. The slowest reader runs every few seconds, so this only ever
	// closes descriptors for processes nothing reads any more.
	heldIdle = 30 * time.Second
)

var held = struct {
	sync.Mutex
	fds   map[string]*heldFD
	limit int
	swept time.Time
}{fds: map[string]*heldFD{}, limit: -1}

type heldFD struct {
	fd int
	// used is whether the descriptor was read since the last sweep.
	used bool
}

// holdable is whether path's descriptor may be kept: a pid's stat under the
// real /proc, and not /proc/self, whose meaning is the reader's own pid.
func holdable(path string) bool {
	return strings.HasPrefix(path, "/proc/") && strings.HasSuffix(path, "/stat") &&
		!strings.HasPrefix(path, "/proc/self/") && !strings.HasPrefix(path, "/proc/thread-self/")
}

// heldLimit is heldCap, lowered to an eighth of the soft descriptor limit.
func heldLimit() int {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0
	}
	if eighth := lim.Cur / 8; eighth < heldCap {
		return int(eighth)
	}
	return heldCap
}

// readHeld reads path through its kept descriptor, opening and keeping one
// when there is room. It reports false only when the path cannot be opened.
//
// The read happens under the lock: the hog sampler and the poller read on
// different goroutines, and a sweep closing a descriptor while another
// goroutine reads it would let the number be reused for some other file in
// between. A stat read is microseconds, so holding the lock across it costs
// nothing either reader would notice. The parse runs after the lock is
// released, so a parse that reads another /proc file cannot deadlock.
func readHeld(path string, parse func([]byte)) bool {
	buf := procBufs.Get().(*[]byte)
	body, ok := heldBytes(path, (*buf)[:0])
	if !ok {
		procBufs.Put(buf)
		return false
	}
	parse(body)
	if cap(body) == cap(*buf) {
		procBufs.Put(buf)
	}
	return true
}

func heldBytes(path string, body []byte) ([]byte, bool) {
	held.Lock()
	defer held.Unlock()
	now := time.Now()
	if held.limit < 0 {
		held.limit = heldLimit()
		held.swept = now
	}
	if now.Sub(held.swept) >= heldIdle {
		sweepHeld()
		held.swept = now
	}
	if h, ok := held.fds[path]; ok {
		if read, ok := preadAll(h.fd, body); ok {
			h.used = true
			return read, true
		}
		// Reaped, or the number now belongs to someone else: either way
		// this descriptor is done, and the path decides what is there now.
		syscall.Close(h.fd)
		delete(held.fds, path)
	}
	fd, ok := openProc(path, syscall.O_RDONLY)
	if !ok {
		return body, false
	}
	read, ok := preadAll(fd, body)
	if !ok || len(held.fds) >= held.limit {
		syscall.Close(fd)
		// A read that fails on a descriptor just opened is a process that
		// exited in between, which the open-read-close path reports as a
		// file with nothing in it; keep that answer.
		return read, true
	}
	// A copy, so the caller's path does not escape to the heap on every read
	// just because the first one was kept.
	held.fds[strings.Clone(path)] = &heldFD{fd: fd, used: true}
	return read, true
}

// preadAll reads the whole file from offset 0 into body. It reports false
// when the first read fails, which on a kept stat descriptor means the
// process is gone.
func preadAll(fd int, body []byte) ([]byte, bool) {
	body = body[:0]
	for {
		if len(body) == cap(body) {
			grown := make([]byte, len(body), cap(body)*2)
			copy(grown, body)
			body = grown
		}
		n, err := syscall.Pread(fd, body[len(body):cap(body)], int64(len(body)))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return body, len(body) > 0
		}
		if n > 0 {
			body = body[:len(body)+n]
		}
		// A short read is the end of a seq_file; see withProcFile.
		if n <= 0 || len(body) < cap(body) {
			return body, true
		}
	}
}

// sweepHeld closes every descriptor nothing has read since the last sweep.
// The caller holds held's lock.
func sweepHeld() {
	for path, h := range held.fds {
		if !h.used {
			syscall.Close(h.fd)
			delete(held.fds, path)
			continue
		}
		h.used = false
	}
}
