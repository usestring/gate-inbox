package mcpreg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// The report rule must not read as a turn-end step of its own: models obeyed
// "End each turn with" by spending a whole model call on the report. Both
// launches that carry it say to batch it, never to send it alone, and to skip
// a repeat.
func TestReportStatusRuleBatchesAndSkipsRepeats(t *testing.T) {
	for name, text := range map[string]string{"claude": claudeSteeringFor(true), "pi": PiSteering(false, true)} {
		for _, want := range []string{
			"report_status",
			"only when the objective's state or note changes",
			"same batch as the turn's last other tool call, never as a call of its own",
			"new work clears a done",
			"done only once the whole outcome is verified",
			"working only if you will resume on your own",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s steering lacks %q", name, want)
			}
		}
		if strings.Contains(text, "End each turn") {
			t.Errorf("%s steering still asks for a turn-end report step", name)
		}
	}
}

// A board with the finish check off reads no report, so neither launch asks
// for one or names the tool, which its server does not list either; the rest
// of the steering is unchanged.
func TestSteeringNamesReportStatusOnlyWhenTheBoardReadsIt(t *testing.T) {
	for _, askRename := range []bool{false, true} {
		off, on := PiSteering(askRename, false), PiSteering(askRename, true)
		if strings.Contains(off, "report_status") {
			t.Errorf("PiSteering(%v, false) names report_status:\n%s", askRename, off)
		}
		if strings.Replace(on, "\n"+reportStatusRule, "", 1) != off {
			t.Errorf("PiSteering(%v) differs by more than the rule:\non:\n%s\noff:\n%s", askRename, on, off)
		}
	}
	if off := claudeSteeringFor(false); strings.Contains(off, "report_status") || off != claudeSteering {
		t.Errorf("claude steering with the check off = %q, want only %q", off, claudeSteering)
	}
	if on := claudeSteeringFor(true); on != claudeSteering+reportStatusRule {
		t.Errorf("claude steering with the check on = %q", on)
	}
}

// The claude launch writes the steering its board's setting calls for, under
// a name stamped with that content, so a board that turns the check on or off
// starts the next session on the other file rather than rewriting one a
// running session reads.
func TestApplyClaudeSteersByTheFinishCheck(t *testing.T) {
	dir := t.TempDir()
	for _, reportStatus := range []bool{false, true} {
		command, err := ApplyProfile("claude", "/opt/bin/gate-inbox", dir, "claude", map[string]string{hooks.EnvSessionID: "abcd1234"}, "", ProfileCore, "", false, reportStatus)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, hooks.GeneratedName(claudeSteeringFile, []byte(claudeSteeringFor(reportStatus))))
		if !strings.Contains(command, path) {
			t.Fatalf("reportStatus %v: command = %q, want the steering file %s", reportStatus, command, path)
		}
		appended, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(appended), "report_status"); got != reportStatus {
			t.Errorf("reportStatus %v: appended steering names report_status: %v\n%s", reportStatus, got, appended)
		}
	}
}
