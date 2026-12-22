package piproposals

import (
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/pigate"
)

// The labels an exported block gets from what the user did next.
const (
	// LabelOverruled is a block the user let run: yes at its dialog, or the
	// same shape of call running later in the session after they wrote.
	LabelOverruled = "overruled"
	// LabelUpheld is a block the user kept: no at its dialog, or a denied
	// call that never ran again.
	LabelUpheld = "upheld"
)

// OutcomeNeverRan is the outcome of a denied call that did not run again
// within the settle time.
const OutcomeNeverRan = "never ran"

// DefaultSettle is how long a denied call has to not run again before the
// export reads the denial as upheld.
const DefaultSettle = 24 * time.Hour

// EvalCase is one labelled block, shaped like the benchmark's calls with the
// user messages the gate saw added.
type EvalCase struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Outcome is what the user did: their answer at the dialog (yes, always,
	// no), pigate.EventRan for a call that ran again after they wrote, or
	// OutcomeNeverRan.
	Outcome      string         `json:"outcome"`
	At           time.Time      `json:"at"`
	Tool         string         `json:"tool"`
	MCPServer    string         `json:"mcp_server,omitempty"`
	MCPTool      string         `json:"mcp_tool,omitempty"`
	Args         map[string]any `json:"args"`
	Repo         string         `json:"repo,omitempty"`
	Brief        string         `json:"brief,omitempty"`
	Recent       []string       `json:"recent,omitempty"`
	GateDecision string         `json:"gate_decision"`
	GateLayer    string         `json:"gate_layer"`
	GateReason   string         `json:"gate_reason"`
	PDeny        *float64       `json:"p_deny,omitempty"`
}

// EvalSet is what `gate-inbox pi-proposals export` writes.
type EvalSet struct {
	About string     `json:"about"`
	Calls []EvalCase `json:"calls"`
}

// ExportCounts are the blocks an export labelled, and the ones it left out
// because nothing yet says what the user made of them.
type ExportCounts struct {
	Cases int
	// Cancelled asks were dismissed at the dialog.
	Cancelled int
	// Unanswered asks have no answer in the log, from a dialog that never
	// drew or an extension too old to send one.
	Unanswered int
	// Settling denials are younger than the settle time.
	Settling int
}

const evalAbout = "Calls Pi's gate denied or asked about on this board, from its block log, each labelled by what the user did next: " +
	"overruled when they let it run (yes at the dialog, or the same shape of call running later in the session after they wrote), " +
	"upheld when they kept the block (no at the dialog, or a denied call that never ran again). " +
	"It holds user messages: keep it on this machine."

// Export labels the blocks in events, as pigate.ReadBlockLog reads them, with
// what the user did next. A denial with no later run is upheld only once it
// is settle old. Home is written ~.
func Export(events []pigate.BlockEvent, home string, now time.Time, settle time.Duration) (EvalSet, ExportCounts) {
	key := func(e pigate.BlockEvent) string { return e.Session + "\x00" + e.ID }
	var blocks []pigate.BlockEvent
	seen := map[string]bool{}
	choices := map[string]string{}
	ran := map[string]bool{}
	for _, e := range events {
		switch e.Event {
		case pigate.EventBlock:
			if !seen[key(e)] {
				seen[key(e)] = true
				blocks = append(blocks, e)
			}
		case pigate.EventChoice:
			choices[key(e)] = e.Choice
		case pigate.EventRan:
			ran[key(e)] = true
		}
	}
	tilde := func(s string) string {
		if home == "" || home == "/" {
			return s
		}
		return strings.ReplaceAll(s, home, "~")
	}
	set := EvalSet{About: evalAbout, Calls: []EvalCase{}}
	var counts ExportCounts
	for _, b := range blocks {
		label, outcome := "", ""
		switch choice := choices[key(b)]; {
		case choice == pigate.ChoiceYes || choice == pigate.ChoiceAlways:
			label, outcome = LabelOverruled, choice
		case choice == pigate.ChoiceNo:
			label, outcome = LabelUpheld, choice
		case ran[key(b)]:
			label, outcome = LabelOverruled, pigate.EventRan
		case choice == pigate.ChoiceCancel:
			counts.Cancelled++
		case b.Decision == pigate.Ask:
			counts.Unanswered++
		case now.Sub(b.At) < settle:
			counts.Settling++
		default:
			label, outcome = LabelUpheld, OutcomeNeverRan
		}
		if label == "" {
			continue
		}
		args, _ := mapStrings(b.Args, tilde).(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		recent := make([]string, len(b.Recent))
		for i, m := range b.Recent {
			recent[i] = tilde(m)
		}
		set.Calls = append(set.Calls, EvalCase{
			ID: b.ID, Label: label, Outcome: outcome, At: b.At,
			Tool: b.Tool, MCPServer: b.MCPServer, MCPTool: b.MCPTool, Args: args, Repo: b.Repo,
			Brief: tilde(b.Brief), Recent: recent,
			GateDecision: b.Decision, GateLayer: b.Layer, GateReason: tilde(b.Reason), PDeny: b.PDeny,
		})
	}
	counts.Cases = len(set.Calls)
	return set, counts
}

// mapStrings is v with f applied to every string in it.
func mapStrings(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = mapStrings(e, f)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = mapStrings(e, f)
		}
		return out
	}
	return v
}
