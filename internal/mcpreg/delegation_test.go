package mcpreg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/usestring/gate-inbox/internal/agentnudge"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// What every CLI's steering has to say: which tool to use instead of its
// own, what counts as work, the narrow carve-out, and why.
func assertSteers(t *testing.T, cli, steering, builtin string) {
	t.Helper()
	for _, want := range []string{
		"create_session instead of " + builtin,
		"without asking for separate permission to open a session",
		"quick read-only lookup",
		"user's board",
		"its questions are relayed to you",
		"list_sessions",
		"wait_for_session",
	} {
		if !strings.Contains(steering, want) {
			t.Errorf("%s steering is missing %q:\n%s", cli, want, steering)
		}
	}
}

func TestDelegationSteeringNamesEachCLIsOwnSubagentTool(t *testing.T) {
	for style, want := range map[string]string{
		"claude":      "Agent tool",
		"codex":       "spawn_agent",
		"opencode":    "task tool",
		"antigravity": "invoke_subagent",
	} {
		steering := DelegationSteering(style)
		assertSteers(t, style, steering, builtinDelegation[style])
		if !strings.Contains(steering, want) {
			t.Errorf("%s steering never names %q", style, want)
		}
		for i, r := range steering {
			if r > 0x7e || (r < 0x20 && r != '\n') {
				t.Fatalf("%s steering has %q at %d; codex's -c override quotes it with %%q, which is TOML only for ASCII", style, r, i)
			}
		}
	}
}

// A claude launch appends one line pointing at the Gate Inbox plugin's
// delegate-with-gate-inbox skill, which says what every other CLI's steering
// says beyond the delegation rule, and owns its children's dialogs the same
// way.
func TestClaudeSteeringIsThePluginSkill(t *testing.T) {
	dir := t.TempDir()
	command, err := Apply("claude", "/opt/bin/gate-inbox", dir, "claude", map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, hooks.GeneratedName(claudeSteeringFile, []byte(claudeSteeringFor(false))))
	if want := " --append-system-prompt-file " + tmux.ShellQuote(path); !strings.HasSuffix(command, want) {
		t.Fatalf("command = %q, want it to end with %q", command, want)
	}
	if appended, err := os.ReadFile(path); err != nil || !strings.Contains(string(appended), "gate-inbox:delegate-with-gate-inbox") {
		t.Fatalf("appended %q (%v), want the pointer to the skill", appended, err)
	}
	skill, err := os.ReadFile(filepath.Join("..", "claudeplugin", "plugindir", "skills", "delegate-with-gate-inbox", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"create_session instead of " + builtinDelegation["claude"], "quick read-only lookup", "user's board", "its questions are relayed to you", "wait_for_session"} {
		if !strings.Contains(string(skill), want) {
			t.Errorf("the skill is missing %q:\n%s", want, skill)
		}
	}
	// A claude session reads the rule from the server's block; the skill
	// does not say it again.
	if strings.Contains(string(skill), DelegationRule) {
		t.Errorf("the skill repeats the delegation rule the server's block states:\n%s", skill)
	}
	for _, want := range []string{"Your children's dialogs are yours", "answer_session", "Approval are always your user's to answer"} {
		if !strings.Contains(string(skill), want) {
			t.Fatalf("the skill lost the child-dialog rule %q:\n%s", want, skill)
		}
	}
}

// Claude Code keeps only the last --append-system-prompt-file, so ours
// would silently replace the operator's.
func TestApplyClaudeLeavesTheOperatorsAppendedPromptFileAlone(t *testing.T) {
	base := "claude --append-system-prompt-file /home/op/prompt.md"
	command, err := Apply("claude", "/opt/bin/gate-inbox", t.TempDir(), base, map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(command, "--append-system-prompt-file") != 1 || !strings.Contains(command, "/home/op/prompt.md") {
		t.Fatalf("command = %q, want only the operator's prompt file", command)
	}
}

func TestPreviewClaudeWritesNoSteeringFile(t *testing.T) {
	dir := t.TempDir()
	command, err := Preview("claude", "/opt/bin/gate-inbox", dir, "claude", map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, filepath.Join(dir, hooks.GeneratedName(claudeSteeringFile, []byte(claudeSteeringFor(false))))) {
		t.Fatalf("preview command = %q, want the steering path a launch would carry", command)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("a preview wrote %v (err %v)", entries, err)
	}
}

// Codex reads the override as TOML, so the test reads it the same way:
// unquoted from the command line and parsed back, it has to be the steering
// word for word.
func TestApplyCodexCarriesTheSteeringAsDeveloperInstructions(t *testing.T) {
	command, err := Apply("codex", "/opt/bin/gate-inbox", t.TempDir(), "codex", map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.LastIndex(command, " -c ")
	if i < 0 {
		t.Fatalf("command = %q carries no -c override", command)
	}
	quoted := command[i+len(" -c "):]
	override := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(quoted, "'"), "'"), `'\''`, "'")
	if !strings.HasPrefix(override, "developer_instructions=") {
		t.Fatalf("last override = %q, want developer_instructions", override)
	}
	var parsed struct {
		DeveloperInstructions string `toml:"developer_instructions"`
	}
	if _, err := toml.Decode(override, &parsed); err != nil {
		t.Fatalf("override %q is not TOML: %v", override, err)
	}
	if parsed.DeveloperInstructions != launchSteering("codex") {
		t.Fatalf("developer_instructions = %q, want the codex steering", parsed.DeveloperInstructions)
	}
}

// OpenCode v2 loads no instruction file a launch can name, so its naming
// and delegation steering ride the MCP server's own block. No other CLI's
// server carries it: theirs rides the launch, where it outranks that block.
func TestServerSteeringCarriesOpencodeNamingAndDelegation(t *testing.T) {
	steering, ok := ServerSteering("opencode", true)
	if !ok {
		t.Fatal("opencode has no server steering")
	}
	assertSteers(t, "opencode", steering, builtinDelegation["opencode"])
	for _, want := range []string{"# Session naming", "not as your first action", `"rename"`} {
		if !strings.Contains(steering, want) {
			t.Fatalf("server steering is missing %q:\n%s", want, steering)
		}
	}
	for _, style := range []string{"", "claude", "codex", "none"} {
		if text, ok := ServerSteering(style, true); ok || text != "" {
			t.Fatalf("ServerSteering(%q) = %q, %v; want nothing", style, text, ok)
		}
	}
}

// Without ask, the server carries delegation alone: nothing the agent reads
// asks it to spend a turn on a name, while the parent rule still rides.
func TestServerSteeringWithoutAskCarriesDelegationAlone(t *testing.T) {
	steering, ok := ServerSteering("opencode", false)
	if !ok {
		t.Fatal("opencode has no server steering")
	}
	for _, want := range []string{"# Delegating work", parentSteeringHeading} {
		if !strings.Contains(steering, want) {
			t.Fatalf("unasked server steering is missing %q:\n%s", want, steering)
		}
	}
	for _, want := range []string{"# Session naming", "not as your first action"} {
		if strings.Contains(steering, want) {
			t.Fatalf("unasked server steering still asks for a name (%q):\n%s", want, steering)
		}
	}
}

// Every CLI Gate Inbox launches carries the rule that a parent owns its
// children's dialogs, wherever that CLI reads its standing instructions.
func TestEveryCLISteeringCarriesTheChildDialogRule(t *testing.T) {
	for style := range builtinDelegation {
		text := DelegationSteering(style)
		for _, want := range []string{"Your children's dialogs are yours", "word for word", "answer_session",
			"relay: true", "Never tell your user to answer at the child's pane"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s steering lacks %q", style, want)
			}
		}
	}
	if text, _ := ServerSteering("opencode", true); !strings.Contains(text, childDialogSteering) {
		t.Error("OpenCode's server-carried steering lacks the child-dialog rule")
	}
}

