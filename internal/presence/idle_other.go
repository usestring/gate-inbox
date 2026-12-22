//go:build !darwin

package presence

import "time"

// machineIdle has no machine-wide reading off macOS; presence then comes from
// input to the board alone.
func machineIdle() (time.Duration, bool) { return 0, false }
