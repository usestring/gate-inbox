package pigate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// proposalsDir is a board config dir with the proposals trial on.
func proposalsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[pi_gate_proposals]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// repoDir is a directory inside a repository named name.
func repoDir(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	sub := filepath.Join(root, "src", "lib")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	return sub
}

func events(t *testing.T, configDir string, kind string) []BlockEvent {
	t.Helper()
	all, err := ReadBlockLog(configDir)
	if err != nil {
		t.Fatal(err)
	}
	var out []BlockEvent
	for _, e := range all {
		if e.Event == kind {
			out = append(out, e)
		}
	}
	return out
}

func hookEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv(envname.PiGate, "")
	t.Setenv(envname.SkipPermissions, "")
}

func TestHookLogsABlockOnlyWithTheTrialOn(t *testing.T) {
	hookEnv(t)
	cwd := repoDir(t, "widget")
	in := `{"tool_name":"bash","tool_input":{"command":"git push origin feature/x"},"cwd":"` + cwd + `",` +
		`"tool_use_id":"call_1","brief":"tidy the readme","recent":["tidy the readme","now push it"],"user_turns":2}`

	off := t.TempDir()
	Hook(strings.NewReader(in), off, "s1", filepath.Join(off, "s1.status"), nowForTest)
	if _, err := os.Stat(filepath.Join(off, BlockLogName)); !os.IsNotExist(err) {
		t.Fatalf("the block log was written with the trial off: %v", err)
	}

	on := proposalsDir(t)
	status := filepath.Join(on, "s1.status")
	var d Decision
	if err := json.Unmarshal([]byte(Hook(strings.NewReader(in), on, "s1", status, nowForTest)), &d); err != nil || d.Decision != Ask {
		t.Fatalf("decision = %+v, %v", d, err)
	}
	blocks := events(t, on, EventBlock)
	if len(blocks) != 1 {
		t.Fatalf("blocks = %+v", blocks)
	}
	b := blocks[0]
	if b.ID != "call_1" || b.Session != "s1" || b.Tool != "bash" || b.Repo != "widget" || b.Decision != Ask ||
		b.Layer == "" || b.Brief != "tidy the readme" || len(b.Recent) != 2 || b.Args["command"] != "git push origin feature/x" {
		t.Fatalf("block = %+v", b)
	}
	if strings.Contains(string(mustRead(t, filepath.Join(on, BlockLogName))), cwd) {
		t.Fatal("the log holds the call's path, not just its repository's name")
	}
	for _, path := range []string{filepath.Join(on, BlockLogName), status + hooks.PiOpenBlocksSuffix} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v, %v", path, info, err)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func turnCall(id, command string, turns int, recent ...string) Request {
	r := bashReq("/work", command)
	r.ToolUseID, r.UserTurns, r.Recent = id, turns, recent
	return r
}

func TestADeniedCallThatRunsAfterTheUserWritesIsOverruled(t *testing.T) {
	dir := t.TempDir()
	status := filepath.Join(dir, "s1.status")
	deny := Decision{Decision: Deny, Layer: "rule", Reason: "denied by a rule"}
	allow := Decision{Decision: Allow}
	log := func(r Request, d Decision) { logDecision(dir, "s1", status, r, d, "/home/u", nowForTest) }

	log(turnCall("d1", "make deploy", 1, "ship it"), deny)
	log(turnCall("d2", "make clean", 1, "ship it"), deny)
	log(turnCall("", "make deploy", 1, "ship it"), allow)
	if ran := events(t, dir, EventRan); len(ran) != 0 {
		t.Fatalf("a run before the user wrote again overruled: %+v", ran)
	}
	log(turnCall("", "make deploy", 2, "ship it", "yes, deploy"), allow)
	log(turnCall("", "make deploy", 3, "ship it", "yes, deploy", "again"), allow)
	ran := events(t, dir, EventRan)
	if len(ran) != 1 || ran[0].ID != "d1" || ran[0].Session != "s1" {
		t.Fatalf("ran = %+v, want d1 once", ran)
	}
	if open := readOpenBlocks(status); len(open) != 1 || open[0].ID != "d2" {
		t.Fatalf("open = %+v, want d2 only", open)
	}
}

// An extension that sends no count is read by its latest message.
func TestOverruleFallsBackToTheLatestMessage(t *testing.T) {
	dir := t.TempDir()
	status := filepath.Join(dir, "s1.status")
	log := func(r Request, d Decision) { logDecision(dir, "s1", status, r, d, "/home/u", nowForTest) }
	log(turnCall("d1", "make deploy", 0, "ship it"), Decision{Decision: Deny, Layer: "rule"})
	log(turnCall("", "make deploy", 0, "ship it"), Decision{Decision: Allow})
	if ran := events(t, dir, EventRan); len(ran) != 0 {
		t.Fatalf("ran = %+v", ran)
	}
	log(turnCall("", "make deploy", 0, "ship it", "go ahead"), Decision{Decision: Allow})
	if ran := events(t, dir, EventRan); len(ran) != 1 || ran[0].ID != "d1" {
		t.Fatalf("ran = %+v", ran)
	}
}

