package store

import (
	"os"
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// TestMain isolates this package's tests from any live tmux server, children
// included: see internal/tmuxtest.
func TestMain(m *testing.M) {
	// These tests migrate databases as the board does. The ones about who
	// may not call asAnotherProcess.
	AllowMigrations()
	if path := os.Getenv(holdHelperEnv); path != "" {
		os.Exit(holdHelper(path))
	}
	if path := os.Getenv(openHelperEnv); path != "" {
		os.Exit(openHelper(path))
	}
	tmuxtest.Main(m)
}
