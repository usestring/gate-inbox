package closecmd

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// TestMain isolates the subprocesses that close-command tests start from live tmux sessions.
func TestMain(m *testing.M) {
	tmuxtest.Main(m)
}
