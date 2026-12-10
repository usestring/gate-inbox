package adopt

import (
	"strconv"

	"github.com/usestring/gate-inbox/internal/sysstat"
)

// readChildLists is pid's children as the kernel lists them under root, the
// proc mount: every thread's task/<tid>/children, since a child belongs to
// the thread that forked it and an agent runtime forks from whichever thread
// it likes. A process that has gone, or a list this user cannot read, adds
// nothing, which is the same weaker answer a snapshot gives for them.
func readChildLists(root string, pid int32) []int32 {
	var children []int32
	tasks := root + "/" + strconv.Itoa(int(pid)) + "/task"
	sysstat.ListProcDir(tasks, func(tid string) {
		if tid == "." || tid == ".." {
			return
		}
		sysstat.ReadProcFile(tasks+"/"+tid+"/children", func(raw []byte) {
			children = appendPIDs(children, raw)
		})
	})
	return children
}

// appendPIDs appends the pids in a children file: decimal pids, each
// followed by a space. A value past the int32 range is dropped rather than
// wrapped into a pid some other process happens to hold.
func appendPIDs(pids []int32, raw []byte) []int32 {
	var (
		n        int64
		digits   bool
		overflow bool
	)
	flush := func() {
		if digits && !overflow {
			pids = append(pids, int32(n))
		}
		n, digits, overflow = 0, false, false
	}
	for _, c := range raw {
		if c >= '0' && c <= '9' {
			digits = true
			if !overflow {
				n = n*10 + int64(c-'0')
				if n > 1<<31-1 {
					overflow = true
				}
			}
			continue
		}
		flush()
	}
	flush()
	return pids
}
