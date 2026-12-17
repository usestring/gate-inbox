package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// RelayWorkerEnv marks a session's MCP worker that a relay started. It is
// mcprelay.WorkerEnv, which imports nothing of the store; a test there keeps
// the two equal.
const RelayWorkerEnv = "GATE_INBOX_MCP_WORKER"

// LiveProcess is a process other than this one that uses a database.
type LiveProcess struct {
	PID int `json:"pid"`
	// Known is the newest migration its build carries, 0 when unknown: a
	// build from before processes registered themselves, found by scanning
	// the process table instead.
	Known   int64  `json:"known"`
	Command string `json:"command"`
}

func (p LiveProcess) String() string {
	build := "a build from before schema compatibility was recorded"
	if p.Known > 0 {
		build = fmt.Sprintf("a build that knows migrations up to %d", p.Known)
	}
	command := p.Command
	if len(command) > 200 {
		command = command[:200] + "..."
	}
	return fmt.Sprintf("pid %d, %s: %s", p.PID, build, command)
}

// procsDir is where each process using the database at dbPath registers
// itself, one file each, so a board about to apply a migration that is not
// compatible can tell which builds still have it open.
func procsDir(dbPath string) string {
	return dbPath + ".procs"
}

// registration is one process's entry in procsDir.
type registration struct {
	PID     int    `json:"pid"`
	Known   int64  `json:"known"`
	Command string `json:"command"`
}

var registrations struct {
	sync.Mutex
	// held is the open, share-locked entry per database path, kept for the
	// process's life: the lock is what says the process is still alive,
	// and the kernel drops it with the process, however it ends.
	held map[string]*os.File
}

// tracked is whether this process registers itself; see TrackThisProcess.
var tracked atomic.Bool

// TrackThisProcess makes this process register itself in procsDir beside
// every database it opens for writing, for as long as it runs. The
// long-lived ones call it -- the board and the MCP servers, which hold a
// session's tools for weeks -- so a board about to apply a migration they
// cannot work beside can name them. A one-shot verb or hook does not: it
// would leave an entry behind on every run for a window of milliseconds.
func TrackThisProcess() { tracked.Store(true) }

// register records this process as a user of the database at dbPath, once
// per process and path, when it is tracked. It is best effort: a process
// that cannot register is still found by the process-table scan where there
// is one. Entries their processes left behind are removed on the way.
func register(dbPath string) {
	if !tracked.Load() {
		return
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return
	}
	registrations.Lock()
	defer registrations.Unlock()
	if _, ok := registrations.held[abs]; ok {
		return
	}
	if registrations.held == nil {
		registrations.held = map[string]*os.File{}
	}
	// Note the attempt, so a failure is not retried on every open.
	registrations.held[abs] = nil
	dir := procsDir(abs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			readRegistration(filepath.Join(dir, entry.Name()))
		}
	}
	// The name is unique for the process's whole life, so a stale entry left
	// by a dead process whose pid was reused is never this one's file.
	name := fmt.Sprintf("%d.%d", os.Getpid(), time.Now().UnixNano())
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		file.Close()
		os.Remove(file.Name())
		return
	}
	data, _ := json.Marshal(registration{PID: os.Getpid(), Known: KnownVersion(), Command: selfCommand()})
	if _, err := file.Write(data); err != nil {
		file.Close()
		os.Remove(file.Name())
		return
	}
	registrations.held[abs] = file
}

func selfCommand() string {
	return strings.Join(os.Args, " ")
}

// LiveProcesses lists the processes other than this one that use the
// database at dbPath: every live registered one, with the build it says it
// is, and, where the process table can be read, every gate-inbox process of a
// different binary whose state directory is the database's that has not
// registered, as of an unknown build. Stale entries are removed on the way.
func LiveProcesses(dbPath string) []LiveProcess {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		abs = dbPath
	}
	var live []LiveProcess
	seen := map[int]bool{os.Getpid(): true}
	dir := procsDir(abs)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		reg, alive := readRegistration(path)
		if !alive || seen[reg.PID] {
			continue
		}
		seen[reg.PID] = true
		live = append(live, LiveProcess(reg))
	}
	for _, proc := range unregisteredProcesses(abs) {
		if !seen[proc.PID] {
			seen[proc.PID] = true
			live = append(live, proc)
		}
	}
	return live
}

// readRegistration reads one entry and whether its process is alive: an
// entry whose lock can be taken has no holder left, and is removed.
func readRegistration(path string) (registration, bool) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return registration{}, false
	}
	defer file.Close()
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		os.Remove(path)
		return registration{}, false
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return registration{}, false
	}
	var reg registration
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &reg) != nil {
		// Held but not yet written: a process registering right now. Its
		// pid is in the name; its build is not known yet, so it counts as
		// an older one.
		pid, _, _ := strings.Cut(filepath.Base(path), ".")
		reg = registration{}
		reg.PID, _ = strconv.Atoi(pid)
	}
	return reg, true
}
