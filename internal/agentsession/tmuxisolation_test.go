package agentsession

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// The process-tree tests start real processes; tmuxtest.Main gives them a
// private tmux environment, as every package that spawns must have.
func TestMain(m *testing.M) {
	tmuxtest.Main(m)
}
