package adopt

import (
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

func inForeground(proc *process.Process) bool {
	// Read the terminal's foreground group from the kernel so scans work
	// without spawning ps, including under a sandbox.
	info, err := unix.SysctlKinfoProc("kern.proc.pid", int(proc.Pid))
	if err != nil {
		return false
	}
	tty := info.Eproc
	return tty.Tdev != -1 && tty.Tpgid > 0 && tty.Pgid == tty.Tpgid
}
