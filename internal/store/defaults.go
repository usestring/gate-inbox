package store

// Switch settings the board ships on. An Experimental features switch is
// stored as "on" or "off" once the operator saves Settings, and until then
// it is unset. Unset reads as off for every switch except these, which read
// as on until the operator turns them off. A stored value always wins.
//
// The finish check and smart copy send session text to the classifier, so
// the board holds their first send until it has told the operator, once,
// where that text goes (ui/defaultnotice.go); one the operator turned on
// sends at once.
const (
	// ReviewQueueSetting fetches the pull requests the operator was asked to
	// review onto the Reviews tab, on the ingest key only.
	ReviewQueueSetting = "experimental_review_queue"
	// JevCopySetting copies what the agent left for the operator, on a key.
	JevCopySetting = "experimental_jev_copy"
)

var defaultOnSwitches = map[string]bool{
	FinishCheckSetting:     true,
	JevCopySetting:         true,
	OpenCodeStandbySetting: true,
	ReviewQueueSetting:     true,
}

// SwitchDefault reports whether setting is on when the operator never set it.
func SwitchDefault(setting string) bool { return defaultOnSwitches[setting] }

// SwitchOn reads a switch setting's stored value: "on" is on, any other
// stored value is off, and unset is the switch's default.
func SwitchOn(setting, value string) bool {
	if value == "" {
		return SwitchDefault(setting)
	}
	return value == "on"
}

// switchEnabled is SwitchOn read from the store. A store that cannot be read
// has the switch off.
func (s *Store) switchEnabled(setting string) bool {
	value, err := s.Setting(setting)
	return err == nil && SwitchOn(setting, value)
}
