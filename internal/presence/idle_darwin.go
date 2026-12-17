//go:build darwin

package presence

import (
	"os/exec"
	"time"
)

// machineIdle is how long since the last keyboard, mouse or trackpad input
// anywhere on the Mac, as IOKit's HID system counts it.
func machineIdle() (time.Duration, bool) {
	out, err := exec.Command("ioreg", "-c", "IOHIDSystem", "-d", "4", "-r", "-k", "HIDIdleTime").Output()
	if err != nil {
		return 0, false
	}
	return parseIdle(out)
}
