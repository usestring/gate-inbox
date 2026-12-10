// Package boardhelper ties the long-lived processes a board's sessions share
// to the board, so they end with it instead of outliving it.
//
// Two helpers outlive the process that starts them on purpose: the shared
// MCP server (mcp-serve), which every claude session of a config dir calls,
// and the shared opencode server's supervisor (opencode-serve), which every
// opencode TUI is attached to. Both run detached so a session ending, or a
// board restarting, does not take everyone's tools or server with it. The
// cost was that nothing ended them: a board killed for good, or a test
// home's board, left them running for days, each holding a tmux control
// client on the poll anchor for as long as it lived.
//
// Each helper now records itself under its config dir and holds a lock on
// that record for its whole life, which is what lets a board tell a live
// helper of its own from a stale file or a reused pid. A helper follows
// whichever board holds the config dir, so a restarted board adopts the
// running ones and nothing an attached session depends on is dropped; once
// no board has held the config dir for FollowGrace, the helper exits.
package boardhelper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/singleton"
)

// dirName is the directory under the config dir that holds helper records.
const dirName = "helpers"

const (
	// FollowEvery is how often a helper looks for its board: one read of a
	// small file and one kill -0.
	FollowEvery = 30 * time.Second
	// FollowGrace is how long a helper outlives its board. It covers a
	// restart, an upgrade, or an operator who quit and starts the board
	// again, none of which should drop a session's tools or server.
	FollowGrace = 5 * time.Minute
)

const (
	termGrace = 5 * time.Second
	killGrace = 2 * time.Second
	pollEvery = 50 * time.Millisecond
)

// Helper is this process's record as a helper of a config dir's board.
type Helper struct {
	configDir string
	path      string
	file      *os.File
	started   int64

	mu    sync.Mutex
	board int
}

// Record is a live helper as its record names it.
type Record struct {
	Kind    string
	PID     int
	Board   int   // the board it follows, 0 for none yet
	Started int64 // unix nanoseconds it registered at
	path    string
}

// Register records this process as a kind helper of configDir's board and
// holds the record's lock until Close. The lock is what makes the record
// proof: it is released only when this process exits or closes it, so a
// locked record always names a live helper and never a reused pid.
func Register(configDir, kind string) (*Helper, error) {
	dir := filepath.Join(configDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s.%d", kind, os.Getpid())
	path := filepath.Join(dir, name)
	// Locked and written under a hidden name, then renamed into place: a
	// board reading the directory never finds the record unlocked, which it
	// would take for a helper that has exited, or empty.
	pending := filepath.Join(dir, "."+name)
	file, err := os.OpenFile(pending, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock %s: %w", pending, err)
	}
	h := &Helper{configDir: configDir, file: file, started: time.Now().UnixNano()}
	if err := h.point(BoardPID(configDir)); err != nil {
		os.Remove(pending)
		h.Close()
		return nil, err
	}
	if err := os.Rename(pending, path); err != nil {
		os.Remove(pending)
		h.Close()
		return nil, err
	}
	h.path = path
	return h, nil
}

// point rewrites the record to name board.
func (h *Helper) point(board int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.board = board
	if h.file == nil {
		return nil
	}
	return writeRecord(h.file, os.Getpid(), board, h.started)
}

func writeRecord(file *os.File, pid, board int, started int64) error {
	line := fmt.Sprintf("%d %d %d\n", pid, board, started)
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err := file.WriteAt([]byte(line), 0)
	return err
}

// Board is the board the record names.
func (h *Helper) Board() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.board
}

// Close removes the record. A helper that hands its work to another process,
// as the shared MCP server does on an upgrade, closes it at the handoff: what
// is left of it is draining and exits on its own.
func (h *Helper) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file == nil {
		return
	}
	if h.path != "" {
		os.Remove(h.path)
	}
	syscall.Flock(int(h.file.Fd()), syscall.LOCK_UN)
	h.file.Close()
	h.file = nil
}

// Bind registers this process as a kind helper of configDir and follows
// the board: the context it returns ends with ctx, or once no board has held
// configDir for FollowGrace. A helper that cannot record itself still runs,
// unbound, as it did before boards tracked their helpers. The caller closes
// the Helper when it is done; Close on a nil Helper does nothing.
func Bind(ctx context.Context, configDir, kind string) (context.Context, *Helper) {
	helper, err := Register(configDir, kind)
	if err != nil {
		logging.Warn("helper could not record itself for its board; it will not exit with it",
			"helper", kind, logging.Err(err))
		return ctx, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		select {
		case <-helper.Follow(ctx, FollowEvery, FollowGrace):
			logging.Info("helper exiting: no board has held its config dir",
				"helper", kind, "for", FollowGrace.String())
		case <-ctx.Done():
		}
	}()
	return ctx, helper
}

