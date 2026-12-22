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
// Replaced in tests. Pi's is the bare name its settings carry; opencode's is
// the "provider/model" its config carries, as written.
var ownDefaultModel = func(harness string) string {
	switch harness {
	case HarnessPi:
		return piDefaultModel(piAgentDir())
	case HarnessOpencode:
		return opencodeDefaultModel(opencodeConfigDir())
	}
	return ""
}

// bareModel is model with a provider prefix taken off, as a provider's model
// list spells it: "opencode-go/glm-5" is provider "opencode-go"'s "glm-5".
func bareModel(model string) string {
	if _, bare, ok := strings.Cut(model, "/"); ok {
		return bare
	}
	return model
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

// opencodeConfigDir is opencode's global config directory, resolved the way
// opencode resolves it: OPENCODE_CONFIG_DIR, else $XDG_CONFIG_HOME/opencode,
// else ~/.config/opencode. Empty with no home to resolve against.
func opencodeConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("OPENCODE_CONFIG_DIR")); dir != "" {
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); dir != "" {
		return filepath.Join(dir, "opencode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "opencode")
}

// opencodeDefaultModel is the model in dir's opencode.jsonc (else
// opencode.json): its `model` field as written, usually "provider/model".
// "" when neither file is there or neither names one. Only the global config
// is read; a project's own opencode config still wins inside opencode itself
// on a launch left to its own login, which is where an unserved default is
// left to run anyway.
func opencodeDefaultModel(dir string) string {
	if dir == "" {
		return ""
	}
	for _, name := range []string{"opencode.jsonc", "opencode.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var cfg struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(stripJSONC(data), &cfg) != nil {
			return ""
		}
		return strings.TrimSpace(cfg.Model)
	}
	return ""
}

// stripJSONC drops // and /* */ comments and trailing commas from JSONC
// text, respecting strings, so encoding/json can read the rest. Opencode's
// config is JSONC by default, comments and all.
func stripJSONC(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			out = append(out, c)
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i += 2
			for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
				i++
			}
			i++
		case c == ',':
			// A trailing comma has only a closer after it, past any
			// whitespace and comments.
			j := i + 1
			for j < len(data) {
				switch {
				case data[j] == ' ' || data[j] == '\t' || data[j] == '\n' || data[j] == '\r':
					j++
				case data[j] == '/' && j+1 < len(data) && data[j+1] == '/':
					for j < len(data) && data[j] != '\n' {
						j++
					}
				case data[j] == '/' && j+1 < len(data) && data[j+1] == '*':
					j += 2
					for j+1 < len(data) && !(data[j] == '*' && data[j+1] == '/') {
						j++
					}
					j += 2
				default:
					goto commaDone
				}
			}
		commaDone:
			if j >= len(data) || data[j] == '}' || data[j] == ']' {
				continue
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
