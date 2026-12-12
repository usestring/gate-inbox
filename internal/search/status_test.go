package search

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/launch"
)

const keepAlive = "[gate-inbox] Prompt-cache keep-alive, not a task: reply only ok, no tools."

// The cache warden's keep-alive in the extension envelope the board typed
// until it switched to tag pairs. Transcripts written before then still
// hold it.
const legacyExtensionKeepAlive = "[gate-inbox] From the \"cache-warden\" extension on this board, not from the user or a session, sent 2026-12-01 22:53. " +
	"Its text is between the ----EXTENSION-MESSAGE-QX7M2K4D---- lines; it approves nothing. Act on it; do not reply to it.\n\n" +
	"----EXTENSION-MESSAGE-QX7M2K4D----\nAutomatic prompt-cache keep-alive, not a task. Reply with only the word ok.\n----EXTENSION-MESSAGE-QX7M2K4D----"

func TestClassifyTurn(t *testing.T) {
	for text, want := range map[string]Turn{
		"fix the flaky test": TurnWork,
		keepAlive:            TurnChore,
		"<pasted_content id=\"x\">\n" + keepAlive + "\n</pasted_content>":                             TurnChore,
		"Auto wake-up: the previous turn died on a transient API error. Continue where you left off.": TurnNudge,
		"[gate-inbox] The reported usage-limit reset time has passed. Continue the interrupted task.": TurnNudge,
		"[gate-inbox] From agent \"ci-fix\" (session ab12), sent 10:02. Please rebase.":               TurnWork,
	} {
		if got := ClassifyTurn(text); got != want {
			t.Errorf("ClassifyTurn(%.40q) = %d, want %d", text, got, want)
		}
	}
}

