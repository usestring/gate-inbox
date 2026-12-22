package sessioncmd

import (
	"strconv"
	"strings"
	"testing"
)

const claudePane = `● Read 3 files

● The review is done; the blocking item is finding 1.

✻ Churned for 3m 30s · done 12:32 AM

────────────────────────────────────────
❯ half-typed draft
────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle)`

func TestStripClaudeChrome(t *testing.T) {
	got := stripClaudeChrome(claudePane)
	want := "● Read 3 files\n\n● The review is done; the blocking item is finding 1.\n❯ half-typed draft"
	if got != want {
		t.Fatalf("stripped = %q, want %q", got, want)
	}
	// A notice under the box is the session's news, not its frame.
	limited := "● Working on it.\n\n────────\n❯ \n────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n  ⚠ Usage limit reached · limit resets 2am\n  Continuing automatically at 2am · Esc to cancel"
	if got := stripClaudeChrome(limited); got != "● Working on it.\n  ⚠ Usage limit reached · limit resets 2am\n  Continuing automatically at 2am · Esc to cancel" {
		t.Fatalf("stripped = %q; want the usage-limit notice kept", got)
	}
	plain := "no input box here\n───\njust a rule"
	if got := stripClaudeChrome(plain); got != plain {
		t.Fatalf("a pane with no input box changed: %q", got)
	}
}

func TestForModel(t *testing.T) {
	result := "The review is done; the blocking item is finding 1."
	screen := SessionScreen{
		Session: Session{ID: "abc", Name: "review", Tool: "claude", Status: "finished", Directory: "/somewhere/long", Running: true},
		Output:  claudePane,
		Mode:    "pane",
		Cursor:  "c@1",
		Digest:  ReadDigest{Status: "finished", Result: result},
	}
	got := screen.ForModel()
	if got.Session != (SessionRef{ID: "abc", Name: "review", Tool: "claude", Status: "finished"}) {
		t.Fatalf("session = %#v", got.Session)
	}
	if got.Output == nil {
		t.Fatal("pane view omitted output")
	}
	if strings.Contains(*got.Output, result) || !strings.Contains(*got.Output, "● "+resultMarker) {
		t.Fatalf("result was not replaced by the marker: %q", *got.Output)
	}
	if strings.Contains(*got.Output, "bypass permissions") || strings.Contains(*got.Output, "────") || !strings.Contains(*got.Output, "half-typed") {
		t.Fatalf("chrome kept or draft lost: %q", *got.Output)
	}
	if got.Digest.Result != result || got.Cursor != "c@1" || got.Mode != "pane" {
		t.Fatalf("digest, cursor or mode changed: %#v", got)
	}

	// A delta is the transcript, not a pane: no chrome to cut, and other
	// tools' panes are left whole.
	delta := screen
	delta.Mode, delta.Output = "delta", "> go\n\n"+result
	if got := delta.ForModel().Screen().Output; got != "> go\n\n"+resultMarker {
		t.Fatalf("delta output = %q", got)
	}
	codex := screen
	codex.Session.Tool = "codex"
	if got := codex.ForModel().Screen().Output; !strings.Contains(got, "bypass permissions") {
		t.Fatalf("a codex pane lost lines: %q", got)
	}

	short := screen
	short.Digest.Result = "done"
	short.Output = "done"
	if got := short.ForModel().Screen().Output; got != "done" {
		t.Fatalf("a short result was elided: %q", got)
	}
}

func TestElideReflowedResult(t *testing.T) {
	result := "**Done.** The build is green: `ok 1 package, 0 failed`.\n\n" +
		"- The config sets all three limits explicitly.\n- No one should run an unscoped purge on the shared cache until the repair lands.\n\n" +
		"The branch is `fix/cache-warmup`."
	pane := "● Bash(go test)\n  ⎿  ok\n\n" +
		"● Done. The build is green: ok 1\n  package, 0 failed.\n\n" +
		"  - The config sets all three limits\n    explicitly.\n  - No one should run an unscoped purge on\n" +
		"    the shared cache until the repair lands.\n\n  The branch is fix/cache-warmup.\n\n" +
		"────────\n❯ merged, ship it"
	got := elideReflowedResult(pane, result)
	want := "● Bash(go test)\n  ⎿  ok\n\n" + resultMarker + "\n\n────────\n❯ merged, ship it"
	if got != want {
		t.Fatalf("reflowed result not elided:\n%s", got)
	}

	// A pane that only shares a few words with the result keeps every line.
	other := "● Ran the tests: 3 failed in internal/store.\n  The branch is fix/cache-warmup."
	if got := elideReflowedResult(other, result); got != other {
		t.Fatalf("unrelated pane changed: %q", got)
	}

	// A line with words the result lacks breaks the run, so it survives.
	edited := strings.Replace(pane, "    explicitly.", "    explicitly, except the burst one.", 1)
	if got := elideReflowedResult(edited, result); !strings.Contains(got, "except the burst one") {
		t.Fatalf("a line the result does not hold was dropped: %q", got)
	}
}

// A read that names no view keeps the newest ~1k tokens of output on whole
// lines and says which call returns the rest; a short output is untouched.
func TestCappedKeepsTheEndAndNamesTheFullRead(t *testing.T) {
	var lines []string
	for i := range 200 {
		lines = append(lines, strings.Repeat("x", 30)+" line "+strings.Repeat("0", 3-len(itoa(i)))+itoa(i))
	}
	long := strings.Join(lines, "\n")
	pane := ModelScreen{Mode: ReadPaneView, Output: new(long)}.Capped("")
	got := *pane.Output
	if len(got) > defaultOutputCap+100 {
		t.Fatalf("capped output is %d chars, want about %d", len(got), defaultOutputCap)
	}
	if !strings.HasSuffix(got, "line 199") {
		t.Fatalf("capped output lost the newest line:\n%s", got[len(got)-80:])
	}
	first, rest, _ := strings.Cut(got, "\n")
	if !strings.HasPrefix(first, "[") || !strings.Contains(first, `view "pane"`) {
		t.Fatalf("lead line = %q, want the cut count and view pane", first)
	}
	if !strings.HasPrefix(rest, strings.Repeat("x", 30)) {
		t.Fatalf("output was cut mid-line: %q", rest[:40])
	}
	cut := strings.Count(long, "\n") - strings.Count(rest, "\n")
	if !strings.HasPrefix(first, "["+itoa(cut)+" earlier lines cut") {
		t.Fatalf("lead line = %q, want %d lines cut", first, cut)
	}

	delta := ModelScreen{Mode: ReadDeltaView, Output: new(long)}.Capped("abc@12")
	if !strings.Contains(*delta.Output, `view "delta" with since "abc@12"`) {
		t.Fatalf("a capped delta does not say how to read it whole: %q", (*delta.Output)[:120])
	}

	short := ModelScreen{Mode: ReadPaneView, Output: new("done")}.Capped("")
	if *short.Output != "done" {
		t.Fatalf("short output changed to %q", *short.Output)
	}
	if digest := (ModelScreen{Mode: ReadDigestView}).Capped(""); digest.Output != nil {
		t.Fatal("a digest read gained output")
	}
}

func itoa(i int) string { return strconv.Itoa(i) }
