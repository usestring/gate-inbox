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
//
// The board's opencode plugin reports the session's own model as opencode
// splits it, Provider and Model, and marks Seen the first one it sees of a
// session, which may be opencode's default rather than anyone's pick.
type ModelPicked struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model"`
	Seen     bool   `json:"seen,omitempty"`
}

// ModelPickedHook records a model a running session moved to on its row, so
// every later launch of it (a restart, a wake, a revive) comes back on it
// (launch.ReviveCommand). A model a later launch could not start on
// (providers.KeepsModel) is dropped, and so is any model while the row waits
// to go back on a provider it fell off (FallbackFrom): that model is the
// fallback's, not the session's. A model only seen that is the default_model
// of a row with no pick of its own is dropped too, so the row keeps following
// the default. An opencode session's switch can take it to another provider
// too (opencodePicked). Every failure writes nothing.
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
	if harness, err := providers.Harness(sess.Tool, tool); err != nil {
		return
	} else if harness == providers.HarnessOpencode {
		opencodePicked(st, cfg, tool, sess, picked)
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

// opencodePicked records the provider and model an opencode session moved to,
// together, as either alone would launch it somewhere it never ran. A model
// of a configured profile puts the row on that profile, off any account. Any
// other is one of opencode's own logins: the row goes on no provider, with
// the model spelt "<login>/<model>", which is how a launch on the own login
// names it and what inheritedLaunch hands a child with provider None.
//
// Leaving a profile this way is the user's choice, not a fallback, so
// FallbackFrom stays empty and no relaunch puts the session back
// (accounts.BackOnProvider).
func opencodePicked(st *store.Store, cfg config.Config, tool config.Tool, sess store.Session, picked ModelPicked) {
	from, id := strings.TrimSpace(picked.Provider), strings.TrimSpace(picked.Model)
	if from == "" || id == "" || picked.Seen && sess.Provider == "" && sess.Model == "" {
		return
	}
	provider, account, model := "", sess.Account, from+"/"+id
	if _, configured := cfg.Providers[from]; configured {
		if _, err := providers.Compatible(cfg, from, sess.Tool, tool); err != nil || !providers.KeepsModel(cfg, sess.Tool, tool, from, model) {
			return
		}
		provider, account = from, ""
	}
	if provider == sess.Provider && model == sess.Model {
		return
	}
	_ = st.SetLaunchTarget(sess.ID, provider, account, model)
}
