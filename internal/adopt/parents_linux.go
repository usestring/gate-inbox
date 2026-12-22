//go:build linux

package adopt

import (
	"bytes"
	"os"
	"strconv"
	"sync"

	"github.com/usestring/gate-inbox/internal/sysstat"
)

// readParents maps every process on the machine to its children, read
// straight from /proc: one stat file per process, its ppid the only field
// taken. gopsutil's Ppid parses the whole line and re-reads /proc/stat for
// the boot time on every call, which on a box of 1,600 processes made one
// table 190ms and 39MB; the naming sweep and the adoption scan each build
// one per pass.
func readParents() map[int32][]int32 { return readParentsAt("/proc") }

// readParentsAt is readParents under an arbitrary proc root, so a test can
// build the eager table over a fake tree and hold the lazy one to it.
func readParentsAt(root string) map[int32][]int32 {
	children := map[int32][]int32{}
	sysstat.ListProcDir(root, func(name string) {
		pid, err := strconv.ParseInt(name, 10, 32)
		if err != nil {
			return
		}
		sysstat.ReadProcFile(root+"/"+name+"/stat", func(raw []byte) {
			if ppid, ok := statParent(raw); ok {
				children[ppid] = append(children[ppid], int32(pid))
			}
		})
	})
	return children
}

// childListRoot is "/proc" when this kernel publishes per-task children
// lists (CONFIG_PROC_CHILDREN), "" when it does not and the eager table is
// the only way to answer. Checked once on our own main thread, which always
// exists: absent there, it is absent everywhere.
var childListRoot = sync.OnceValue(func() string {
	self := strconv.Itoa(os.Getpid())
	if sysstat.ReadProcFile("/proc/self/task/"+self+"/children", func([]byte) {}) {
		return "/proc"
	}
	return ""
})

// statParent is the ppid in one /proc/<pid>/stat line. The fields are counted
// from the last ')', since the comm before it is parenthesised and may hold
// spaces and parentheses of its own; state and then ppid follow it.
func statParent(raw []byte) (int32, bool) {
	comm := bytes.LastIndexByte(raw, ')')
	if comm < 0 {
		return 0, false
	}
	fields := bytes.Fields(raw[comm+1:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.ParseInt(string(fields[1]), 10, 32)
	if err != nil {
		return 0, false
	}
	return int32(ppid), true
}