func TestAYesAtTheDialogOverrulesEarlierBlocksOfItsShape(t *testing.T) {
	dir := proposalsDir(t)
	status := filepath.Join(dir, "s1.status")
	log := func(r Request, d Decision) { logDecision(dir, "s1", status, r, d, "/home/u", nowForTest) }
	log(turnCall("d1", "make deploy", 1, "ship it"), Decision{Decision: Deny, Layer: "rule"})
	log(turnCall("a1", "make deploy", 2, "ship it", "try again"), Decision{Decision: Ask, Layer: "default"})
	log(turnCall("a2", "make clean", 2, "ship it", "try again"), Decision{Decision: Ask, Layer: "default"})

	PermissionResolved(strings.NewReader(`{"tool_use_id":"a1","choice":"maybe"}`), dir, "s1", status, nowForTest)
	PermissionResolved(strings.NewReader(`{"tool_use_id":"a2","choice":"no"}`), dir, "s1", status, nowForTest)
	PermissionResolved(strings.NewReader(`{"tool_use_id":"a1","choice":"yes"}`), dir, "s1", status, nowForTest)

	choices := events(t, dir, EventChoice)
	if len(choices) != 2 || choices[0].ID != "a2" || choices[0].Choice != ChoiceNo || choices[1].ID != "a1" || choices[1].Choice != ChoiceYes {
		t.Fatalf("choices = %+v", choices)
	}
	if ran := events(t, dir, EventRan); len(ran) != 1 || ran[0].ID != "d1" {
		t.Fatalf("ran = %+v, want d1", ran)
	}
	if open := readOpenBlocks(status); len(open) != 0 {
		t.Fatalf("open = %+v", open)
	}
}

func TestAChoiceIsNotLoggedWithTheTrialOff(t *testing.T) {
	dir := t.TempDir()
	PermissionResolved(strings.NewReader(`{"tool_use_id":"a1","choice":"yes"}`), dir, "s1", filepath.Join(dir, "s1.status"), nowForTest)
	if _, err := os.Stat(filepath.Join(dir, BlockLogName)); !os.IsNotExist(err) {
		t.Fatalf("logged with the trial off: %v", err)
	}
}

func TestTheBlockLogRotates(t *testing.T) {
	defer func(prev int64) { blockLogMax = prev }(blockLogMax)
	blockLogMax = 1 << 10
	dir := t.TempDir()
	paths := BlockLogPaths(dir)
	old := `{"event":"block","id":"old","at":"2026-11-10T12:00:00Z"}` + "\n"
	if err := os.WriteFile(paths[1], []byte(old+"not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendBlockLog(dir, BlockEvent{Event: EventBlock, ID: "mid", At: nowForTest})
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("rotated under the cap: %v", err)
	}
	full, err := os.Stat(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	blockLogMax = full.Size() + 1
	appendBlockLog(dir, BlockEvent{Event: EventBlock, ID: "new", At: nowForTest})
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatalf("did not rotate at the cap: %v", err)
	}
	if info, err := os.Stat(paths[1]); err != nil || info.Size() >= blockLogMax || info.Mode().Perm() != 0o600 {
		t.Fatalf("current log = %v, %v", info, err)
	}
	all, err := ReadBlockLog(dir)
	if err != nil || len(all) != 3 || all[0].ID != "old" || all[1].ID != "mid" || all[2].ID != "new" {
		t.Fatalf("read = %+v, %v", all, err)
	}
}

func TestBlockedArgumentsAreClippedAndRedacted(t *testing.T) {
	token := "ghp_" + strings.Repeat("A", 36)
	budget := clipArgs
	got := clipped(map[string]any{
		"command": "curl -H 'Authorization: Bearer " + token + "' https://api.example.com",
		"body":    strings.Repeat("b", 3*clipString),
		"list":    []any{strings.Repeat("c", 3*clipString), 7},
	}, &budget).(map[string]any)
	if s := got["command"].(string); strings.Contains(s, token) || !strings.Contains(s, "<redacted>") {
		t.Fatalf("command = %q", s)
	}
	if s := got["body"].(string); len(s) > clipString || !strings.HasSuffix(s, "…") {
		t.Fatalf("body is %d bytes", len(s))
	}
	if list := got["list"].([]any); len(list[0].(string)) > clipString || list[1] != 7 {
		t.Fatalf("list = %v", list)
	}

	budget = clipString + 10
	got = clipped(map[string]any{"a": strings.Repeat("a", clipString), "b": strings.Repeat("b", clipString)}, &budget).(map[string]any)
	if len(got["a"].(string)) != clipString || len(got["b"].(string)) > 10 {
		t.Fatalf("over the budget: a %d, b %d bytes", len(got["a"].(string)), len(got["b"].(string)))
	}

	if s := clip(strings.Repeat("é", 10), 8); len(s) > 8 || !utf8.ValidString(s) {
		t.Fatalf("clip cut a rune: %q", s)
	}
}

func TestRepoNameIsTheRepositoryOnly(t *testing.T) {
	if got := repoName(repoDir(t, "widget")); got != "widget" {
		t.Fatalf("repoName = %q", got)
	}
	// A linked worktree's .git is a file.
	linked := filepath.Join(t.TempDir(), "gadget")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := repoName(linked); got != "gadget" {
		t.Fatalf("worktree repoName = %q", got)
	}
	if got := repoName("relative/path"); got != "" {
		t.Fatalf("relative repoName = %q", got)
	}
}
