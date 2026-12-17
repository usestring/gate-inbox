package presence

import (
	"regexp"
	"strconv"
	"time"
)

var hidIdle = regexp.MustCompile(`"HIDIdleTime" = (\d+)`)

// parseIdle reads HIDIdleTime, in nanoseconds, out of ioreg's listing.
func parseIdle(out []byte) (time.Duration, bool) {
	m := hidIdle.FindSubmatch(out)
	if m == nil {
		return 0, false
	}
	ns, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(ns), true
}
