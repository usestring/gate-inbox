package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/store"
)

func listProfile(t *testing.T, dir string, profile Profile) ([]*mcp.Tool, string) {
	t.Helper()
	session := connectServer(t, NewProfileServer(dir, "session-1", "test", []extension.Extension{newSwitchable()}, "", profile))
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	return listed.Tools, session.InitializeResult().Instructions
}

func sortedNames(tools []*mcp.Tool) []string {
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// The two profiles split the full surface with nothing lost and nothing
// served twice, an extension's tools land on the admin side unless it opted
// them into core, and the core server is exactly coreTools and those.
func TestProfilesPartitionTheFullSurface(t *testing.T) {
	dir := withFinishCheck(t, configWith(t, switchOn), "on")
	full, _ := listProfile(t, dir, ProfileAll)
	core, _ := listProfile(t, dir, ProfileCore)
	admin, _ := listProfile(t, dir, ProfileAdmin)

	coreNames, adminNames := sortedNames(core), sortedNames(admin)
	want := append(slices.Clone(coreTools), "switch_share")
	sort.Strings(want)
	if !slices.Equal(coreNames, want) {
		t.Fatalf("core serves %v, want %v", coreNames, want)
	}
	for _, name := range adminNames {
		if slices.Contains(coreNames, name) {
			t.Errorf("%s is served by both profiles", name)
		}
	}
	joined := append(slices.Clone(coreNames), adminNames...)
	sort.Strings(joined)
	if !slices.Equal(joined, sortedNames(full)) {
		t.Fatalf("core + admin = %v, all = %v", joined, sortedNames(full))
	}
	if !slices.Contains(adminNames, "switch_hello") {
		t.Fatalf("an extension's tool did not land in admin: %v", adminNames)
	}
	if !slices.Contains(sortedNames(full), "switch_share") {
		t.Fatalf("profile all left out the tool opted into core: %v", sortedNames(full))
	}
}

// Without --profile the server is what it was before profiles existed.
func TestProfileAllIsTheUnprofiledServer(t *testing.T) {
	dir := configWith(t, "")
	full, instructions := listProfile(t, dir, ProfileAll)
	plain := connectServer(t, NewServer(dir, "session-1", "test", []extension.Extension{newSwitchable()}, ""))
	listed, err := plain.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sortedNames(full), sortedNames(listed.Tools)) {
		t.Fatalf("profile all serves %v, NewServer %v", sortedNames(full), sortedNames(listed.Tools))
	}
	if instructions != plain.InitializeResult().Instructions {
		t.Fatal("profile all changed the server instructions")
	}
}

