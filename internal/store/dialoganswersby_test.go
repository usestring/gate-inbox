package store

import (
	"testing"
	"time"
)

func TestAnsweredByCountsOnlyThatSessionsKeysSinceTheRelay(t *testing.T) {
	st := newTestStore(t)
	relayed := time.Now()
	record := func(by string, at time.Time, state AnswerState) {
		t.Helper()
		id, err := st.RecordAnswer(DialogAnswer{TargetSession: "child001", QuestionHash: by + at.String(),
			Answer: "Yes", BySession: by, Mode: AnswerByAgent, CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.MarkAnswer(id, state); err != nil {
			t.Fatal(err)
		}
	}
	record("parent01", relayed.Add(-time.Minute), AnswerKeyed) // an earlier dialog
	record("parent01", relayed.Add(time.Second), AnswerReleased)
	record("other001", relayed.Add(time.Second), AnswerKeyed)
	if got, err := st.AnsweredBy("child001", "parent01", relayed); err != nil || got {
		t.Fatalf("AnsweredBy = %v, %v; want false", got, err)
	}
	record("parent01", relayed.Add(2*time.Second), AnswerFailed)
	if got, err := st.AnsweredBy("child001", "parent01", relayed); err != nil || !got {
		t.Fatalf("AnsweredBy = %v, %v; want true", got, err)
	}
}
