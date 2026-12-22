// Package trackusage is the opt-in that records a session's CLI Proxy usage
// under a named workload. The board sends nothing by default: session names
// stay local or hashed. A launch that declares a workload
// (create_session track_usage_as, the launch command's --track-usage-as)
// sends it to the proxy in the X-Workload header, with the board's session id
// as the run in X-Workload-Run, and the proxy records tokens, cost and model
// per workload under the key that sent them.
//
// The value is declared, never derived: nothing here reads a session's name,
// prompt or skill. A session launched without one carries its launching
// session's, which is the same declaration passed down the tree, and an
// empty one drops it.
//
// Normalize applies the same rule the proxy does, so a bad name fails at
// launch instead of being recorded as invalid. The proxy is the enforcement
// point and prefixes the name with the sending key's owner; nothing a client
// sends can choose that prefix.
package trackusage

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	// Env is the variable a tracked session carries its workload in, so a
	// run it starts (gate-inbox fanout-run, a nested launch) is tracked
	// under the same one.
	Env = "GATE_INBOX_TRACK_USAGE_AS"
	// RunEnv is the variable a tracked session carries its run id in: the
	// board's session id.
	RunEnv = "GATE_INBOX_TRACK_USAGE_RUN"

	// Header is the request header the workload rides to the proxy in.
	Header = "X-Workload"
	// RunHeader is the request header the run id rides in.
	RunHeader = "X-Workload-Run"
)

// Help is the flag's help text, the same on every command that takes it:
// the flag is the one way a session's usage is recorded by name, and it has
// to read as that rather than as a label.
const Help = "Track this run's CLI Proxy usage under <id>. Sends <id> in the X-Workload header; " +
	"tokens, cost and model are recorded per workload and shown on the Usage dashboard under " +
	"your proxy user, as <user>-<id>. Without this flag usage is not tracked by workload " +
	"(session names are only hashed)."

// maxLen is the longest name the proxy takes, the bound in shapePattern.
const maxLen = 32

// shapePattern is the proxy's name rule as a pattern.
const shapePattern = `[a-z0-9][a-z0-9._-]{0,31}`

// Rule is the name rule, as an error message reads it.
const Rule = "1-32 characters of a-z, 0-9, '.', '_' or '-', starting with a letter or digit; " +
	"not starting with gh-, not an email address, and not other, unset or invalid"

var (
	shape = regexp.MustCompile(`^` + shapePattern + `$`)
	// chars is the shape without its length bound, to tell a name that is
	// only too long from one with a character the rule refuses.
	chars = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	uuid  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// reserved are the values the proxy records on its own: no header, a value
// outside the metric allowlist, and a value that broke the rule.
var reserved = map[string]bool{"other": true, "unset": true, "invalid": true}

// Normalize trims and lowercases a workload name and checks it against the
// rule, returning the name as it is sent. "" stays "", which is untracked.
func Normalize(name string) (string, error) {
	return normalize(name, false)
}

// NormalizeRun is Normalize for a run id, which may also be a UUID.
func NormalizeRun(run string) (string, error) {
	return normalize(run, true)
}

func normalize(raw string, run bool) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return "", nil
	}
	if run && uuid.MatchString(value) {
		return value, nil
	}
	what := "workload"
	if run {
		what = "run id"
	}
	// An identity is refused before the shape: an address has characters
	// the shape refuses too, and the reason is the more useful message.
	if strings.Contains(value, "@") || strings.Contains(value, "%40") {
		return "", fmt.Errorf("%s %q looks like an email address; usage is already recorded under your proxy user, so name the job, not a person (%s)", what, raw, Rule)
	}
	if strings.HasPrefix(value, "gh-") {
		return "", fmt.Errorf("%s %q starts with gh-, which names a proxy user; the proxy adds yours itself (%s)", what, raw, Rule)
	}
	if reserved[value] {
		return "", fmt.Errorf("%s %q is reserved: the proxy records it on its own (%s)", what, raw, Rule)
	}
	// A name the rule refuses only for its length says so, with the count.
	if len(value) > maxLen && chars.MatchString(value) {
		noun := "workload name"
		if run {
			noun = "run id"
		}
		return "", fmt.Errorf("%s %q is %d chars; CLI Proxy %ss are at most %d (%s)", noun, value, len(value), noun, maxLen, shapePattern)
	}
	if !shape.MatchString(value) {
		return "", fmt.Errorf("%s %q does not fit the rule: %s", what, raw, Rule)
	}
	return value, nil
}

// LaunchLine is the line a launch prints when a workload is set, so nobody
// is tracked without seeing it.
func LaunchLine(name string) string {
	return fmt.Sprintf("usage tracked as workload %q (shown as <your proxy user>-%s)", name, name)
}

// RowLabel is the label a tracked session's board row wears.
func RowLabel(name string) string {
	if name == "" {
		return ""
	}
	return "tracked: " + name
}