func TestCodexSteeringRequiresAnInteractiveApproval(t *testing.T) {
	steering := DelegationSteering("codex")
	for _, want := range []string{"interactive request_user_input", "wait for their selection", "omit multiSelect and preview"} {
		if !strings.Contains(steering, want) {
			t.Errorf("Codex steering lacks %q", want)
		}
	}
}

// An adopted opencode has no gate-inbox tools, so its steering names the CLI
// its shell can run as the session, and no MCP tool it does not have.
func TestAdoptedPluginSteeringNamesOnlyTheCLI(t *testing.T) {
	text := AdoptedPluginSteering("opencode", true)
	for _, want := range []string{`"$GATE_INBOX_BIN" spawn`, `"$GATE_INBOX_BIN" sessions`, "--relay", builtinDelegation["opencode"], "<gi-…> tags", "rename"} {
		if !strings.Contains(text, want) {
			t.Errorf("steering lacks %q", want)
		}
	}
	for _, tool := range []string{"create_session", "send_session", "list_sessions", "answer_session"} {
		if strings.Contains(text, tool) {
			t.Errorf("steering names the MCP tool %s", tool)
		}
	}
}

// The Agent hook lets Claude Code's read-only subagents run in-process, so
// the steering must not list one among the agents create_session replaces.
func TestClaudeSteeringReplacesOnlyTheSubagentsTheHookSteers(t *testing.T) {
	skill, err := os.ReadFile(filepath.Join("..", "claudeplugin", "plugindir", "skills", "delegate-with-gate-inbox", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, subagent := range []string{"Explore", "Plan", "claude-code-guide"} {
		if !agentnudge.ReadOnly(subagent, "", "") {
			t.Fatalf("the hook no longer passes %s; the steering may name it again", subagent)
		}
		for name, text := range map[string]string{"steering": DelegationSteering("claude"), "skill": string(skill)} {
			if strings.Contains(text, subagent) {
				t.Errorf("the claude %s lists %s as replaced by create_session, and the hook lets it run", name, subagent)
			}
		}
	}
}

// A finished child is archived for its parent after a grace period, and
// archive_session ends a session with everything it spawned, so no steering
// tells a parent to archive a child as the routine last step.
func TestNoSteeringTellsAParentToArchiveWhenDone(t *testing.T) {
	texts := map[string]string{
		"adopted codex":    AdoptedCLISteering("codex"),
		"adopted opencode": AdoptedPluginSteering("opencode", true),
	}
	for style := range builtinDelegation {
		texts[style] = DelegationSteering(style)
	}
	for name, text := range texts {
		if strings.Contains(text, "when done") || strings.Contains(text, "when it is done") {
			t.Errorf("%s steering still says to archive when done:\n%s", name, text)
		}
		if !strings.Contains(text, "archives on its own after a grace period") {
			t.Errorf("%s steering does not say a finished child archives on its own", name)
		}
	}
}
