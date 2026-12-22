//go:build unix

package ui

import (
	"syscall"
	"time"
)

// processCPU is the user and system CPU time this process has used, as the
// kernel accounts it: the figure top and ps report, rather than the Go
// runtime's own estimate.
func processCPU() (time.Duration, bool) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, false
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), true
}
