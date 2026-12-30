// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func TestDefaultTextParses(t *testing.T) {
	var cfg Config
	if err := decodeInto("built-in", []byte(DefaultText()), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	cfg.applyDefaults()

	if cfg.PollInterval.Duration != 2*time.Second {
		t.Fatalf("poll interval = %v want 2s", cfg.PollInterval.Duration)
	}
	if _, ok := cfg.Tools["claude"]; !ok {
		t.Fatal("expected claude tool in default config")
	}
	if _, ok := cfg.Tools["opencode"]; !ok {
		t.Fatal("expected opencode tool in default config")
	}
	if _, ok := cfg.Tools["codex"]; !ok {
		t.Fatal("expected codex tool in default config")
	}
	if cfg.Tools["codex"].Command != "codex" {
		t.Fatalf("codex command = %q", cfg.Tools["codex"].Command)
	}
	if got := cfg.Tools["codex"].ReviveCommand; got != "codex resume --last" {
		t.Fatalf("codex revive_command = %q want \"codex resume --last\"", got)
	}
	if got := cfg.Tools["codex"].PromptFlag; got != "" {
		t.Fatalf("codex prompt_flag = %q want empty (positional prompt)", got)
	}
	if cfg.Tools["claude"].Command != "claude" {
		t.Fatalf("claude command = %q", cfg.Tools["claude"].Command)
	}
	if got := cfg.Tools["opencode"].PromptMode; got != "send" {
		t.Fatalf("opencode prompt_mode = %q want send: v2's --prompt fills the composer without submitting", got)
	}
	if got := cfg.Tools["claude"].PromptFlag; got != "" {
		t.Fatalf("claude prompt_flag = %q want empty (positional prompt)", got)
	}
	if got := cfg.Tools["claude"].ForkCommand; got != "claude --resume {id} --fork-session --session-id {new_id} --name {name}" {
		t.Fatalf("claude fork_command = %q", got)
	}
	if got := cfg.Tools["claude"].ForkDialogOption; got != "Resume full session as-is" {
		t.Fatalf("claude fork_dialog_option = %q", got)
	}
	if got := cfg.Tools["claude"].ForkDialogKeys; len(got) != 2 || got[0] != "Down" || got[1] != "Enter" {
		t.Fatalf("claude fork_dialog_keys = %v", got)
	}
	if got := cfg.Tools["codex"].ForkCommand; got != "codex fork {id}" {
		t.Fatalf("codex fork_command = %q want \"codex fork {id}\"", got)
	}
	if got := cfg.Tools["opencode"].ForkCommand; got != "" {
		t.Fatalf("opencode fork_command = %q want none: opencode forks through its API", got)
	}
	if got := cfg.Tools["opencode"].RenameCommand; got != "/rename" {
		t.Fatalf("opencode rename_command = %q want /rename (registered per session through OPENCODE_CONFIG)", got)
	}
	if !cfg.Tools["opencode"].SkipRenameDirective {
		t.Fatal("opencode must skip the launch rename directive: its sessions are named from session.title, /rename and silent instructions")
	}
	if cfg.Tools["claude"].SkipRenameDirective {
		t.Fatal("claude keeps the launch rename directive")
	}
	names := cfg.ToolNames()
	sort.Strings(names)
	if want := []string{"antigravity", "claude", "codex", "opencode", "terminal"}; !slices.Equal(names, want) {
		t.Fatalf("default tools = %v want %v", names, want)
	}
	agy := cfg.Tools["antigravity"]
	if agy.Command != "agy" || agy.PromptFlag != "-i" || agy.ReviveCommand != "agy --continue" {
		t.Fatalf("antigravity = command %q prompt_flag %q revive %q", agy.Command, agy.PromptFlag, agy.ReviveCommand)
	}
}

func TestAutomaticAgentMessageConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		toml string
		want [4]bool
	}{
		{"default", "", [4]bool{true, true, true, true}},
		{"individual", "child_rests = false\ndelivery_failures = false\n", [4]bool{true, false, true, false}},
		{"master", "automatic_agent_messages = false\nchild_dialogs = true\n", [4]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[delivery]\n"+tc.toml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			delivery := cfg.Delivery
			got := [4]bool{
				delivery.RelaysChildDialogs(), delivery.RelaysChildRests(),
				delivery.ReportsTaskCompletions(), delivery.ReportsDeliveryFailures(),
			}
			if got != tc.want {
				t.Errorf("enabled delivery options = %v, want %v", got, tc.want)
			}
		})
	}
}

// A first load reads the defaults from the build and writes nothing: a
// copy of them on disk would pin the operator to this release's values.
func TestLoadDirWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if _, ok := cfg.Tools["terminal"]; !ok {
		t.Fatal("default terminal tool is missing")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a first load wrote %v", entries)
	}
}

func TestLoadDirUpgradesLegacyCodexWorkingRule(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	legacy := `
[tools.codex]
command = "codex"
rules = [
  { state = "working", pattern = "(?m)esc to interrupt\\b" },
]
`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rule := firstRule(cfg.Tools["codex"].Rules, "working")
	if rule.Pattern == `(?m)esc to interrupt\b` {
		t.Fatal("legacy Codex working rule was not upgraded")
	}
	if !strings.Contains(rule.Pattern, `\z`) {
		t.Fatalf("upgraded Codex working rule is not scoped to the activity-region tail: %q", rule.Pattern)
	}
}