// Follow returns a channel that closes once no board has held configDir for
// grace, checking every interval. A board that takes over is adopted: the
// record is pointed at it and the clock starts again. A helper that has
// never seen a board -- one a launch started with no board running --
// keeps running, as it did before boards tracked their helpers.
func (h *Helper) Follow(ctx context.Context, every, grace time.Duration) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		var seen time.Time
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			if board := BoardPID(h.configDir); board != 0 {
				seen = time.Now()
				if board != h.Board() {
					h.point(board)
				}
			} else if !seen.IsZero() && time.Since(seen) >= grace {
				close(gone)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return gone
}

// BoardPID is the pid of the board holding configDir, or 0 when none is
// running. It reads the pid the board wrote into its singleton lock rather
// than probing the lock, which a starting board could mistake for a holder.
// A pid reused by another process reads as a live board, which only keeps
// a helper running longer.
func BoardPID(configDir string) int {
	data, err := os.ReadFile(filepath.Join(configDir, singleton.FileName))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return 0
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return 0
	}
	return pid
}

// Live is every helper of configDir that is still running, removing the
// records of those that are not.
func Live(configDir string) []Record {
	dir := filepath.Join(configDir, dirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var live []Record
	for _, entry := range entries {
		kind, _, ok := strings.Cut(entry.Name(), ".")
		if !ok || entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		rec, held := read(path)
		if !held {
			continue
		}
		rec.Kind = kind
		live = append(live, rec)
	}
	return live
}

// read reports whether path's helper still holds it, and what it says. A
// record nobody holds is left by a helper that exited without closing it,
// and is removed.
func read(path string) (Record, bool) {
	file, err := os.Open(path)
	if err != nil {
		return Record{}, false
	}
	defer file.Close()
	if syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		os.Remove(path)
		syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		return Record{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, false
	}
	rec := Record{path: path}
	if _, err := fmt.Sscan(string(data), &rec.PID, &rec.Board, &rec.Started); err != nil || rec.PID <= 0 {
		// Locked but not yet written: a helper mid-registration.
		return Record{}, false
	}
	return rec, true
}

// Adopted is what Adopt did.
type Adopted struct {
	Kept   []Record // helpers now pointed at the board
	Reaped []Record // helpers a newer one of their kind replaced
}

// Adopt points every running helper of configDir at board, which a board
// calls once it holds the config dir, so the helpers the board before it
// left are this one's from the start. Of two helpers of one kind, the newer
// is the one sessions reach -- a launch starts another only when the first
// stopped answering -- so the older is ended.
func Adopt(configDir string, board int) Adopted {
	byKind := map[string][]Record{}
	for _, rec := range Live(configDir) {
		byKind[rec.Kind] = append(byKind[rec.Kind], rec)
	}
	var out Adopted
	for _, recs := range byKind {
		sort.Slice(recs, func(i, j int) bool { return recs[i].Started > recs[j].Started })
		for i, rec := range recs {
			if i > 0 {
				if end(rec) {
					out.Reaped = append(out.Reaped, rec)
				}
				continue
			}
			if rec.Board != board {
				if file, err := os.OpenFile(rec.path, os.O_RDWR, 0); err == nil {
					writeRecord(file, rec.PID, board, rec.Started)
					file.Close()
				}
				rec.Board = board
			}
			out.Kept = append(out.Kept, rec)
		}
	}
	return out
}

// end stops a helper, asking first. Each step is taken only while its record
// is still held, so a signal never reaches a pid that has been reused.
func end(rec Record) bool {
	if _, held := read(rec.path); !held {
		return true
	}
	syscall.Kill(rec.PID, syscall.SIGTERM)
	if released(rec.path, termGrace) {
		return true
	}
	if _, held := read(rec.path); !held {
		return true
	}
	syscall.Kill(rec.PID, syscall.SIGKILL)
	return released(rec.path, killGrace)
}

// released waits up to limit for path's helper to let go of it.
func released(path string, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		if _, held := read(path); !held {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(pollEvery)
	}
}
