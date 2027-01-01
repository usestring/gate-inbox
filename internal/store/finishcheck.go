package store

import (
	"os"
	"path/filepath"

	"github.com/usestring/gate-inbox/internal/classifier"
)

// FinishCheckSetting is the Experimental features switch for the finish
// check, which asks a classifier whether a Claude session that stopped did
// what it was asked, and reads the session's last report_status call as
// evidence (search.ReadStatusReport). That check is the only reader of a
// report, so a board with it off is served neither the tool nor the rule
// that asks for it. It does nothing until a classifier key is configured.
const FinishCheckSetting = "experimental_jev_finish_check"

// FinishCheckEnabled reports whether the finish check is on.
func (s *Store) FinishCheckEnabled() bool {
	return s.switchEnabled(FinishCheckSetting)
}

// FinishCheckOn reports whether sessions of the board in configDir are served
// report_status and the rule that asks for it, read without creating or
// migrating its state.db. An explicit "on" serves them. Left unset, a switch
// that ships on serves them only once the board's classifier has a key, since
// with none the check never runs and nothing reads a report. A board whose
// store is missing or unreadable has the check off.
func FinishCheckOn(configDir string) bool {
	value, ok := settingValue(configDir, FinishCheckSetting)
	if !ok {
		return false
	}
	if value != "" {
		return value == "on"
	}
	if !SwitchDefault(FinishCheckSetting) {
		return false
	}
	provider, _ := settingValue(configDir, classifier.ProviderSetting)
	return classifierKeyed(classifier.Parse(provider), configDir)
}

// classifierKeyed reports whether provider can be asked: it has an endpoint
// and a key, from the environment or pasted into Settings.
func classifierKeyed(provider classifier.Provider, configDir string) bool {
	return provider.Endpoint() != "" && provider.Key(configDir) != ""
}

// settingIsOn reports whether setting is on for the board in configDir, read
// without creating or migrating its state.db. A board whose store is missing
// or unreadable has every setting off, as one that never set it; a readable
// one with the setting unset has its default (SwitchOn).
func settingIsOn(configDir, setting string) bool {
	value, ok := settingValue(configDir, setting)
	return ok && SwitchOn(setting, value)
}

// settingValue is setting's stored value for the board in configDir, empty
// when unset, read without creating or migrating its state.db. ok is false
// when the store is missing or unreadable.
func settingValue(configDir, setting string) (string, bool) {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return "", false
	}
	st, err := OpenReadOnly(path)
	if err != nil {
		return "", false
	}
	defer st.Close()
	value, err := st.Setting(setting)
	return value, err == nil
}