func TestLoadDirUpgradesLegacyCodexErroredRule(t *testing.T) {
	defaults, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	current := firstRule(defaults.Tools["codex"].Rules, "errored").Pattern
	for _, tt := range []struct {
		name    string
		pattern string
		custom  bool
	}{
		{"error only", `(?im)^\s*■.*\berror\b`, false},
		{"previous reconnect default", `(?im)^\s*■(?:.*\berror\b| (?:Automatic reconnect could not restore this session|app-server session could not be restored)\b)`, false},
		{"custom", `(?im)^\s*■.*fatal`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			legacy := "[tools.codex]\ncommand = \"codex\"\nrules = [{ state = \"errored\", pattern = '" + tt.pattern + "' }]\n"
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			rule := firstRule(cfg.Tools["codex"].Rules, "errored")
			want := current
			if tt.custom {
				want = tt.pattern
			}
			if rule.Pattern != want {
				t.Fatalf("Codex errored pattern = %q, want %q", rule.Pattern, want)
			}
			if tt.custom {
				return
			}
			for _, banner := range []string{
				"■ error: connection lost",
				"■ Automatic reconnect could not restore this session. Your draft is still editable.",
				"■ app-server session could not be restored",
				"■ Server connection could not be restored",
			} {
				if !regexp.MustCompile(rule.Pattern).MatchString(banner) {
					t.Errorf("upgraded Codex errored rule does not match %q", banner)
				}
			}
		})
	}
}

func TestLoadDirUpgradesCodexComposerPatterns(t *testing.T) {
	defaults, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cutoff, chrome string
		custom         bool
	}{
		{`(?m)^›`, `^\s*─*\s*$`, false},
		{`(?m)^(?:[ \t\x{2800}-\x{28ff}]*\n)*›`, codexChromeLineMCPOnly, false},
		{"^custom prompt", "^custom chrome", true},
	} {
		dir := t.TempDir()
		cutoff, chrome := tc.cutoff, tc.chrome
		raw := "[tools.codex]\nactivity_cutoff = '" + cutoff + "'\nchrome_line = '" + chrome + "'\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !tc.custom {
			cutoff, chrome = defaults.Tools["codex"].ActivityCutoff, defaults.Tools["codex"].ChromeLine
		}
		got := cfg.Tools["codex"]
		if got.ActivityCutoff != cutoff || got.ChromeLine != chrome {
			t.Fatalf("custom=%v: cutoff=%q chrome=%q; want %q, %q", tc.custom, got.ActivityCutoff, got.ChromeLine, cutoff, chrome)
		}
	}
}

func TestLoadDirUpgradesLegacyClaudeBusyLine(t *testing.T) {
	// Every shipped pattern is upgraded when a config carries it verbatim.
	// The assertion is what the pattern has to see rather than how it is
	// written: real summary lines captured off the board. The agent wait line
	// is busy, and so is a turn-end summary whose tail names still-running
	// background work -- shells, monitors, MCP tasks or background tasks --
	// since the process is still running in the terminal.
	busy := []string{
		"✻ Waiting for 2 background agents to finish",
		"✻ Waiting for 1 background agent to finish · 13 messages hidden (/focus to show)",
		"✻ Waiting for 1 background agent and 1 dynamic workflow to finish",
		"✻ Waiting for 2 dynamic workflows to finish",
		"✻ Crunched for 1h 11m 30s · done 5:37 AM · 1 MCP task still running",
		"✻ Worked for 4m 13s · done 5:44 AM · 2 background tasks still running",
		"✻ Worked for 0s · done 4:28 AM · 8 shells, 2 monitors still running",
		"✻ Cogitated for 2m 44s · done 8:14 PM · 2 monitors still running",
		"✻ Cooked for 4s · 2 shells still running",
		"✻ Worked for 3s · 1 shell still running",
	}
	for _, legacyPattern := range []string{busyLineAgentsOnly, busyLineShellsOnly, busyLineEveryKind, busyLineWaitOnly} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		legacy := `
[tools.claude]
command = "claude"
busy_line = '` + legacyPattern + `'
`
		if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadDir(dir)
		if err != nil {
			t.Fatalf("LoadDir: %v", err)
		}
		got := cfg.Tools["claude"].BusyLine
		re, err := regexp.Compile(got)
		if err != nil {
			t.Fatalf("upgraded claude busy_line does not compile: %q: %v", got, err)
		}
		for _, line := range busy {
			if !re.MatchString(line) {
				t.Errorf("upgraded claude busy_line %q does not see %q", got, line)
			}
		}
	}
}

func TestLoadDirBackfillsLimitLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[tools.claude]\ncommand = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !strings.Contains(cfg.Tools["claude"].LimitLine, "You've hit your") {
		t.Fatalf("claude limit_line was not backfilled: %q", cfg.Tools["claude"].LimitLine)
	}
	if !strings.Contains(cfg.Tools["codex"].LimitLine, "ve hit your usage limit") {
		t.Fatalf("codex limit_line was not backfilled: %q", cfg.Tools["codex"].LimitLine)
	}
	if !strings.Contains(cfg.Tools["opencode"].LimitLine, "limit reached") {
		t.Fatalf("opencode limit_line was not backfilled: %q", cfg.Tools["opencode"].LimitLine)
	}
}

// A [tools.opencode] block written before input_line existed carries none,
// and with the cutoff sitting a row below the caret nothing in it names the
// composer row -- so Left never finds the head of an empty prompt and is
// forwarded into the pane forever, the very thing the field was added for.
// The default fills it like every other marker; a value the author chose
// survives the merge.
func TestLoadDirBackfillsOpencodeInputLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	stale := "[tools.opencode]\ncommand = \"opencode\"\nactivity_cutoff = \"(?m)^\\\\s*╹\"\n"
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["opencode"].InputLine; got != `^[ \x{A0}]*┃` {
		t.Fatalf("opencode input_line was not backfilled: %q", got)
	}

	custom := stale + "input_line = \"^>\"\n"
	if err := os.WriteFile(path, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["opencode"].InputLine; got != "^>" {
		t.Fatalf("opencode input_line = %q want the author's value kept", got)
	}
}

