package accounts

import (
	"sync"

	"github.com/usestring/gate-inbox/extension"
)

var (
	decidersMu      sync.Mutex
	resolveDeciders = func() []extension.ToolDecider { return nil }
)

// UseToolDeciders sets how this process finds the build's ToolDeciders:
// resolve is called whenever auto or the new-session box needs one. It
// returns a func restoring the previous resolver, for tests.
func UseToolDeciders(resolve func() []extension.ToolDecider) (restore func()) {
	decidersMu.Lock()
	defer decidersMu.Unlock()
	previous := resolveDeciders
	resolveDeciders = resolve
	return func() {
		decidersMu.Lock()
		defer decidersMu.Unlock()
		resolveDeciders = previous
	}
}

// ToolDecider is the build's first enabled ToolDecider, or nil when it has
// none and auto asks the account chooser.
func ToolDecider() extension.ToolDecider {
	decidersMu.Lock()
	resolve := resolveDeciders
	decidersMu.Unlock()
	for _, decider := range resolve() {
		if decider != nil {
			return decider
		}
	}
	return nil
}
