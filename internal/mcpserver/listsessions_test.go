package mcpserver

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// fiftySessions is a busy coordinator's board: long names, worktree paths,
// a model, an account, a group and a spawner on every row.
func fiftySessions() []sessioncmd.Session {
	states := []string{"working", "waiting", "delegating", "background", "finished", "idle", "errored", "hibernating", "dead"}
	rows := make([]sessioncmd.Session, 0, 50)
	for i := range 50 {
		status := states[i%len(states)]
		rows = append(rows, sessioncmd.Session{
			ID:        fmt.Sprintf("%08x", 0x5e551000+i),
			Name:      fmt.Sprintf("refund-retry-%02d-ledger-final-claude", i),
			Tool:      "claude",
			Model:     "opus",
			Account:   "account-1",
			Group:     "payments-review",
			Directory: fmt.Sprintf("/srv/agent-work/repos/worktrees/refund-retry%02d-ledger-20250101-1200", i),
			Status:    status,
			Running:   status != "dead" && status != "hibernating",
			Self:      i == 0,
			ParentID:  "0a1b2c3d",
			SpawnedBy: "4e5f6a7b",
		})
	}
	return rows
}

func structuredJSON(t *testing.T, structured any) []byte {
	t.Helper()
	raw, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sameJSON(t *testing.T, got []byte, want any) bool {
	t.Helper()
	wantRaw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wantRaw, &b); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(a, b)
}