// codex repaints slower than the chase's default budget, so its block ships a
// longer one; a hand-written block inherits it, and a value its author chose
// survives the merge.
func TestLoadDirUpgradesTheMiddotCodexTurnEnd(t *testing.T) {
	dir := t.TempDir()
	cfg := "[tools.codex]\ncommand = \"codex\"\nturn_end = '" + codexTurnEndMiddot + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !regexp.MustCompile(loaded.Tools["codex"].TurnEnd).MatchString("  Worked for 4m 54s • 12:44") {
		t.Fatalf("middot Codex turn_end was not upgraded: %q", loaded.Tools["codex"].TurnEnd)
	}
}

// opencode 2.3 adds a ttft segment to the finished-turn row. A config written
// by an older release carries the old pattern verbatim; it takes the current
// one, while a pattern its author wrote is kept.
func TestLoadDirUpgradesTheOpencodeTurnEndWithoutTTFT(t *testing.T) {
	dir := t.TempDir()
	cfg := "[tools.opencode]\ncommand = \"opencode\"\nturn_end = '" + opencodeTurnEndNoTTFT + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	row := "     Build · DeepSeek V4.1 Flash · 21m 5s · 137.7 tok/s · 5.1s ttft"
	if !regexp.MustCompile(loaded.Tools["opencode"].TurnEnd).MatchString(row) {
		t.Fatalf("opencode turn_end was not upgraded for %q: %q", row, loaded.Tools["opencode"].TurnEnd)
	}

	custom := t.TempDir()
	cfg = "[tools.opencode]\ncommand = \"opencode\"\nturn_end = '^mine$'\n"
	if err := os.WriteFile(filepath.Join(custom, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadDir(custom)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := loaded.Tools["opencode"].TurnEnd; got != "^mine$" {
		t.Fatalf("a chosen opencode turn_end was overwritten: %q", got)
	}
}

func TestLoadDirBackfillsCodexEchoBudgetAndKeepsACustomOne(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[tools.codex]\ncommand = \"codex\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["codex"].EchoBudget.Duration; got != 90*time.Millisecond {
		t.Fatalf("codex echo_budget = %v want 90ms", got)
	}
	if got := cfg.Tools["claude"].EchoBudget.Duration; got != 0 {
		t.Fatalf("claude echo_budget = %v want unset, so the chase keeps its default", got)
	}

	custom := t.TempDir()
	path = filepath.Join(custom, "config.toml")
	if err := os.WriteFile(path, []byte("[tools.codex]\ncommand = \"codex\"\necho_budget = \"150ms\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadDir(custom)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["codex"].EchoBudget.Duration; got != 150*time.Millisecond {
		t.Fatalf("a chosen echo_budget was overwritten: %v", got)
	}
}

func TestLoadDirLaunchesCodexInPlaceAndKeepsClaudeDiverted(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[tools.codex]\ncommand = \"codex\"\n\n[tools.claude]\ncommand = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !cfg.Tools["codex"].LaunchInPlace {
		t.Fatal("an existing codex block was not backfilled with launch_in_place")
	}
	if cfg.Tools["claude"].LaunchInPlace || cfg.Tools["opencode"].LaunchInPlace {
		t.Fatal("claude or opencode launch in place; their spawns must keep the trust divert")
	}
}

func TestLoadDirBackfillsTheCodexTrustDialogRule(t *testing.T) {
	dir := t.TempDir()
	block := "[tools.codex]\ncommand = \"codex\"\nrules = [{ state = \"waiting\", pattern = \"(?m)^\\\\s*›\\\\s+\\\\d+\\\\.\" }]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(block), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	for _, legend := range codexDialogSamples {
		read := false
		for _, rule := range cfg.Tools["codex"].Rules {
			if rule.State == "waiting" && regexp.MustCompile(rule.Pattern).MatchString(legend) {
				read = true
			}
		}
		if !read {
			t.Errorf("no waiting rule reads %q in %+v", legend, cfg.Tools["codex"].Rules)
		}
	}
}

func TestLoadDirPreservesCustomClaudeBusyLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	custom := `
[tools.claude]
command = "claude"
busy_line = "my own busy signal"
`
	if err := os.WriteFile(path, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["claude"].BusyLine; got != "my own busy signal" {
		t.Fatalf("claude busy_line = %q want the user's own pattern", got)
	}
}

func TestLoadDirPreservesCustomCodexWorkingRule(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	custom := `
[tools.codex]
command = "codex"
rules = [
  { state = "working", pattern = "my private status signal" },
]
`
	if err := os.WriteFile(path, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := firstRule(cfg.Tools["codex"].Rules, "working").Pattern; got != "my private status signal" {
		t.Fatalf("custom Codex working rule = %q", got)
	}
}

func TestShellToolUsesFlagAndStableName(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"terminal": {Command: "agent", Shell: false},
		"zsh":      {Command: "zsh", Shell: true},
		"bash":     {Command: "bash", Shell: true},
	}}
	name, tool, ok := cfg.ShellTool()
	if !ok || name != "bash" || tool.Command != "bash" {
		t.Fatalf("ShellTool = %q %+v %v, want bash", name, tool, ok)
	}
}

func TestDefaultWaitingRulesPrecedeWorking(t *testing.T) {
	cfg, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}

	for name, tool := range cfg.Tools {
		firstWorking := -1
		lastWaiting := -1
		for i, rule := range tool.Rules {
			switch rule.State {
			case "working":
				if firstWorking < 0 {
					firstWorking = i
				}
			case "waiting":
				lastWaiting = i
			}
		}
		if name == "claude" && (firstWorking < 0 || lastWaiting < 0) {
			t.Fatalf("claude defaults need both working and waiting rules: %#v", tool.Rules)
		}
		if firstWorking >= 0 && lastWaiting > firstWorking {
			t.Errorf("%s waiting rule at %d follows first working rule at %d", name, lastWaiting, firstWorking)
		}
	}
}

