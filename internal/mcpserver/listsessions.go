package mcpserver

import (
	"encoding/json"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// listSessionsResult is list_sessions' structured payload, in one of two
// shapes. The full shape is sessioncmd.SessionList as it always was. The
// compact shape replaces the rows with one short line each and keeps the
// counts.
//
// The structured payload is the half that costs. Claude Code hands the
// model the structuredContent of a result that has one, not the text
// beside it, so a compact text with full structured rows saves a Claude
// session nothing. In one long-running coordinator session, 21 calls
// returned 235k characters of rows, up to 33k in one call, mostly to find
// an id or see which children had finished. The output schema stays,
// because a client is entitled to validate against it, and it admits both
// shapes.
type listSessionsResult struct {
	full    sessioncmd.SessionList
	compact bool
}

// compactSessionList is the compact shape on the wire.
type compactSessionList struct {
	Lines     []string `json:"lines"`
	Matched   int      `json:"matched"`
	Returned  int      `json:"returned"`
	Truncated bool     `json:"truncated"`
	Cursor    string   `json:"cursor,omitempty"`
}

func (r listSessionsResult) MarshalJSON() ([]byte, error) {
	if !r.compact {
		return json.Marshal(r.full)
	}
	return json.Marshal(compactSessionList{
		Lines:     sessioncmd.CompactSessionLines(r.full),
		Matched:   r.full.Matched,
		Returned:  r.full.Returned,
		Truncated: r.full.Truncated,
		Cursor:    r.full.Cursor,
	})
}

// listSessionsOutputSchema is SessionList's schema as it was inferred
// before the compact shape existed, with sessions no longer required and
// lines added, so a payload of either shape validates and the full rows are
// described exactly as before.
func listSessionsOutputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[sessioncmd.SessionList](nil)
	if err != nil {
		// The type is fixed at compile time, so this is a programming
		// error that every test of the server would hit first.
		panic("list_sessions output schema: " + err.Error())
	}
	schema.Required = slices.DeleteFunc(schema.Required, func(name string) bool { return name == "sessions" })
	schema.Properties["lines"] = &jsonschema.Schema{
		Type:        "array",
		Items:       &jsonschema.Schema{Type: "string"},
		Description: "the compact rows, one line per session: id, name, status and the directory's last element; absent when verbose or include_text false asked for the full rows in sessions",
	}
	return schema
}
