package providers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ownDefaultModel is the model a CLI's own settings make its default, for a
// harness whose settings the core can read, and "" for the rest or when the
// settings name none. A launch on a provider that names no model would
// otherwise run on the provider's first model, and the operator's own choice
// would be overruled by whichever model a profile happens to list first.
// Replaced in tests.
var ownDefaultModel = func(harness string) string {
	if harness != HarnessPi {
		return ""
	}
	return piDefaultModel(piAgentDir())
}

// piAgentDir is pi's agent directory, resolved the way pi resolves it:
// PI_CODING_AGENT_DIR, else ~/.pi/agent. Empty with no home to resolve
// against.
func piAgentDir() string {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pi", "agent")
}

// piDefaultModel is defaultModel from settings.json in pi's agent directory,
// "" when the file is missing, unreadable or names none. pi keeps the
// provider apart (defaultProvider), so this is the bare model name a
// provider's model list spells.
func piDefaultModel(dir string) string {
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return ""
	}
	var settings struct {
		DefaultModel string `json:"defaultModel"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return ""
	}
	return strings.TrimSpace(settings.DefaultModel)
}