func TestBackfillToolDefaults(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"opencode": {Command: "opencode", ReviveCommand: "opencode --continue"},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if got := cfg.Tools["opencode"].PromptMode; got != "send" {
		t.Fatalf("opencode prompt_mode = %q want send (backfilled)", got)
	}
	if got := cfg.Tools["opencode"].ReviveCommand; got != "opencode --continue" {
		t.Fatalf("opencode revive_command = %q want user value kept", got)
	}
	if _, ok := cfg.Tools["claude"]; !ok {
		t.Fatal("expected claude tool added from built-in defaults")
	}
}

// A config written before model_flag was a field carries none, and without a
// backfill every session it launches refuses a chosen model forever -- the
// default says --model, the installed file does not, and the file wins.
func TestBackfillModelFlag(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"codex":  {Command: "codex"},
		"claude": {Command: "claude", ModelFlag: "--pick-model"},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if got := cfg.Tools["codex"].ModelFlag; got != "--model" {
		t.Fatalf("codex model_flag = %q want --model (backfilled)", got)
	}
	if got := cfg.Tools["claude"].ModelFlag; got != "--pick-model" {
		t.Fatalf("claude model_flag = %q want user value kept", got)
	}
}

// A config written before skip_rename_directive was a field carries no key,
// and without a backfill every opencode session it launches keeps getting
// the visible directive -- the default says skip, the installed file does
// not, and the file wins.
func TestBackfillSkipRenameDirective(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"opencode": {Command: "opencode"},
		"claude":   {Command: "claude"},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !cfg.Tools["opencode"].SkipRenameDirective {
		t.Fatal("opencode skip_rename_directive was not backfilled")
	}
	if cfg.Tools["claude"].SkipRenameDirective {
		t.Fatal("claude must keep the launch rename directive")
	}
}

func TestNamingAsk(t *testing.T) {
	for _, tt := range []struct {
		name string
		raw  string
		ask  bool
	}{
		{name: "first run"},
		{name: "older config", raw: "poll_interval = \"5s\"\n"},
		{name: "explicitly disabled", raw: "[naming]\nask = false\n"},
		{name: "opted in", raw: "[naming]\nask = true\n", ask: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.raw != "" {
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tt.raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			if got := cfg.Naming.Asks(); got != tt.ask {
				t.Errorf("Naming.Asks() = %t, want %t", got, tt.ask)
			}
		})
	}
}

// The listing a caller needs to pick a model has to survive an older config
// the same way the flag does, or list_models answers "no way to list its
// models" for a CLI whose default has carried the command all along.
func TestBackfillModelListing(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"opencode": {Command: "opencode"},
		"claude":   {Command: "claude", Models: []string{"only-mine"}},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if got := cfg.Tools["opencode"].ModelsCommand; got != "opencode models" {
		t.Fatalf("opencode models_command = %q want \"opencode models\" (backfilled)", got)
	}
	if got := cfg.Tools["claude"].Models; len(got) != 1 || got[0] != "only-mine" {
		t.Fatalf("claude models = %v want the user value kept", got)
	}
}

func TestApplyDefaults(t *testing.T) {
	var cfg Config
	cfg.applyDefaults()
	if cfg.PollInterval.Duration != 2*time.Second {
		t.Fatalf("poll = %v", cfg.PollInterval.Duration)
	}
	if cfg.Tools == nil {
		t.Fatal("tools should be non-nil after defaults")
	}
}

func TestDefaultResumeByIDFields(t *testing.T) {
	cfg, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	// Tools that accept a chosen id launch with it and resume by it.
	for _, name := range []string{"claude"} {
		tool := cfg.Tools[name]
		if tool.SessionIDFlag != "--session-id" {
			t.Fatalf("%s session_id_flag = %q want --session-id", name, tool.SessionIDFlag)
		}
		if tool.ResumeByIDCommand == "" || !strings.Contains(tool.ResumeByIDCommand, "{id}") {
			t.Fatalf("%s resume_by_id_command = %q want an {id} template", name, tool.ResumeByIDCommand)
		}
	}
	// Tools that mint their own id declare a store to capture it from.
	for _, name := range []string{"codex", "opencode"} {
		tool := cfg.Tools[name]
		if tool.SessionStore != name {
			t.Fatalf("%s session_store = %q want %q", name, tool.SessionStore, name)
		}
		if tool.SessionIDFlag != "" {
			t.Fatalf("%s session_id_flag = %q want empty (no launch flag)", name, tool.SessionIDFlag)
		}
		if !strings.Contains(tool.ResumeByIDCommand, "{id}") {
			t.Fatalf("%s resume_by_id_command = %q want an {id} template", name, tool.ResumeByIDCommand)
		}
	}
}

func TestBackfillFillsResumeFields(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"claude": {Command: "claude", ReviveCommand: "claude --continue"},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	tool := cfg.Tools["claude"]
	if tool.SessionIDFlag != "--session-id" {
		t.Fatalf("claude session_id_flag = %q want backfilled --session-id", tool.SessionIDFlag)
	}
	if tool.ResumeByIDCommand != "claude --resume {id}" {
		t.Fatalf("claude resume_by_id_command = %q want backfilled", tool.ResumeByIDCommand)
	}
	if tool.ForkCommand == "" {
		t.Fatal("claude fork_command was not backfilled")
	}
	// A config written before the dialog answer existed still gets it: the
	// fork it describes lands on the same prompt as a fresh one.
	if tool.ForkDialogOption != "Resume full session as-is" {
		t.Fatalf("claude fork_dialog_option = %q want backfilled", tool.ForkDialogOption)
	}
	if len(tool.ForkDialogKeys) != 2 {
		t.Fatalf("claude fork_dialog_keys = %v want backfilled", tool.ForkDialogKeys)
	}
}

