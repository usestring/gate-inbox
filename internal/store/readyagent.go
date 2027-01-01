package store

import "strings"

// ReadyAgentSetting is the Settings switch for keeping one Claude Code and
// one Codex agent started ahead of the next launch (package readyagent).
// Unset, the config's [ready_agent] enabled decides, and that defaults to
// on; a stored "off" wins over both.
const ReadyAgentSetting = "ready_agent"

// ReadyAgentChoice is the stored value of ReadyAgentSetting: "on", "off",
// or "" when the operator never chose.
func (s *Store) ReadyAgentChoice() string {
	value, err := s.Setting(ReadyAgentSetting)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// LaunchSettings lists the board-wide settings, those not kept per session
// or per message, by key. A ready agent records a digest of them: a setting
// the operator changes after it started may change what it would start
// with, so a launch after the change starts its own.
func (s *Store) LaunchSettings() (map[string]string, error) {
	rows, err := s.query(s.read(), `SELECT key, value FROM settings WHERE instr(key, ':') = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}
