package store

// AutoPlacementSetting is the Experimental features switch for automatic
// placement of a new session on a less-busy worker: an agent's
// create_session with host auto, the new-session box and the auto quick
// launch, and the New Session card's suggested destination. It ships off:
// with it off those launches start on this machine, and only an explicit
// choice — naming a worker as the host, or stepping the card's destination
// row to one — launches on a worker.
const AutoPlacementSetting = "experimental_auto_placement"

// AutoPlacementEnabled reports whether automatic placement on a worker is on.
func (s *Store) AutoPlacementEnabled() bool {
	value, err := s.Setting(AutoPlacementSetting)
	return err == nil && value == "on"
}

// AutoPlacementOn is AutoPlacementEnabled for the board in configDir, read
// without creating or migrating its state.db. A board whose store is
// missing or unreadable has automatic placement off, as one that never
// turned it on.
func AutoPlacementOn(configDir string) bool {
	return settingIsOn(configDir, AutoPlacementSetting)
}
