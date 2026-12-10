package config

import (
	"path/filepath"
	"strings"
)

// RunsAntigravity reports whether the tool's command runs Google's
// Antigravity CLI (agy), whatever its block is named. agy has no harness, so
// what it takes on its command line (--effort, a JSON --settings trust
// override) is keyed by the binary it runs.
func (t Tool) RunsAntigravity() bool {
	fields := strings.Fields(t.Command)
	return len(fields) > 0 && filepath.Base(fields[0]) == "agy"
}
