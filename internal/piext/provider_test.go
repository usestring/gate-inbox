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

// pi sends no session id on the Anthropic wire, so the extension adds the
// conversation's own to requests for the board's provider, leaving one pi
// already sends in place.
func TestTheExtensionSendsTheConversationsIDToTheProvider(t *testing.T) {
	source := string(Source())
	start := strings.Index(source, "function providerSessionHeader")
	if start < 0 {
		t.Fatal("the extension has no session header for the provider")
	}
	body := source[start:]
	body = body[:strings.Index(body, "\n}\n")]
	for _, want := range []string{`"before_provider_headers"`, `event.headers["x-session-id"]`, "getSessionId", `"session-id"`, "model.provider !== provider"} {
		if !strings.Contains(body, want) {
			t.Errorf("providerSessionHeader lacks %s:\n%s", want, body)
		}
	}
	if !strings.Contains(source, "providerSessionHeader(pi, provider.name)") {
		t.Error("the session header is never installed")
	}
}
