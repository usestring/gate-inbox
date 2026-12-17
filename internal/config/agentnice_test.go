package config

import (
	"runtime"
	"testing"
)

// Agents launch at nice 10 unless agent_nice says otherwise; 0 turns the
// lowering off, and a value outside 0..19 is held to it rather than refused,
// so an agent never runs above the server's priority.
func TestLaunchNiceDefaultsToTenAndClamps(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if got := loadText(t, "agent_nice = 5\n").LaunchNice(); got != 0 {
			t.Fatalf("LaunchNice on %s = %d, want 0", runtime.GOOS, got)
		}
		return
	}
	for _, tc := range []struct {
		text string
		want int
	}{
		{"", DefaultAgentNice},
		{"agent_nice = 0\n", 0},
		{"agent_nice = 5\n", 5},
		{"agent_nice = -5\n", 0},
		{"agent_nice = 40\n", 19},
	} {
		if got := loadText(t, tc.text).LaunchNice(); got != tc.want {
			t.Errorf("%q: LaunchNice = %d, want %d", tc.text, got, tc.want)
		}
	}
}