// The default reply is bounded for a 50-row board in both renderings,
// because Claude Code reads the structured one and other clients the text,
// and it still names every row's id, name, status and directory.
func TestListSessionsCompactByDefaultStaysSmall(t *testing.T) {
	rows := fiftySessions()
	fake := &fakeSessionCommands{listed: rows}
	session := connectServer(t, newServer(t.TempDir(), "5e551000", "test", &fakeTerminalCommands{}, fake))

	compact := callTool(t, session, "list_sessions", map[string]any{})
	if compact.IsError {
		t.Fatalf("list_sessions = %+v", compact)
	}
	text, _ := callText(t, session, "list_sessions", map[string]any{})
	structured := structuredJSON(t, compact.StructuredContent)
	verbose := structuredJSON(t, callTool(t, session, "list_sessions", map[string]any{"verbose": true}).StructuredContent)

	t.Logf("50 sessions: compact %d bytes structured, %d text; verbose %d bytes structured", len(structured), len(text), len(verbose))
	const bound = 6 << 10
	if len(structured) > bound || len(text) > bound {
		t.Fatalf("compact reply for 50 sessions is %d bytes structured and %d text, want at most %d each", len(structured), len(text), bound)
	}
	if len(structured)*3 > len(verbose) {
		t.Fatalf("compact structured %d bytes is not under a third of the full %d", len(structured), len(verbose))
	}

	var payload struct {
		Lines    []string `json:"lines"`
		Sessions []any    `json:"sessions"`
		Matched  int      `json:"matched"`
		Returned int      `json:"returned"`
	}
	if err := json.Unmarshal(structured, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Sessions != nil || len(payload.Lines) != 50 || payload.Matched != 50 || payload.Returned != 50 {
		t.Fatalf("compact payload = %d lines, %d sessions, matched %d, returned %d", len(payload.Lines), len(payload.Sessions), payload.Matched, payload.Returned)
	}
	for i, row := range rows {
		line := payload.Lines[i]
		for _, want := range []string{row.ID, row.Name, row.Status, fmt.Sprintf("refund-retry%02d-ledger-20250101-1200", i)} {
			if !strings.Contains(line, want) || !strings.Contains(text, want) {
				t.Fatalf("row %d lacks %q: line %q", i, want, line)
			}
		}
		if strings.Contains(line, "/srv/agent-work") || strings.Contains(line, "account-1") {
			t.Fatalf("compact row %d carries full detail: %q", i, line)
		}
	}
	if !strings.HasSuffix(payload.Lines[0], "; this session") {
		t.Fatalf("the caller's row is not marked: %q", payload.Lines[0])
	}
}

// verbose true is the reply list_sessions gave before the compact form: the
// same structured rows and the same text, byte for byte.
func TestListSessionsVerboseIsTheFullReply(t *testing.T) {
	rows := fiftySessions()
	fake := &fakeSessionCommands{listed: rows}
	session := connectServer(t, newServer(t.TempDir(), "5e551000", "test", &fakeTerminalCommands{}, fake))
	want := sessioncmd.SessionList{Sessions: rows, Matched: 50, Returned: 50}

	verbose := callTool(t, session, "list_sessions", map[string]any{"verbose": true})
	if !sameJSON(t, structuredJSON(t, verbose.StructuredContent), want) {
		t.Fatalf("verbose structured = %s", structuredJSON(t, verbose.StructuredContent))
	}
	if text, _ := callText(t, session, "list_sessions", map[string]any{"verbose": true}); text != sessioncmd.FormatSessionList(want) {
		t.Fatalf("verbose text = %q", text)
	}
	// include_text false asks for the rows in the structured result, so it
	// keeps answering with the full ones, whether or not verbose is passed.
	for _, args := range []map[string]any{{"include_text": false}, {"include_text": false, "verbose": true}} {
		result := callTool(t, session, "list_sessions", args)
		if !sameJSON(t, structuredJSON(t, result.StructuredContent), want) {
			t.Fatalf("%v structured = %s", args, structuredJSON(t, result.StructuredContent))
		}
	}

	// One row spelled out, so the full shape is pinned to its field names
	// and not only to whatever SessionList marshals to today.
	fake.listed = []sessioncmd.Session{{ID: "a1b2c3d4", Name: "payments-retry", Tool: "claude", Directory: "/work", Status: "working", Running: true, Self: true}}
	one := structuredJSON(t, callTool(t, session, "list_sessions", map[string]any{"verbose": true}).StructuredContent)
	const literal = `{"matched":1,"returned":1,"sessions":[{"directory":"/work","id":"a1b2c3d4","name":"payments-retry","running":true,"self":true,"status":"working","tool":"claude"}],"truncated":false}`
	if string(one) != literal {
		t.Fatalf("verbose one-row structured = %s, want %s", one, literal)
	}
}

// The compact line keeps the flags that change what a caller can do with a
// row, and the truncation note, so a short reply is never a silent one.
func TestCompactSessionLinesKeepTheFlagsThatMatter(t *testing.T) {
	list := sessioncmd.SessionList{
		Sessions: []sessioncmd.Session{
			{ID: "a1", Name: "live", Directory: "/w/tree-a", Status: "working", Running: true},
			{ID: "b2", Name: "gone", Directory: "/w/tree-b", Status: "finished"},
			{ID: "c3", Name: "dead", Directory: "/w/tree-c", Status: "dead"},
			{ID: "d4", Name: "filed", Directory: "/w/tree-d", Status: "idle", Archived: true},
			{ID: "e5", Name: strings.Repeat("n", 90), Status: "idle", Running: true},
		},
		Matched: 9, Returned: 5, Truncated: true,
	}
	got := sessioncmd.FormatCompactSessionList(list)
	want := strings.Join([]string{
		"- a1 live: working in tree-a",
		"- b2 gone: finished in tree-b; not running",
		"- c3 dead: dead in tree-c",
		"- d4 filed: idle in tree-d; not running; archived",
		"- e5 " + strings.Repeat("n", 59) + "…: idle",
		"(5 of 9 matching sessions; narrow parent or status, or raise limit)",
	}, "\n")
	if got != want {
		t.Fatalf("compact list =\n%s\nwant\n%s", got, want)
	}
	if empty := sessioncmd.FormatCompactSessionList(sessioncmd.SessionList{}); empty != "no agent sessions matched" {
		t.Fatalf("empty compact list = %q", empty)
	}
}

func TestListSessionsAcceptsExactFiltersAndReturnsCursorInBothViews(t *testing.T) {
	fake := &fakeSessionCommands{listed: fiftySessions()[:1], listCursor: "next-page"}
	session := connectServer(t, newServer(t.TempDir(), "5e551000", "test", &fakeTerminalCommands{}, fake))
	for _, verbose := range []bool{false, true} {
		reply := callTool(t, session, "list_sessions", map[string]any{
			"id": "5e551000", "name": "worker", "directory": "/work/tree",
			"after": "first-page", "verbose": verbose,
		})
		if reply.IsError {
			t.Fatalf("verbose=%t: %+v", verbose, reply)
		}
		var result struct {
			Cursor string `json:"cursor"`
		}
		if err := json.Unmarshal(structuredJSON(t, reply.StructuredContent), &result); err != nil {
			t.Fatal(err)
		}
		if result.Cursor != "next-page" {
			t.Fatalf("verbose=%t: cursor = %q", verbose, result.Cursor)
		}
		if opts := fake.listOpts; opts.ID != "5e551000" || opts.Name != "worker" ||
			opts.Directory != "/work/tree" || opts.After != "first-page" {
			t.Fatalf("filters = %+v", opts)
		}
	}
}
