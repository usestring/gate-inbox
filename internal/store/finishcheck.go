package store

import (
	"os"
	"path/filepath"
)

// FinishCheckSetting is the Experimental features switch for the finish
// check, which asks a classifier whether a Claude session that stopped did
// what it was asked, and reads the session's last report_status call as
// evidence (search.ReadStatusReport). That check is the only reader of a
// report, so a board with it off is served neither the tool nor the rule
// that asks for it. It ships off.
const FinishCheckSetting = "experimental_jev_finish_check"

// FinishCheckEnabled reports whether the finish check is on.
func (s *Store) FinishCheckEnabled() bool {
	return s.switchEnabled(FinishCheckSetting)
}

// FinishCheckOn is FinishCheckEnabled for the board in configDir, read
// without creating or migrating its state.db. A board whose store is
// missing or unreadable has the check off, as one that never turned it on.
func FinishCheckOn(configDir string) bool {
	return settingIsOn(configDir, FinishCheckSetting)
}

// settingIsOn reports whether setting is on for the board in configDir, read
// without creating or migrating its state.db. A board whose store is missing
// or unreadable has every setting off, as one that never set it; a readable
// one with the setting unset has its default (SwitchOn).
func settingIsOn(configDir, setting string) bool {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	st, err := OpenReadOnly(path)
	if err != nil {
		return false
	}
	defer st.Close()
	value, err := st.Setting(setting)
	return err == nil && SwitchOn(setting, value)
}
