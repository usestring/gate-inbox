package providers

import (
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

// Test isolation unsets every variable a provider's wiring can set, so a test
// run from a session on a provider starts from the environment of one that is
// not. A variable added to a wiring and missed there would leak the operator's
// value into the launch tests again.
func TestIsolationUnsetsEveryWiredVariable(t *testing.T) {
	check := func(where, key string) {
		if !tmuxtest.IsProviderEnv(key) {
			t.Errorf("%s sets %s, which tmuxtest does not unset", where, key)
		}
	}
	for _, key := range wiredEnv {
		check("Unwire", key)
	}
	for harness, wire := range builtin {
		for _, style := range builtinWires[harness] {
			launch := extension.ProviderLaunch{
				Provider: extension.ProviderSpec{Name: "proxy", Wire: style, BaseURL: "https://proxy.example", Headers: map[string]string{"X-Team": "a"}},
				Model:    "gpt-test",
				Env:      map[string]string{extension.ProviderKeyEnv: "test-key"},
			}
			wiring, err := wire(launch)
			if err != nil {
				t.Fatalf("%s on %s: %v", harness, style, err)
			}
			for key := range wiring.Env {
				check(harness+" on "+style, key)
			}
		}
	}
}
