// Package procsnap records the process table at the moment a gate-inbox
// process is signalled from outside.
//
// Go cannot read who sent a signal without cgo, so the next best evidence is
// what was running when it landed: a `kill`, `pkill` or `tmux kill-server`
// may have exited already, but the shell, script or test binary that ran it
// usually has not, and its start time lines up with the transcript that
// started it.
package procsnap

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// Window is how long one snapshot answers for. Every gate-inbox process
	// of a board dies together when something kills them all, and they all
	// would see the same table.
	Window = 10 * time.Second
	// Kept is how many snapshot files are kept; the oldest go first.
	Kept = 20
	// maxBytes caps one file; the newest processes come first, so a cut
	// loses the oldest.
	maxBytes = 2 << 20
	// maxLine caps one process's line: enough of a command line to tell
	// what ran it, without a megabyte of node flags.
	maxLine = 2000
	prefix  = "procs-"
	suffix  = ".txt"
	// EndMark closes a snapshot the pipeline finished writing.
	EndMark = "end of snapshot"
)

// script lists every process, newest first, leaving out its own pipeline.
// etime is the sort key because lstart does not sort as text and BSD and
// procps print etime alike: [[dd-]hh:]mm:ss.
var script = `ps -A -ww -o pid=,ppid=,pgid=,user=,etime=,lstart=,command= 2>&1 |
awk -v self=$$ -v max=` + strconv.Itoa(maxLine) + ` '$3 == self { next }
{ n = split($5, t, /[-:]/); s = t[n] + 60*t[n-1]
  if (n > 2) s += 3600*t[n-2]
  if (n > 3) s += 86400*t[n-3]
  printf "%d\t%s\n", s, substr($0, 1, max) }' |
sort -n -k1,1 | cut -f2- | head -c ` + strconv.Itoa(maxBytes) + `
printf '\n%s\n' "` + EndMark + `"
`

// Take starts a snapshot in dir and returns its path at once. A snapshot
// already started in the same Window is reused, so its path is returned
// without another one being taken. It never waits for ps: the caller is
// usually about to exit, and the pipeline runs in a session of its own, so
// neither that exit nor a signal aimed at the caller's process group or
// terminal stops it.
func Take(dir, reason string) (string, error) {
	return take(dir, reason, time.Now())
}

func take(dir, reason string, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, prefix+now.UTC().Truncate(Window).Format("20060102T150405Z")+suffix)
	// O_EXCL makes the first process in the window the one that takes it,
	// across processes and without a lock.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	fmt.Fprintf(f, "gate-inbox process table, newest first, %s\ntaken by pid %d (%s)\ncolumns: pid ppid pgid user elapsed started command\n\n",
		now.Format(time.RFC3339Nano), os.Getpid(), reason)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Stdout = f
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return path, err
	}
	go func() { _ = cmd.Wait() }()
	prune(dir, Kept)
	return path, nil
}

// prune keeps the newest keep snapshots. Names sort by time.
func prune(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if name := entry.Name(); !entry.IsDir() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix) {
			names = append(names, name)
		}
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names)
	for _, name := range names[:len(names)-keep] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}