// A tool block that names its own keys keeps them: the pair is what the
// operator tuned when their CLI drew the dialog differently.
func TestBackfillKeepsCustomForkDialogKeys(t *testing.T) {
	cfg := Config{Tools: map[string]Tool{
		"claude": {Command: "claude", ForkDialogKeys: []string{"2"}},
	}}
	if err := cfg.backfillToolDefaults(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if got := cfg.Tools["claude"].ForkDialogKeys; len(got) != 1 || got[0] != "2" {
		t.Fatalf("claude fork_dialog_keys = %v want the config's own", got)
	}
}

// The override exists so a trial can move this program's state without moving
// every other program's. XDG_CONFIG_HOME would take gh's credentials with it.
func TestHomeEnvMovesOnlyThisProgram(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv(HomeEnv, scratch)
	dir, err := Dir()
	if err != nil {
		t.Fatalf("Dir: %v", err)
	}
	if dir != scratch {
		t.Errorf("Dir() = %q, want the override %q", dir, scratch)
	}

	t.Setenv(HomeEnv, "")
	fallback, err := Dir()
	if err != nil {
		t.Fatalf("Dir with no override: %v", err)
	}
	if fallback == scratch {
		t.Error("an empty override still redirected the directory")
	}
	if !filepath.IsAbs(fallback) {
		t.Errorf("default dir %q is not absolute", fallback)
	}
	// Off the home directory, not inside the repository or a temp dir that a
	// reaper will take.
	home, err := os.UserHomeDir()
	if err == nil && !strings.HasPrefix(fallback, home) {
		t.Errorf("default dir %q is not under %q", fallback, home)
	}
}

// The log section is pass-through: an unset field means "take the built-in
// default", and a config written before the section existed keeps working.
func TestLogSectionIsOptionalAndParses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("poll_interval = \"2s\"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if cfg.Log != (Log{}) {
		t.Fatalf("a config with no [log] section produced %+v", cfg.Log)
	}

	body := "poll_interval = \"2s\"\n\n[log]\nlevel = \"debug\"\nfile = \"/var/log/am.log\"\n" +
		"max_size_mb = 4\nmax_backups = 3\nmax_total_mb = 16\nno_compress = true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err = LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	want := Log{Level: "debug", File: "/var/log/am.log", MaxSizeMB: 4, MaxBackups: 3, MaxTotalMB: 16, NoCompress: true}
	if cfg.Log != want {
		t.Fatalf("log = %+v, want %+v", cfg.Log, want)
	}
}

// A config written before AskUserQuestion was recognized keeps its own
// rules verbatim, so shipping the new rule in the built-in defaults would
// never reach the installs that have the bug.
func TestLoadDirTeachesExistingClaudeRulesTheQuestionDialog(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.claude]
command = "claude"
rules = [
  { state = "waiting", pattern = "Enter to confirm" },
  { state = "working", pattern = "esc to interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["claude"].Rules
	added := -1
	for i, r := range rules {
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			t.Fatalf("compile %q: %v", r.Pattern, err)
		}
		if r.State == "waiting" && re.MatchString(askUserQuestionLegend) {
			added = i
		}
	}
	if added < 0 {
		t.Fatalf("existing claude rules did not gain a rule for the question dialog: %+v", rules)
	}
	for _, r := range rules[:added] {
		if r.State != "waiting" {
			t.Fatalf("the added rule landed after the working rules, at index %d: %+v", added, rules)
		}
	}
	review := -1
	for i, r := range rules {
		re := regexp.MustCompile(r.Pattern)
		if r.State == "waiting" && re.MatchString(askUserQuestionReview) {
			review = i
		}
	}
	if review < 0 {
		t.Fatalf("existing claude rules did not gain a rule for the dialog's review page: %+v", rules)
	}
	for _, r := range rules[:review] {
		if r.State != "waiting" {
			t.Fatalf("the review-page rule landed after the working rules, at index %d: %+v", review, rules)
		}
	}
	// One more for Claude Code 2.1.339's legends, which lead with "↑/↓ to
	// navigate" and say "Enter to submit" on the free-text row: one rule reads
	// both.
	freeText := -1
	for i, r := range rules {
		if r.State == "waiting" && regexp.MustCompile(r.Pattern).MatchString(askUserQuestionFreeText339) {
			freeText = i
		}
	}
	if freeText < 0 || rules[freeText].State != "waiting" {
		t.Fatalf("existing claude rules did not gain a rule for the 2.1.339 free-text legend: %+v", rules)
	}
	if len(rules) != 5 {
		t.Fatalf("want the user's two rules plus one per dialog page and one for 2.1.339, got %+v", rules)
	}
}

// A user who already wrote a pattern covering the dialog keeps theirs,
// since a second rule for the same thing is noise they did not ask for.
// Covering it means in either case, as 2.1.341 lowercases the legend.
func TestLoadDirKeepsAnExistingQuestionDialogRule(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.claude]
command = "claude"
rules = [
  { state = "waiting", pattern = "(?i)Enter to select" },
  { state = "waiting", pattern = "Ready to submit" },
  { state = "waiting", pattern = "(?i)Enter to submit" },
  { state = "working", pattern = "esc to interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["claude"].Rules; len(got) != 4 {
		t.Fatalf("a config that already recognizes the dialog gained a rule: %+v", got)
	}
}

