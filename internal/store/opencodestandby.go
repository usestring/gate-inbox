package store

// OpenCodeStandbySetting is the Experimental features switch for keeping
// one warmed OpenCode server ready for the next session launched on the
// default provider, so its TUI opens on an already-loaded server instead
// of waiting out a cold start. It ships on (see defaultOnSwitches); the
// warmer still keeps a server only within a few hours of a launch that
// could use one. With it off, provider sessions start their own private
// server as always.
const OpenCodeStandbySetting = "experimental_opencode_standby"

// OpenCodeStandbyEnabled reports whether a warmed standby OpenCode
// server is kept.
func (s *Store) OpenCodeStandbyEnabled() bool {
	return s.switchEnabled(OpenCodeStandbySetting)
}

// OpenCodeStandbyOn is OpenCodeStandbyEnabled for the board in
// configDir, read without creating or migrating its state.db. A board
// whose store is missing or unreadable has the standby off.
func OpenCodeStandbyOn(configDir string) bool {
	return settingIsOn(configDir, OpenCodeStandbySetting)
}
