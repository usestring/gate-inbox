package piproposals

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/pigate"
)

func TestExportLabelsEachBlockByWhatTheUserDidNext(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	old, young := now.Add(-48*time.Hour), now.Add(-time.Hour)
	block := func(id, decision string, at time.Time) pigate.BlockEvent {
		return pigate.BlockEvent{
			Event: pigate.EventBlock, ID: id, At: at, Session: "s1", Tool: "bash",
			Args: map[string]any{"command": "cat /home/u/notes.txt", "n": 3.0}, Repo: "widget",
			Decision: decision, Layer: "rule", Reason: "reads /home/u",
			Brief: "summarize /home/u/notes.txt", Recent: []string{"look in /home/u"},
		}
	}
	choice := func(id, c string) pigate.BlockEvent {
		return pigate.BlockEvent{Event: pigate.EventChoice, ID: id, Session: "s1", Choice: c}
	}
	ran := func(id string) pigate.BlockEvent {
		return pigate.BlockEvent{Event: pigate.EventRan, ID: id, Session: "s1"}
	}
	events := []pigate.BlockEvent{
		block("yes", pigate.Ask, young), choice("yes", pigate.ChoiceYes),
		block("always", pigate.Ask, young), choice("always", pigate.ChoiceAlways),
		block("no", pigate.Ask, young), choice("no", pigate.ChoiceNo),
		block("cancel", pigate.Ask, young), choice("cancel", pigate.ChoiceCancel),
		block("unanswered", pigate.Ask, old),
		block("ran", pigate.Deny, young), ran("ran"),
		block("settling", pigate.Deny, young),
		block("upheld", pigate.Deny, old),
		block("upheld", pigate.Deny, old), // a block logged twice is one case
		// The same id in another session is another block.
		{Event: pigate.EventChoice, ID: "upheld", Session: "s2", Choice: pigate.ChoiceYes},
		// The last answer stands.
		block("changed", pigate.Ask, young), choice("changed", pigate.ChoiceNo), choice("changed", pigate.ChoiceYes),
	}
	set, counts := Export(events, "/home/u", now, DefaultSettle)

	want := map[string][2]string{
		"yes":     {LabelOverruled, pigate.ChoiceYes},
		"always":  {LabelOverruled, pigate.ChoiceAlways},
		"no":      {LabelUpheld, pigate.ChoiceNo},
		"ran":     {LabelOverruled, pigate.EventRan},
		"upheld":  {LabelUpheld, OutcomeNeverRan},
		"changed": {LabelOverruled, pigate.ChoiceYes},
	}
	if len(set.Calls) != len(want) || set.About == "" {
		t.Fatalf("cases = %+v", set.Calls)
	}
	for _, c := range set.Calls {
		if w, ok := want[c.ID]; !ok || c.Label != w[0] || c.Outcome != w[1] {
			t.Errorf("%s: %s/%s, want %v", c.ID, c.Label, c.Outcome, w)
		}
	}
	if counts != (ExportCounts{Cases: len(want), Cancelled: 1, Unanswered: 1, Settling: 1}) {
		t.Fatalf("counts = %+v", counts)
	}

	c := set.Calls[0]
	if c.Args["command"] != "cat ~/notes.txt" || c.Args["n"] != 3.0 || c.Brief != "summarize ~/notes.txt" ||
		c.Recent[0] != "look in ~" || c.GateReason != "reads ~" || c.GateDecision != pigate.Ask || c.GateLayer != "rule" || c.Repo != "widget" {
		t.Fatalf("case = %+v", c)
	}
}

func TestExportOfAnEmptyLogHasNoCalls(t *testing.T) {
	set, counts := Export(nil, "", time.Now(), DefaultSettle)
	if set.Calls == nil || len(set.Calls) != 0 || counts != (ExportCounts{}) {
		t.Fatalf("set = %+v, counts = %+v", set, counts)
	}
}