// A config written for an older build that had a [supervisor] section still
// loads: the section is ignored rather than failing the board's start.
func TestARetiredSupervisorSectionStillLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := "poll_interval = \"3s\"\n\n[supervisor]\nenabled = true\nmodel = \"opus\"\ntimeout = \"10m\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if cfg.PollInterval.Duration != 3*time.Second {
		t.Fatalf("poll_interval = %v, want the rest of the file honoured", cfg.PollInterval.Duration)
	}
}

// The live board's config carries the bare "Enter to confirm" rule verbatim, so
// anchoring the default alone would leave every existing install reading any
// turn that prints the phrase as waiting. The upgrade is in place: the rule
// keeps its position, and a hand-written pattern is left alone.
func TestLoadDirUpgradesTheBareEnterToConfirmRule(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.claude]
command = "claude"
rules = [
  { state = "waiting", pattern = "Enter to confirm" },
  { state = "working", pattern = "esc to interrupt" },
]

[tools.acme]
command = "acme"
rules = [
  { state = "waiting", pattern = "Enter to confirm" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["claude"].Rules
	if len(rules) == 0 || rules[0].State != "waiting" {
		t.Fatalf("claude rules lost their leading waiting rule: %+v", rules)
	}
	if rules[0].Pattern == waitingEnterToConfirmBare {
		t.Fatal("the bare pattern survived the upgrade")
	}
	re, err := regexp.Compile(rules[0].Pattern)
	if err != nil {
		t.Fatalf("compile upgraded pattern: %v", err)
	}
	if !re.MatchString(" Enter to confirm · Esc to cancel") {
		t.Fatalf("upgraded pattern %q no longer reads a legend", rules[0].Pattern)
	}
	if re.MatchString(`   waitForPaneText(t, m, sessID, "Enter to confirm")`) {
		t.Fatalf("upgraded pattern %q still reads a quoted legend", rules[0].Pattern)
	}
	// Another tool's identical rule is its own author's: only claude shipped
	// the bare one as a default.
	if got := cfg.Tools["acme"].Rules[0].Pattern; got != waitingEnterToConfirmBare {
		t.Fatalf("acme rule rewritten to %q", got)
	}
}

// A config written before the question legend and review page were read
// wrapped carries their one-line patterns verbatim, and keeps reading a narrow
// question as idle unless the load swaps each for the current one, in its own
// position.
func TestLoadDirUpgradesTheOneLineQuestionRules(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.claude]
command = "claude"
rules = [
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*Enter to select \\x{B7} (?:[^\\x{B7}\\n]+\\x{B7} )*Esc to cancel[ \\x{A0}]*$" },
  { state = "waiting", pattern = "(?m)^[ \\x{A0}]*Ready to submit your answers\\?[ \\x{A0}]*$" },
  { state = "working", pattern = "esc to interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["claude"].Rules
	if len(rules) == 0 || rules[0].State != "waiting" || rules[len(rules)-1].State != "working" {
		t.Fatalf("claude rules lost their shape: %+v", rules)
	}
	for _, r := range rules {
		if _, superseded := oneLineAskRules[r.Pattern]; superseded {
			t.Fatalf("one-line pattern %q survived the upgrade", r.Pattern)
		}
	}
	for i, lines := range [][]string{
		{askUserQuestionLegend, askUserQuestionLegendWrapped},
		{askUserQuestionReview, askUserQuestionReviewWrapped},
	} {
		re, err := regexp.Compile(rules[i].Pattern)
		if err != nil {
			t.Fatalf("compile upgraded pattern: %v", err)
		}
		for _, line := range lines {
			if !re.MatchString(line) {
				t.Fatalf("upgraded pattern %q does not read %q", rules[i].Pattern, line)
			}
		}
	}
}

// A claude block written before the /model effort slider claimed the arrows
// carries the old arrow_dialog_line verbatim and takes the current one, so
// the slider's "←/→ to adjust" keeps Left and Right in the pane. One edited
// by hand keeps what its author wrote.
func TestLoadDirUpgradesClaudeArrowDialogLine(t *testing.T) {
	const custom = `to navigate\b`
	for _, c := range []struct {
		name, pattern string
		upgraded      bool
	}{
		{"shipped pattern", arrowDialogNavigateOnly, true},
		{"pattern shipped before 2.1.339", arrowDialogAdjust, true},
		{"hand-edited pattern", custom, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			legacy := "[tools.claude]\ncommand = \"claude\"\narrow_dialog_line = '" + c.pattern + "'\n"
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			got := cfg.Tools["claude"].ArrowDialogLine
			if !c.upgraded {
				if got != c.pattern {
					t.Fatalf("hand-edited arrow_dialog_line rewritten to %q", got)
				}
				return
			}
			re, err := regexp.Compile(got)
			if err != nil {
				t.Fatalf("upgraded arrow_dialog_line does not compile: %q: %v", got, err)
			}
			if !re.MatchString("   \u25c9 xHigh effort \u2190/\u2192 to adjust") {
				t.Fatalf("upgraded arrow_dialog_line %q does not see the /model effort slider", got)
			}
			if !re.MatchString("  \u2191/\u2193 to navigate \u00b7 \u2190/\u2192 to switch \u00b7 Enter to select \u00b7 Esc to cancel") {
				t.Fatalf("upgraded arrow_dialog_line %q does not see Claude Code 2.1.339's question tabs", got)
			}
		})
	}
}

// A config written before either opencode overlay was recognized carries a
// rules array with no waiting rule at all, so both a permission ask and an
// agent's select prompt read working off the spinner row that sits above the
// overlay. The rules block below is the one such a config actually holds.
func TestLoadDirTeachesExistingOpencodeRulesItsDialogs(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.opencode]
command = "opencode"
rules = [
  { state = "errored", pattern = "(?i)requires more credits" },
  { state = "working", pattern = "(?m)^\\s*▣ +[^·\\n]+· [^·\\n]+$" },
  { state = "working", pattern = "esc interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["opencode"].Rules
	for _, sample := range opencodeDialogSamples {
		added := -1
		for i, r := range rules {
			re, err := regexp.Compile(r.Pattern)
			if err != nil {
				t.Fatalf("compile %q: %v", r.Pattern, err)
			}
			if r.State == "waiting" && re.MatchString(sample) {
				added = i
			}
		}
		if added < 0 {
			t.Fatalf("existing opencode rules did not gain a rule for %q: %+v", sample, rules)
		}
		for _, r := range rules[:added] {
			if r.State != "waiting" {
				t.Fatalf("the rule for %q landed after the working rules, at index %d: %+v", sample, added, rules)
			}
		}
	}
}

// A config written before the shared opencode server reads a TUI that lost
// its server as working, off the spinner behind the overlay; it gains the
// errored rule ahead of its working rules.
func TestLoadDirTeachesExistingOpencodeRulesALostServer(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.opencode]
command = "opencode"
rules = [
  { state = "waiting", pattern = "\\x{25B3} Permission required" },
  { state = "errored", pattern = "(?i)requires more credits" },
  { state = "working", pattern = "esc interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["opencode"].Rules
	for i, r := range rules {
		if r.State == "working" {
			t.Fatalf("no errored rule for a lost server ahead of the working rules: %+v", rules)
		}
		if r.State == "errored" && regexp.MustCompile(r.Pattern).MatchString(opencodeLostServerSample) {
			if i == 0 || rules[i-1].State != "waiting" {
				t.Fatalf("lost-server rule at %d, not right after the waiting rules: %+v", i, rules)
			}
			return
		}
	}
	t.Fatalf("no lost-server rule: %+v", rules)
}

// A user who wrote their own rule for a dialog keeps it: the sample is what
// says the dialog is already covered, not the built-in pattern's presence.
func TestLoadDirKeepsACustomOpencodePermissionRule(t *testing.T) {
	dir := t.TempDir()
	legacy := `
[tools.opencode]
command = "opencode"
rules = [
  { state = "waiting", pattern = "Permission required" },
  { state = "working", pattern = "esc interrupt" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	for _, r := range cfg.Tools["opencode"].Rules {
		if r.Pattern == "\\x{25B3} Permission required" {
			t.Fatalf("built-in permission rule was added over the user's own: %+v", cfg.Tools["opencode"].Rules)
		}
	}
}

// Claude Code and Codex queue what is typed into them mid-turn, and a user's
// own block written before the field existed still gets it.
func TestTypeAheadToolsTypeAheadEvenInAnOlderUserBlock(t *testing.T) {
	def, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude", "codex"} {
		if !def.Tools[name].TypeAhead {
			t.Fatalf("the built-in %s block does not set type_ahead", name)
		}
		merged := mergeTool(name, Tool{Command: name}, def.Tools[name])
		if !merged.TypeAhead {
			t.Fatalf("a user's %s block lost type_ahead in the merge", name)
		}
	}
	if def.Tools["opencode"].TypeAhead {
		t.Fatal("type_ahead reached a tool that was never shown to queue typed input")
	}
}

// Only claude, codex and opencode ship as built-ins, but any other agent CLI
// can still be described in config.toml. Such a block is loaded as written:
// nothing is backfilled onto it, whatever its name, since there is no
// built-in for it to inherit from.
func TestLoadDirKeepsACustomToolAsWritten(t *testing.T) {
	dir := t.TempDir()
	custom := `
[tools.gemini]
command = "gemini"
session_id_flag = "--session-id"
resume_by_id_command = "gemini --resume {id}"
activity_cutoff = "(?m)^\\s*> "
rules = [
  { state = "working", pattern = "esc to cancel" },
]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	tool, ok := cfg.Tools["gemini"]
	if !ok {
		t.Fatal("the custom tool was dropped")
	}
	if tool.Command != "gemini" || tool.SessionIDFlag != "--session-id" || tool.ResumeByIDCommand != "gemini --resume {id}" {
		t.Fatalf("custom tool = %+v", tool)
	}
	if len(tool.Rules) != 1 || tool.Rules[0].Pattern != "esc to cancel" {
		t.Fatalf("custom rules = %+v", tool.Rules)
	}
	if tool.SessionStore != "" || tool.MCP != "" || tool.ForkCommand != "" || tool.LimitLine != "" {
		t.Fatalf("a custom tool inherited built-in defaults: %+v", tool)
	}
	if tool.DefaultStatus != "idle" {
		t.Fatalf("default_status = %q want idle", tool.DefaultStatus)
	}
	for _, name := range []string{"claude", "codex", "opencode"} {
		if _, ok := cfg.Tools[name]; !ok {
			t.Fatalf("built-in %s missing beside a custom tool", name)
		}
	}
}

func TestFinishedChildCleanupDefaultsOnWithATenMinuteGrace(t *testing.T) {
	var cfg Config
	cfg.applyDefaults()
	if cfg.Children.FinishedGrace.Duration != 10*time.Minute || cfg.Children.KeepFinished {
		t.Fatalf("children = %+v, want a 10m grace with cleanup on", cfg.Children)
	}

	dir := t.TempDir()
	body := "[children]\nfinished_grace = \"45m\"\nkeep_finished = true\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if loaded.Children.FinishedGrace.Duration != 45*time.Minute || !loaded.Children.KeepFinished {
		t.Fatalf("children = %+v, want the file's grace and opt-out", loaded.Children)
	}
}

func firstRule(rules []Rule, state string) Rule {
	for _, rule := range rules {
		if rule.State == state {
			return rule
		}
	}
	return Rule{}
}

func TestOpenCodeBusyDefaultsPreserveCustomConfiguration(t *testing.T) {
	def, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	user := Tool{BusyLine: "custom background signal", Rules: []Rule{{State: "working", Pattern: "custom working signal"}}}
	got := mergeTool("opencode", user, def.Tools["opencode"])
	if got.BusyLine != user.BusyLine {
		t.Fatalf("busy line = %q, want custom pattern", got.BusyLine)
	}
	if !slices.Contains(got.Rules, user.Rules[0]) {
		t.Fatal("custom rule was replaced")
	}
}

func TestLoadDirUpgradesClaudeChromeLineForTheContextHints(t *testing.T) {
	for _, shipped := range []string{claudeChromeLineUpdateOnly, claudeChromeLineClearHint} {
		dir := t.TempDir()
		legacy := "[tools.claude]\ncommand = \"claude\"\nchrome_line = '" + shipped + "'\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadDir(dir)
		if err != nil {
			t.Fatalf("LoadDir: %v", err)
		}
		re := regexp.MustCompile(cfg.Tools["claude"].ChromeLine)
		for _, line := range []string{
			"                                        new task? /clear to save 177.6k tokens",
			"                                                    8% until auto-compact",
			"                    ✔ Update installed · Restart to update",
			"────────",
		} {
			if !re.MatchString(line) {
				t.Errorf("chrome_line upgraded from %q does not see %q", shipped, line)
			}
		}
	}
}

func TestOutboxProbeTargetsConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		want          []string
		invalid       bool
	}{
		{name: "defaults", want: []string{"https://api.anthropic.com", "https://api.openai.com"}},
		{name: "local provider", setting: `outbox_probe_targets = ["http://127.0.0.1:11434"]`, want: []string{"http://127.0.0.1:11434"}},
		{name: "local only", setting: `outbox_probe_targets = []`, want: []string{}},
		{name: "bad scheme", setting: `outbox_probe_targets = ["file:///model"]`, invalid: true},
		{name: "missing host", setting: `outbox_probe_targets = ["https://"]`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.setting), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "outbox_probe_targets") {
					t.Fatalf("invalid target error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.OutboxProbeTargets, tc.want) {
				t.Fatalf("targets = %v, want %v", cfg.OutboxProbeTargets, tc.want)
			}
		})
	}
}

