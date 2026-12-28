package sessioncmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

// ModelPicked is what the board's Claude Code plugin reports when the session
// itself switches model with /model: Model as it was asked for (an alias
// such as opus[1m] or a full id), "" for the default. Seen marks a model only
// seen on a turn (Codex's rollout) rather than one the session asked for.
type ModelPicked struct {
	Model string `json:"model"`
	Seen  bool   `json:"seen,omitempty"`
}

// ModelPickedHook records a model a running session moved to on its row, so
// every later launch of it (a restart, a wake, a revive) comes back on it
// (launch.ReviveCommand). A model a later launch could not start on
// (providers.KeepsModel) is dropped, and so is any model while the row waits
// to go back on a provider it fell off (FallbackFrom): that model is the
// fallback's, not the session's. A model only seen that is the default_model
// of a row with no pick of its own is dropped too, so the row keeps following
// the default. Every failure writes nothing.
func ModelPickedHook(configDir, sessionID string, payload []byte) {
	var picked ModelPicked
	if sessionID == "" || json.Unmarshal(payload, &picked) != nil {
		return
	}
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return
	}
	st, err := store.Open(path)
	if err != nil {
		return
	}
	defer st.Close()
	sess, err := st.Get(sessionID)
	if err != nil || sess.FallbackFrom != "" {
		return
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return
	}
	tool, ok := cfg.Tools[sess.Tool]
	if !ok {
		return
	}
	model := strings.TrimSpace(picked.Model)
	if model != "" && !providers.KeepsModel(cfg, sess.Tool, tool, sess.Provider, model) {
		return
	}
	if picked.Seen && sess.Model == "" && model == strings.TrimSpace(tool.DefaultModel) {
		return
	}
	if model == sess.Model {
		return
	}
	_ = st.SetModel(sessionID, model)
}