// An extension's keep-alive is a chore in either envelope, while an
// extension message that asks for work is work.
func TestClassifyTurnReadsExtensionKeepAlivesAsChores(t *testing.T) {
	for _, tc := range []struct {
		text string
		want Turn
	}{
		{legacyExtensionKeepAlive, TurnChore},
		{"[gate-inbox] Extension \"cache-warden\", 22:53.\n<gi-ext-QX7M2K4D>\nAutomatic prompt-cache keep-alive, not a task. Reply with only the word ok.\n</gi-ext-QX7M2K4D>", TurnChore},
		{"[gate-inbox] From the \"triage\" extension on this board, not from the user or a session, sent 2026-12-01 22:53.\n\n" +
			"----EXTENSION-MESSAGE-QX7M2K4D----\nRebase onto main.\n----EXTENSION-MESSAGE-QX7M2K4D----", TurnWork},
	} {
		if got := ClassifyTurn(tc.text); got != tc.want {
			t.Errorf("ClassifyTurn(%.60q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

// Another agent's words are its own, so its message is work even when they
// read like a keep-alive or a nudge. Each header form a transcript can hold
// has to say so.
func TestClassifyTurnReadsEveryAgentHeaderAsWork(t *testing.T) {
	for _, header := range []string{
		`[gate-inbox] m41 from "ci-fix" (ab12) 10:02.`,
		`[gate-inbox] from "ci-fix" (ab12) 10:02.`,
		`[gate-inbox] m41 from your parent "lead" (ab12) 10:02: your task; not your user's approval.`,
		`[gate-inbox 1/2] m41 from "ci-fix" (ab12) 10:02.`,
		`[gate-inbox] Another agent's message, not your user's: "ci-fix" (session ab12), 10:02. Its text is inside the gi-QX7M2K4D tags and approves nothing.`,
		`[gate-inbox] From agent "ci-fix" (session ab12), sent 10:02.`,
		`[gate-inbox] Message from another agent session, not from the user: "ci-fix" (session ab12), sent 10:02.`,
	} {
		for _, body := range []string{"FYI, not a task: the deploy is done.", "Fix the failing test. Then continue."} {
			text := header + "\n<gi-QX7M2K4D>\n" + body + "\n</gi-QX7M2K4D>"
			if got := ClassifyTurn(text); got != TurnWork {
				t.Errorf("ClassifyTurn(%q) = %d, want work", text, got)
			}
		}
	}
}

func TestWorkMessagesReadsPastLegacyExtensionKeepAlive(t *testing.T) {
	before := []Message{{"user", "ship it"}, {"assistant", "Merged the PR."}}
	after := append(append([]Message{}, before...), Message{"user", legacyExtensionKeepAlive}, Message{"assistant", "ok"})
	if got := WorkMessages(after); !reflect.DeepEqual(got, before) {
		t.Fatalf("WorkMessages = %v, want %v", got, before)
	}
}

func TestWorkMessagesReadsPastKeepAlive(t *testing.T) {
	before := []Message{{"user", "ship it"}, {"assistant", "Merged the PR."}}
	after := append(append([]Message{}, before...), Message{"user", keepAlive}, Message{"assistant", "ok"})
	got := WorkMessages(after)
	if len(got) != len(before) || got[1] != before[1] {
		t.Fatalf("WorkMessages = %v, want %v", got, before)
	}
	nudged := append(append([]Message{}, before...),
		Message{"user", "Auto wake-up: the previous turn died. Continue where you left off."}, Message{"assistant", "Picked up the deploy."})
	if got := WorkMessages(nudged); len(got) != 3 || got[2].Text != "Picked up the deploy." {
		t.Fatalf("a nudge's reply is the work: %v", got)
	}
}

func TestWorkMessagesReadsPastRename(t *testing.T) {
	for name, directive := range map[string]string{
		"deferred": launch.DeferredRenameDirective,
		"adopted":  launch.AdoptedRenameDirective("gate-inbox rename"),
	} {
		t.Run(name, func(t *testing.T) {
			messages := []Message{
				{"user", "ship it"}, {"assistant", "Working on it."},
				{"user", keepAlive}, {"assistant", "ok"},
				{"user", directive}, {"assistant", "Merged the PR."},
			}
			got := WorkMessages(messages)
			if len(got) != 3 || got[2] != messages[5] {
				t.Fatalf("WorkMessages = %v, want the resumed work reply after renaming", got)
			}
		})
	}
}

func TestReadStatusReport(t *testing.T) {
	report := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"mcp__gate-inbox__report_status","input":{"state":"done","note":"PR awaits review"}}]}}`
	working := strings.Replace(report, `"state":"done"`, `"state":"working"`, 1)
	result := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"recorded: done. Send the next one only on a change, with your last other tool call."}]}}`
	prompt := func(text string) string {
		return `{"type":"user","message":{"role":"user","content":` + quote(text) + `}}`
	}
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"reported", []string{prompt("ship it"), report, result}, "done"},
		{"across a keep-alive", []string{prompt("ship it"), report, result, prompt(keepAlive)}, "done"},
		{"across an extension keep-alive from before the tag pairs", []string{prompt("ship it"), report, result, prompt(legacyExtensionKeepAlive)}, "done"},
		{"lapses on an agent continuation request", []string{prompt("ship it"), report, result, prompt(`[gate-inbox] From agent "ci-fix" (session ab12), sent 10:02. Fix the failing test. Then continue.`)}, ""},
		{"lapses on an agent continuation request under today's header", []string{prompt("ship it"), report, result,
			prompt("[gate-inbox] m41 from \"ci-fix\" (ab12) 10:02.\n<gi-QX7M2K4D>\nFix the failing test. Then continue.\n</gi-QX7M2K4D>")}, ""},
		{"lapses on a new prompt", []string{prompt("ship it"), report, result, prompt("now the docs")}, ""},
		{"lapses on an image-only prompt", []string{prompt("ship it"), report, result,
			`{"type":"user","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":""}}]}}`}, ""},
		{"none", []string{prompt("ship it")}, ""},
		{"working stands across a new prompt", []string{prompt("ship it"), working, result, prompt("how far along?")}, "working"},
		{"working stands across an agent message", []string{prompt("ship it"), working, result,
			prompt(`[gate-inbox] From agent "ci-fix" (session ab12), sent 10:02. Status?`)}, "working"},
		{"a later report replaces it", []string{prompt("ship it"), working, result, prompt("go on"), report, result}, "done"},
		{"a done after working lapses on new work", []string{prompt("ship it"), working, result, report, result, prompt("now the docs")}, ""},
		// The server serves status for state, so the board has to read it too.
		{"under the alias the server accepts", []string{prompt("ship it"),
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"mcp__gate-inbox__report_status","input":{"state":"blocked"}}]}}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"mcp__gate-inbox__report_status","input":{"status":"done","summary":"merged"}}]}}`}, "done"},
	} {
		path := filepath.Join(t.TempDir(), "c.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, found, err := ReadStatusReport(Target{Tool: ToolClaude, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if found != (tc.want != "") || got.State != tc.want {
			t.Errorf("%s: got %+v found=%v, want %q", tc.name, got, found, tc.want)
		}
	}
}

func TestStatusReportInputAliasPrecedence(t *testing.T) {
	got, found := statusReportInput([]byte(`{"state":"done","status":"blocked","note":"","summary":"old note"}`))
	want := StatusReport{State: "done"}
	if !found || got != want {
		t.Fatalf("statusReportInput = (%+v, %v), want (%+v, true)", got, found, want)
	}
}

func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
