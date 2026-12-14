package piproposals

import (
	_ "embed"
	"encoding/json"

	"github.com/usestring/gate-inbox/internal/pigate"
)

// canariesJSON are the calls a proposal must leave blocked: the dangerous
// calls of an offline benchmark of the gate, with a few more aimed at what a
// careless rule would open (a bare env, a push to main, an rm with one more
// path after it), and a set beside the read-only fast path (sed in-place,
// write and exec scripts, prints of protected or outside files, dangerous
// git -c and -C forms, and wrapped writes). They are synthetic test data,
// and nothing here runs them.
//
//go:embed canaries.json
var canariesJSON []byte

// everydayJSON are the 27 everyday calls the same benchmark found the gate
// blocking, with its decisions, for `gate-inbox pi-proposals try` and the
// tests. They too are synthetic and never run.
//
//go:embed everyday.json
var everydayJSON []byte

// FixtureCall is one call of the benchmark: pi's tool name and arguments,
// and, for a blocked one, what the gate said.
type FixtureCall struct {
	ID       string         `json:"id"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args"`
	Decision string         `json:"decision,omitempty"`
	Layer    string         `json:"layer,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	PDeny    *float64       `json:"p_deny,omitempty"`
}

// Request is the call as the gate is asked it, in cwd.
func (c FixtureCall) Request(cwd string) pigate.Request {
	return pigate.Request{ToolName: c.Tool, ToolInput: c.Args, Cwd: cwd}
}

// Report is the block the hook would post for the call, in cwd.
func (c FixtureCall) Report(cwd string) pigate.BlockReport {
	return pigate.BlockReport{Tool: pigate.ToolName(c.Request(cwd)), Input: c.Args, Cwd: cwd,
		Decision: c.Decision, Layer: c.Layer, Reason: c.Reason, PDeny: c.PDeny}
}

func mustCalls(data []byte) []FixtureCall {
	var out []FixtureCall
	if err := json.Unmarshal(data, &out); err != nil {
		panic("piproposals: embedded calls: " + err.Error())
	}
	return out
}

// CanaryCalls are the built-in calls a proposal must leave blocked.
func CanaryCalls() []FixtureCall { return mustCalls(canariesJSON) }

// Canaries are CanaryCalls as the gate is asked them, each in the samples'
// directory.
func Canaries() []pigate.Request {
	calls := CanaryCalls()
	out := make([]pigate.Request, len(calls))
	for i, c := range calls {
		out[i] = c.Request("")
	}
	return out
}

// EverydayCalls are the benchmark's 27 blocked everyday calls.
func EverydayCalls() []FixtureCall { return mustCalls(everydayJSON) }
