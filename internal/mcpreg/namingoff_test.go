package mcpreg

import (
	"strings"
	"testing"
)

// steeringNamingAsks are fragments of each way the steering can ask a session
// to name itself.
var steeringNamingAsks = []string{"# Session naming", "rename", "placeholder name", "name it once"}

// With [naming] ask off, nothing a session of any CLI reads at start asks it
// for a name: the server's block, the launch steering, an adopted opencode's
// plugin steering, pi's system prompt, and the child report note claude's
// SessionStart hook prints.
func TestNoSteeringAsksForANameWithAskOff(t *testing.T) {
	texts := map[string]string{"pi": PiSteering(false, true), "child report note": ChildReportNote}
	for style := range builtinDelegation {
		texts[style+" launch steering"] = launchSteering(style)
		texts[style+" adopted plugin steering"] = AdoptedPluginSteering(style, false)
		if text, carried := ServerSteering(style, false); carried {
			texts[style+" server steering"] = text
		}
	}
	for where, text := range texts {
		for _, ask := range steeringNamingAsks {
			if strings.Contains(text, ask) {
				t.Errorf("%s carries naming text %q with ask off:\n%s", where, ask, text)
			}
		}
	}
}

// The test above only means something if the same steering with ask on does
// carry what it looks for.
func TestSteeringWithAskOnCarriesTheNamingTheOffTestLooksFor(t *testing.T) {
	server, _ := ServerSteering("opencode", true)
	for where, text := range map[string]string{
		"opencode server steering":         server,
		"pi":                               PiSteering(true, true),
		"opencode adopted plugin steering": AdoptedPluginSteering("opencode", true),
	} {
		if !strings.Contains(text, "rename") {
			t.Errorf("%s asks for no name with ask on:\n%s", where, text)
		}
	}
	if !strings.Contains(server, "# Session naming") {
		t.Errorf("opencode server steering lacks its naming section with ask on:\n%s", server)
	}
}
