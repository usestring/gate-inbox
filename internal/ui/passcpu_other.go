//go:build !unix

package ui

import "time"

// processCPU is unknown off Unix; the pass span then leaves process.cpu out.
func processCPU() (time.Duration, bool) { return 0, false }