// A seat-week value is a dollar amount for a family the board prices by; a
// typo in either would silently leave the built-in estimate in place.
func TestCostSeatWeekConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, setting, invalid string
	}{
		{name: "defaults"},
		{name: "one family", setting: "[cost]\nseat_week_usd = { opus = 3100 }"},
		{name: "unknown family", setting: "[cost]\nseat_week_usd = { gemini = 3100 }", invalid: "name a model family"},
		{name: "zero", setting: "[cost]\nseat_week_usd = { sonnet = 0 }", invalid: "above 0"},
		{name: "infinite", setting: "[cost]\nseat_week_usd = { haiku = inf }", invalid: "above 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.setting), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadDir(dir)
			if tc.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), "cost.seat_week_usd") || !strings.Contains(err.Error(), tc.invalid) {
					t.Fatalf("error = %v, want cost.seat_week_usd ... %s", err, tc.invalid)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !cfg.Cost.On() {
				t.Fatal("cost is off by default")
			}
		})
	}
}

// Every bundled agent CLI dismisses a dialog with one Escape, a user block
// that names the tool without dismiss_keys inherits them, and the shell
// block has none: nothing is a dialog there.
func TestDismissKeysDefaultAndFill(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[tools.claude]\ncommand = \"claude\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	for _, tool := range []string{"claude", "codex", "opencode"} {
		if got := cfg.Tools[tool].DismissKeys; !slices.Equal(got, []string{"Escape"}) {
			t.Errorf("%s dismiss_keys = %v, want [Escape]", tool, got)
		}
	}
	if got := cfg.Tools["terminal"].DismissKeys; len(got) != 0 {
		t.Errorf("terminal dismiss_keys = %v, want none", got)
	}
}

