package piext

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/providers"
)

// The extension registers the provider the board's wiring hands it, under
// the variable the wiring writes, before anything else it registers.
func TestTheExtensionRegistersTheLaunchsProvider(t *testing.T) {
	source := string(Source())
	if !strings.Contains(source, `process.env.`+providers.PiProviderEnv) {
		t.Fatalf("the extension does not read %s", providers.PiProviderEnv)
	}
	if !strings.Contains(source, "registerProvider") {
		t.Fatal("the extension registers no provider")
	}
	body := source[strings.Index(source, "export default function gateInbox"):]
	if p, tools := strings.Index(body, "boardProvider(pi)"), strings.Index(body, "boardTools(pi)"); p < 0 || p > tools {
		t.Fatal("the provider is not registered first, where startup model selection sees it")
	}
}