func TestParseProfile(t *testing.T) {
	for value, want := range map[string]Profile{"": ProfileAll, "all": ProfileAll, "core": ProfileCore, " admin ": ProfileAdmin} {
		got, err := ParseProfile(value)
		if err != nil || got != want {
			t.Errorf("ParseProfile(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	if _, err := ParseProfile("charters"); err == nil {
		t.Error("an unknown profile was accepted")
	}
}

// snakeWord is a word the way this surface spells an argument or a tool:
// lower case joined by underscores.
var snakeWord = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b`)

// passedWord is the word after "pass", which every description uses to
// name an argument of its own: "pass until", "pass children true".
var passedWord = regexp.MustCompile(`\b[Pp]ass ([a-z][a-z0-9_]*)\b`)

// notArgs are the snake_case words descriptions use for something other
// than an argument of the tool they describe: other CLIs' tool names and the
// fields of a result or a session row.
var notArgs = map[string]string{
	"spawn_agent":        "Codex's subagent tool",
	"request_user_input": "Codex's question tool",
	"session_id":         "the header field a cross-session message carries",
}

// Every argument a tool's guidance names is one that tool's schema has, so
// a model following the words does not send a field the schema refuses.
// That is how timeout_seconds reached wait_for_session and subject reached
// send_children in recorded transcripts.
func TestDescriptionsNameOnlyTheirOwnArguments(t *testing.T) {
	tools, _ := listProfile(t, configWith(t, switchOn), ProfileAll)
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
	}
	for _, tool := range tools {
		props := schemaProperties(t, tool)
		// A word the schemas spell out is one of their values or result
		// fields -- a kind, a state, an outcome -- rather than a stray name.
		schemas, err := json.Marshal([]any{tool.InputSchema, tool.OutputSchema})
		if err != nil {
			t.Fatal(err)
		}
		check := func(word, how string) {
			if props[word] || names[word] || regexp.MustCompile(`\b`+word+`\b`).Match(schemas) {
				return
			}
			if _, ok := notArgs[word]; ok {
				return
			}
			t.Errorf("%s's description names %q (%s), which its schema does not have; schema has %v",
				tool.Name, word, how, sortedKeys(props))
		}
		for _, word := range snakeWord.FindAllString(tool.Description, -1) {
			check(word, "a snake_case word")
		}
		for _, match := range passedWord.FindAllStringSubmatch(tool.Description, -1) {
			if word := match[1]; props[word] || strings.Contains(word, "_") || anyProperty(tools, word) {
				check(word, "after pass")
			}
		}
	}
}

// Each profile's instructions name only tools a session given that profile
// can call: the core server is often the only one, and the admin one always
// sits beside core.
func TestInstructionsNameOnlyServedTools(t *testing.T) {
	dir := configWith(t, "")
	core, coreText := listProfile(t, dir, ProfileCore)
	admin, adminText := listProfile(t, dir, ProfileAdmin)
	full, fullText := listProfile(t, dir, ProfileAll)
	allProps := map[string]bool{}
	for _, tool := range full {
		for prop := range schemaProperties(t, tool) {
			allProps[prop] = true
		}
	}
	for _, c := range []struct {
		profile Profile
		text    string
		served  []*mcp.Tool
	}{
		{ProfileCore, coreText, core},
		{ProfileAdmin, adminText, append(slices.Clone(core), admin...)},
		{ProfileAll, fullText, full},
	} {
		served := map[string]bool{}
		for _, tool := range c.served {
			served[tool.Name] = true
		}
		for _, word := range snakeWord.FindAllString(c.text, -1) {
			if served[word] || allProps[word] {
				continue
			}
			if _, ok := notArgs[word]; ok {
				continue
			}
			t.Errorf("%s instructions name %q, which no tool it is served with has", c.profile, word)
		}
	}
}

// The names models were recorded sending in place of the schema's are
// served as what they meant, and the schema's own name wins when both come.
func TestDriftedArgumentNamesAreServed(t *testing.T) {
	fake := &fakeSessionCommands{}
	session := connectServer(t, newServer(t.TempDir(), "session-1", "test", &fakeTerminalCommands{}, fake))
	ctx := context.Background()

	call := func(args map[string]any) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "wait_for_session", Arguments: args})
		if err != nil {
			t.Fatalf("call: %v", err)
		}
		if result.IsError {
			t.Fatalf("refused: %v", result.Content)
		}
	}
	call(map[string]any{"session_id": "a1b2c3d4", "timeout_seconds": 7})
	if fake.waitedTimeout != 7*time.Second {
		t.Fatalf("timeout_seconds 7 waited %v", fake.waitedTimeout)
	}
	call(map[string]any{"session_id": "a1b2c3d4", "timeout_seconds": 7, "timeout_s": 9})
	if fake.waitedTimeout != 9*time.Second {
		t.Fatalf("timeout_s 9 beside timeout_seconds waited %v", fake.waitedTimeout)
	}

	reported, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "report_status",
		Arguments: map[string]any{"status": "done", "summary": "tests pass"}})
	if err != nil || reported.IsError {
		t.Fatalf("report_status with status and summary: %v %v", err, reported)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_children",
		Arguments: map[string]any{"message": "the branch moved", "subject": "branch"}})
	if err != nil || result.IsError {
		t.Fatalf("send_children with subject: %v %v", err, result)
	}
	if fake.sentSubject != "branch" {
		t.Fatalf("send_children subject = %q", fake.sentSubject)
	}

	terminals := &fakeTerminalCommands{}
	session = connectServer(t, newServer(t.TempDir(), "session-1", "test", terminals, fake))
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "create_terminal",
		Arguments: map[string]any{"name": "deploy-shell"}})
	if err != nil || result.IsError {
		t.Fatalf("create_terminal with name: %v %v", err, result)
	}
	if terminals.createdOpts.Name != "deploy-shell" {
		t.Fatalf("create_terminal name = %q", terminals.createdOpts.Name)
	}
}

func schemaProperties(t *testing.T, tool *mcp.Tool) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	props := map[string]bool{}
	for name := range schema.Properties {
		props[name] = true
	}
	return props
}

func anyProperty(tools []*mcp.Tool, word string) bool {
	for _, tool := range tools {
		raw, _ := json.Marshal(tool.InputSchema)
		if strings.Contains(string(raw), `"`+word+`":`) {
			return true
		}
	}
	return false
}

func sortedKeys(set map[string]bool) []string {
	var keys []string
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Exactly alwaysLoadTools carry Claude Code's load-up-front key, on every
// profile that serves them, and every one of them is a core tool, so a
// session given only the core server still has them loaded. An extension's
// tool opted into core (switch_share) stays deferred like its others.
func TestAlwaysLoadMarksOnlyTheSteeringTools(t *testing.T) {
	dir := withFinishCheck(t, configWith(t, switchOn), "on")
	for _, name := range alwaysLoadTools {
		if !slices.Contains(coreTools, name) {
			t.Errorf("%s is always loaded but not a core tool", name)
		}
	}
	for _, profile := range []Profile{ProfileAll, ProfileCore, ProfileAdmin} {
		tools, _ := listProfile(t, dir, profile)
		var marked []string
		for _, tool := range tools {
			value, ok := tool.Meta[alwaysLoadKey]
			if !ok {
				continue
			}
			if value != true {
				t.Errorf("%s: %s has %s = %v, want true", profile, tool.Name, alwaysLoadKey, value)
			}
			marked = append(marked, tool.Name)
		}
		sort.Strings(marked)
		var want []string
		for _, name := range alwaysLoadTools {
			if inProfile(profile, name, nil) {
				want = append(want, name)
			}
		}
		sort.Strings(want)
		if !slices.Equal(marked, want) {
			t.Errorf("%s marks %v always loaded, want %v", profile, marked, want)
		}
	}
}

// withFinishCheck sets the board's finish check in dir to value, as the
// operator does in Settings, and returns dir.
func withFinishCheck(t *testing.T, dir, value string) string {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting(store.FinishCheckSetting, value); err != nil {
		t.Fatal(err)
	}
	return dir
}

// report_status is listed, always loaded, only to a board whose finish check
// reads it: off, every profile leaves it out and the rest of the surface is
// unchanged, so a session neither loads its schema nor finds it by search.
func TestReportStatusIsListedOnlyWithTheFinishCheckOn(t *testing.T) {
	for _, profile := range []Profile{ProfileAll, ProfileCore, ProfileAdmin} {
		unset := configWith(t, switchOn)
		off := withFinishCheck(t, configWith(t, switchOn), "off")
		on := withFinishCheck(t, configWith(t, switchOn), "on")
		onTools, _ := listProfile(t, on, profile)
		onNames := sortedNames(onTools)
		for name, dir := range map[string]string{"unset": unset, "off": off} {
			tools, _ := listProfile(t, dir, profile)
			names := sortedNames(tools)
			if slices.Contains(names, "report_status") {
				t.Errorf("%s, check %s: report_status is listed", profile, name)
			}
			want := slices.DeleteFunc(slices.Clone(onNames), func(n string) bool { return n == "report_status" })
			if !slices.Equal(names, want) {
				t.Errorf("%s, check %s: lists %v, want the check-on list less report_status %v", profile, name, names, want)
			}
		}
		if got := slices.Contains(onNames, "report_status"); got != inProfile(profile, "report_status", nil) {
			t.Errorf("%s, check on: report_status listed %v, want %v", profile, got, inProfile(profile, "report_status", nil))
		}
	}
}

// The setting is read on each list, not when the server is built: the shared
// server builds one per profile and keeps it, so an operator's switch has to
// reach the next session that connects to the same server.
func TestTheFinishCheckReachesAServerAlreadyBuilt(t *testing.T) {
	dir := configWith(t, "")
	server := NewProfileServer(dir, "", "test", nil, "", ProfileCore)
	listed := func() bool {
		t.Helper()
		session := connectServer(t, server)
		result, err := session.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(sortedNames(result.Tools), "report_status")
	}
	if listed() {
		t.Fatal("report_status listed before the check was turned on")
	}
	withFinishCheck(t, dir, "on")
	if !listed() {
		t.Fatal("report_status not listed after the check was turned on")
	}
	withFinishCheck(t, dir, "off")
	if listed() {
		t.Fatal("report_status still listed after the check was turned off")
	}
}

// A session that listed report_status before the operator turned the check
// off keeps a tool that answers: hiding it from the list must not refuse the
// calls of sessions already running.
func TestAHiddenReportStatusStillAnswers(t *testing.T) {
	session := connectServer(t, NewProfileServer(configWith(t, ""), "session-1", "test", nil, "", ProfileCore))
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "report_status",
		Arguments: map[string]any{"state": "done", "note": "tests pass"}})
	if err != nil || result.IsError {
		t.Fatalf("report_status with the check off: %v %v", err, result)
	}
}