func TestPiOperationRulesTakeOnePathOrSeveral(t *testing.T) {
	var cfg struct {
		Rules PiOperationRules `toml:"pi_operation_rules"`
	}
	data := "[pi_operation_rules]\nlinear_issue_create = ['/tools/linear.sh', '/linked/linear.sh']\npull_request_create = '/tools/pr.sh'\n"
	if _, err := toml.Decode(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Rules.LinearIssueCreate, (CommandPaths{"/tools/linear.sh", "/linked/linear.sh"}); !slices.Equal(got, want) {
		t.Errorf("linear_issue_create = %q, want %q", got, want)
	}
	if got, want := cfg.Rules.PullRequestCreate, (CommandPaths{"/tools/pr.sh"}); !slices.Equal(got, want) {
		t.Errorf("pull_request_create = %q, want %q", got, want)
	}
	if _, err := toml.Decode("[pi_operation_rules]\npull_request_create = ''\n", &cfg); err != nil || cfg.Rules.PullRequestCreate != nil {
		t.Errorf("an empty path = %q, %v; want no paths", cfg.Rules.PullRequestCreate, err)
	}
	for _, bad := range []string{"pull_request_create = 3", "pull_request_create = ['/tools/pr.sh', 3]"} {
		if _, err := toml.Decode("[pi_operation_rules]\n"+bad+"\n", &cfg); err == nil {
			t.Errorf("%s decoded without an error", bad)
		}
	}
}
