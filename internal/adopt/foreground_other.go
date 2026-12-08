//go:build !darwin

package adopt

import "github.com/shirou/gopsutil/v4/process"

func inForeground(proc *process.Process) bool {
	foreground, err := proc.Foreground()
	return err == nil && foreground
}
