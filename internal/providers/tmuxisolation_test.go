package providers

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// TestMain isolates this package's tests from any live tmux server, children
// included: see internal/tmuxtest.
//
// It also hides the operator's own pi settings, which would otherwise change
// the model a launch that names none runs on; owndefault_test.go sets them.
func TestMain(m *testing.M) {
	ownDefaultModel = func(string) string { return "" }
	tmuxtest.Main(m)
}
