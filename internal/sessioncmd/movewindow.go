package sessioncmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// Claude Code's context windows, in tokens: the standard one, and the one a
// model named with the [1m] suffix gets unless 1M is switched off.
const (
	standardWindow   = 200_000
	oneMillionWindow = 1_000_000
	// moveHeadroom is what a moved conversation must leave free in its
	// window: the resume's first turn adds the prompt, the system prompt
	// and a reply to the context the transcript last recorded.
	moveHeadroom  = 20_000
	oneMillionTag = "[1m]"
)

// moveFit is the window a moved conversation resumes with.
type moveFit struct {
	// Model is the model to resume on: the source's, or the source's with
	// the [1m] suffix when only the 1M window holds the conversation.
	Model string
	// EnableOneMillion turns the 1M window back on in the session's own
	// settings file, over a user setting that switched it off.
	EnableOneMillion bool
	// Note tells the operator a move changed the window.
	Note string
}

// fitMoveWindow picks the window a conversation of context tokens resumes
// in on a machine where oneMillionOff says whether the user's settings or
// environment switch the 1M window off. It never resumes into a window the
// conversation is already too big for, where every turn would fail with
// "Prompt is too long": it moves to the 1M window when the model has one,
// and refuses otherwise.
func fitMoveWindow(model string, context int, oneMillionOff bool) (moveFit, error) {
	fit := moveFit{Model: model}
	wide := strings.HasSuffix(strings.ToLower(model), oneMillionTag)
	window := standardWindow
	if wide && !oneMillionOff {
		window = oneMillionWindow
	}
	if context+moveHeadroom <= window {
		return fit, nil
	}
	if context+moveHeadroom > oneMillionWindow {
		return moveFit{}, fmt.Errorf("its context is %d tokens, more than even a 1M-token window holds with room for a turn; compact it before moving it", context)
	}
	base := strings.TrimSpace(model)
	if wide {
		base = base[:len(base)-len(oneMillionTag)]
	}
	if base == "" || strings.Contains(strings.ToLower(base), "haiku") {
		return moveFit{}, fmt.Errorf("its context is %d tokens, over the %d-token window it would resume in, and its model (%s) has no 1M-token window to move to; compact it, or set a model that has one, before moving it",
			context, window, modelLabel(model))
	}
	fit.Model = base + oneMillionTag
	fit.EnableOneMillion = oneMillionOff
	fit.Note = fmt.Sprintf("its context is %d tokens, over the %d-token window, so it resumes on %s with the 1M-token window", context, standardWindow, fit.Model)
	if oneMillionOff {
		fit.Note += fmt.Sprintf(" (turned back on for this session only: this machine sets %s)", hooks.OneMillionContextEnv)
	}
	return fit, nil
}

func modelLabel(model string) string {
	if strings.TrimSpace(model) == "" {
		return "the CLI's default"
	}
	return model
}

// claudeWindowSettings reports whether this machine switches Claude Code's
// 1M window off: in the user's settings.json env, which beats the process
// environment, or else in this process's environment, which a launch
// passes on.
func claudeWindowSettings(claudeHome string) bool {
	if value, set := settingsEnv(filepath.Join(claudeHome, "settings.json"), hooks.OneMillionContextEnv); set {
		return truthy(value)
	}
	return truthy(os.Getenv(hooks.OneMillionContextEnv))
}

func settingsEnv(path, key string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var settings struct {
		Env map[string]any `json:"env"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return "", false
	}
	value, set := settings.Env[key]
	if !set {
		return "", false
	}
	return fmt.Sprint(value), true
}

// truthy is how Claude Code reads a boolean environment switch: set and not
// "0" or "false".
func truthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}
