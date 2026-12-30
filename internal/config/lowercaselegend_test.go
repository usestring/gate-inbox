package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The anchored legend rule and limit menu as they shipped before Claude Code
// 2.1.358 lowercased "enter to confirm". A first run writes the default block
// into config.toml, so every install carries these copies verbatim.
const (
	capitalEnterToConfirmRule = `(?m)^[ \x{A0}\x{2502}|]*(?:[^\n]*[,\x{B7}][ \x{A0}]*)?Enter to confirm(?:[ \x{A0}]*[,\x{B7}][^\n]*)?[ \x{A0}\x{2502}|]*$`
	capitalLimitMenu          = `(?m)^[ \t]{0,6}(?:❯[ \t]+)?\d+\.[ \t]+(?:Stop and wait for limit to reset|Wait here, then continue automatically\b[^\n]*)[ \t]*\n(?:[ \t]{0,6}(?:❯[ \t]+)?\d+\.[ \t]+[^W\n][^\n]*\n|[ \t]*\n){0,6}[ \t]*Enter to confirm ·|^[●⏺] Usage limit reached(?: again)? · continuing automatically\b[^\n]*· esc to cancel[ \t]*$`
)

const lowercaseLimitMenu = "   ❯ 1. Stop and wait for limit to reset\n     2. Wait here, then continue automatically at 12pm\n\n   enter to confirm · esc to cancel\n"

// The superseded constants are the ones this test writes, so they stay in
// step with what shipped.
func TestCapitalLegendConstantsAreWhatShipped(t *testing.T) {
	if waitingEnterToConfirmCapital != capitalEnterToConfirmRule {
		t.Fatalf("waitingEnterToConfirmCapital = %q", waitingEnterToConfirmCapital)
	}
	if limitMenuCapitalConfirm != capitalLimitMenu {
		t.Fatalf("limitMenuCapitalConfirm = %q", limitMenuCapitalConfirm)
	}
}

// A config holding the capital-only rule and limit menu verbatim takes the
// current ones on load, in place, so an existing install reads the lowercase
// legend without a hand edit. Another tool's identical rule is its author's.
func TestLoadDirUpgradesTheCapitalEnterToConfirmCopies(t *testing.T) {
	dir := t.TempDir()
	stored := fmt.Sprintf(`
[tools.claude]
command = "claude"
limit_menu = %q
rules = [
  { state = "waiting", pattern = %q },
  { state = "working", pattern = "esc to interrupt" },
]

[tools.acme]
command = "acme"
rules = [
  { state = "waiting", pattern = %q },
]
`, capitalLimitMenu, capitalEnterToConfirmRule, capitalEnterToConfirmRule)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(stored), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	rules := cfg.Tools["claude"].Rules
	// The load adds the question rules among the waiting ones; the upgraded
	// rule keeps the lead and the working rule stays last.
	if len(rules) < 2 || rules[0].State != "waiting" || rules[len(rules)-1].Pattern != "esc to interrupt" {
		t.Fatalf("claude rules lost their order: %+v", rules)
	}
	re := regexp.MustCompile(rules[0].Pattern)
	for _, legend := range []string{" enter to confirm · esc to exit", " Enter to confirm · Esc to cancel"} {
		if !re.MatchString(legend) {
			t.Fatalf("upgraded pattern %q does not read %q", rules[0].Pattern, legend)
		}
	}
	for _, quoted := range []string{`   waitForPaneText(t, m, sessID, "enter to confirm")`, "● I will press enter to confirm the dialog."} {
		if re.MatchString(quoted) {
			t.Fatalf("upgraded pattern %q reads %q", rules[0].Pattern, quoted)
		}
	}
	if !regexp.MustCompile(cfg.Tools["claude"].LimitMenu).MatchString(lowercaseLimitMenu) {
		t.Fatalf("limit_menu %q does not read the lowercase menu", cfg.Tools["claude"].LimitMenu)
	}
	if got := cfg.Tools["acme"].Rules[0].Pattern; got != capitalEnterToConfirmRule {
		t.Fatalf("acme rule rewritten to %q", got)
	}
}

// The bare phrase from before the anchored rule still lands on the current one.
func TestLoadDirUpgradesTheBareRuleToTheLowercaseReadingOne(t *testing.T) {
	dir := t.TempDir()
	stored := "[tools.claude]\ncommand = \"claude\"\nrules = [\n  { state = \"waiting\", pattern = \"Enter to confirm\" },\n]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(stored), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["claude"].Rules[0].Pattern; !regexp.MustCompile(got).MatchString(" enter to confirm · esc to exit") {
		t.Fatalf("bare rule upgraded to %q, which misses the lowercase legend", got)
	}
}

// A hand-edited limit menu is its author's.
func TestLoadDirKeepsAHandWrittenLimitMenu(t *testing.T) {
	dir := t.TempDir()
	stored := "[tools.claude]\ncommand = \"claude\"\nlimit_menu = \"Stop and wait\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(stored), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if got := cfg.Tools["claude"].LimitMenu; got != "Stop and wait" {
		t.Fatalf("limit_menu rewritten to %q", got)
	}
}

// shippedCapitalRules is the default claude rule list as it shipped before
// the legend rules read lowercase key names.
func shippedCapitalRules(t *testing.T) []Rule {
	t.Helper()
	cfg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	capital := strings.NewReplacer("[Ee]nter", "Enter", "[Ee]sc", "Esc", "[Ss]pace", "Space")
	var rules []Rule
	for _, r := range cfg.Tools["claude"].Rules {
		rules = append(rules, Rule{State: r.State, Pattern: capital.Replace(r.Pattern)})
	}
	return rules
}

// An install whose config.toml holds the whole default rule list from before
// reads every lowercase legend after a load, and still reads the capitalised
// ones.
func TestLoadDirReadsLowercaseLegendsWithAStoredCapitalRuleList(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("[tools.claude]\ncommand = \"claude\"\nrules = [\n")
	stored := shippedCapitalRules(t)
	if stored[0].Pattern != capitalEnterToConfirmRule {
		t.Fatalf("the stored list does not lead with the capital rule: %q", stored[0].Pattern)
	}
	for _, r := range stored {
		fmt.Fprintf(&b, "  { state = %q, pattern = %q },\n", r.State, r.Pattern)
	}
	b.WriteString("]\n")
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	reads := func(line string) bool {
		for _, r := range cfg.Tools["claude"].Rules {
			if r.State == "waiting" && regexp.MustCompile(r.Pattern).MatchString(line) {
				return true
			}
		}
		return false
	}
	for _, line := range []string{
		enterToConfirmLowercase, " Enter to confirm · Esc to cancel",
		askUserQuestionLegendLower, askUserQuestionNarrowLower, askUserQuestionFreeTextLower,
		"\u2191/\u2193 to navigate \u00b7 space to toggle \u00b7 esc to cancel",
		askUserQuestionLegend, askUserQuestionLegend339,
	} {
		if !reads(line) {
			t.Errorf("no waiting rule reads %q after the load", line)
		}
	}
	if reads(`   waitForPaneText(t, m, sessID, "enter to confirm")`) {
		t.Error("a quoted lowercase legend reads as waiting after the load")
	}
}
