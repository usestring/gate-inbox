//go:build !linux

package adopt

import "github.com/shirou/gopsutil/v4/process"

// childListRoot is "" off Linux: there is no per-task children list to read
// lazily, so NewProcTable always builds the eager snapshot here.
func childListRoot() string { return "" }

// readParents maps every process on the machine to its children.
func readParents() map[int32][]int32 {
	children := map[int32][]int32{}
	procs, err := process.Processes()
	if err != nil {
		return children
	}
	for _, proc := range procs {
		ppid, err := proc.Ppid()
		if err != nil {
			continue
		}
		children[ppid] = append(children[ppid], proc.Pid)
	}
	return children
}
