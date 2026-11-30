package mcpreg

import (
	"strings"
	"testing"
)

// The report rule must not read as a turn-end step of its own: models obeyed
// "End each turn with" by spending a whole model call on the report. Both
// launches that carry it say to batch it and to skip a repeat.
func TestReportStatusRuleBatchesAndSkipsRepeats(t *testing.T) {
	for name, text := range map[string]string{"claude": claudeSteering, "pi": PiSteering(false)} {
		for _, want := range []string{
			"report_status",
			"same parallel batch as the turn's last other tool call",
			"Skip it when the state and note are unchanged since your last report",
			"new work clears a done",
			"done only when its outcome is verified",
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
