package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
)

// hiddenRequest is a latest request whose middle, the part an excerpt drops,
// asks for work the agent's reply never mentions.
func hiddenRequest() (request, hidden string) {
	hidden = "Also rotate the staging key and confirm the old one is revoked."
	filler := strings.Repeat("Context about the dashboard layout and its panels. ", 40)
	request = "Deploy the new dashboard to staging. " + filler + hidden + " " + filler + "Report back when it is live."
	return request, hidden
}

func TestJevFinishExcerptKeepsStartAndEnd(t *testing.T) {
	if got, cut := jevFinishExcerpt("  short request  ", 100); got != "short request" || cut {
		t.Fatalf("short text = %q, cut = %v", got, cut)
	}
	text := "START " + strings.Repeat("m", 5000) + " END"
	got, cut := jevFinishExcerpt(text, 1500)
	if !cut || utf8.RuneCountInString(got) > 1500 {
		t.Fatalf("cut = %v, length = %d, want at most 1500", cut, utf8.RuneCountInString(got))
	}
	if !strings.HasPrefix(got, "START ") || !strings.HasSuffix(got, " END") {
		t.Fatalf("excerpt lost its start or end: %q…%q", got[:10], got[len(got)-10:])
	}
	marker := got[strings.Index(got, "\n[…") : strings.LastIndex(got, "…]\n")+len("…]\n")]
	omitted := utf8.RuneCountInString(text) - (utf8.RuneCountInString(got) - utf8.RuneCountInString(marker))
	if marker != fmt.Sprintf(jevFinishOmitted, omitted) {
		t.Fatalf("marker %q does not name the %d characters omitted", marker, omitted)
	}
}

// A cut that falls inside a multibyte character must not split it.
func TestJevFinishExcerptCutsOnCharacterBoundaries(t *testing.T) {
	for _, unit := range []string{"é", "日本", "👩‍💻", "a😀"} {
		text := strings.Repeat(unit, 3000)
		got, cut := jevFinishExcerpt(text, 1500)
		if !cut || !utf8.ValidString(got) || utf8.RuneCountInString(got) > 1500 {
			t.Fatalf("%q: cut = %v, valid = %v, length = %d", unit, cut, utf8.ValidString(got), utf8.RuneCountInString(got))
		}
		marker := strings.Index(got, "\n[…")
		head, tail := got[:marker], got[strings.LastIndex(got, "…]\n")+len("…]\n"):]
		if !strings.HasPrefix(text, head) || !strings.HasSuffix(text, tail) || head == "" || tail == "" {
			t.Fatalf("%q: excerpt is not the text's own start and end", unit)
		}
	}
	// Through the evidence builder too, for an opening and a latest request.
	opening := strings.Repeat("日", jevFinishOpeningChars+7)
	request := strings.Repeat("é", jevFinishMessageChars+3)
	evidence := jevFinishEvidence(opening, []search.Message{
		{Role: "user", Text: opening},
		{Role: "assistant", Text: "Started."},
		{Role: "user", Text: request},
		{Role: "assistant", Text: "Done."},
	}, jevFinishMessages, jevFinishMessageChars)
	if !evidence.excerpted || !utf8.ValidString(evidence.InitialRequest) || utf8.RuneCountInString(evidence.InitialRequest) > jevFinishOpeningChars {
		t.Fatalf("opening excerpt: excerpted = %v, length = %d", evidence.excerpted, utf8.RuneCountInString(evidence.InitialRequest))
	}
	last := evidence.Messages[len(evidence.Messages)-2]
	if !utf8.ValidString(last.Text) || utf8.RuneCountInString(last.Text) > jevFinishMessageChars || !strings.Contains(last.Text, "omitted by Gate Inbox") {
		t.Fatalf("request excerpt = %q", last.Text)
	}
}

// A latest request too long to read whole used to leave the rest unchecked.
// It is checked now, as an excerpt marked as such, and a request hidden in
// the omitted middle cannot be read as done.
func TestJevFinishChecksALongRequestButNeverCallsItDone(t *testing.T) {
	request, hidden := hiddenRequest()
	messages := []search.Message{
		{Role: "user", Text: "Ship the dashboard work"},
		{Role: "assistant", Text: "On it."},
		{Role: "user", Text: request},
		{Role: "assistant", Text: "The new dashboard is live on staging."},
	}
	evidence := jevFinishEvidence("Ship the dashboard work", messages, jevFinishMessages, jevFinishMessageChars)
	if evidence.InitialRequest == "" || len(evidence.Messages) == 0 {
		t.Fatal("a long latest request left the rest unchecked")
	}
	if !evidence.excerpted {
		t.Fatal("an excerpt was not marked excerpted")
	}
	sent := evidence.Messages[len(evidence.Messages)-2].Text
	if strings.Contains(sent, hidden) || !strings.HasPrefix(sent, "Deploy the new dashboard") ||
		!strings.HasSuffix(sent, "Report back when it is live.") || !strings.Contains(sent, "omitted by Gate Inbox") {
		t.Fatalf("request sent as %q", sent)
	}

	// The classifier, not having seen the middle, reads it finished.
	finished := jevFinishVerdict{SameGoal: 0.99, Finished: 0.99, NeedsUser: 0.01}
	if got := finished.decide(evidence, jevFinishBandHigh); got == jevFinishDone {
		t.Fatal("an excerpt was called done")
	}
	if got := finished.closeoutTier(evidence); got != closeoutLeave {
		t.Fatalf("close-out tier = %v, want leave: the omitted part may still be open", got)
	}
	whole := evidence
	whole.excerpted = false
	if whole.Messages = append([]suggestMessage(nil), evidence.Messages...); finished.decide(whole, jevFinishBandHigh) != jevFinishDone ||
		finished.closeoutTier(whole) != closeoutComplete {
		t.Fatal("the same verdict on whole evidence should still read done")
	}
	noChrome := jevFinishVerdict{SameGoal: 0.99, Finished: 0.05, MissingChrome: 0.97}
	if got := noChrome.decide(evidence, jevFinishBandHigh); got != jevFinishNone {
		t.Fatalf("excerpt decide = %v, want no Chrome relaunch", got)
	}
	// The prompts that do not rest on completion still go out.
	for want, verdict := range map[closeoutTier]jevFinishVerdict{
		closeoutAsk:   {SameGoal: 0.99, Finished: 0.05, NeedsUser: 0.95},
		closeoutNudge: {SameGoal: 0.99, Finished: 0.05, NeedsUser: 0.05},
	} {
		if got := verdict.closeoutTier(evidence); got != want {
			t.Fatalf("excerpt tier = %v, want %v", got, want)
		}
	}
	// A rest after a Gate Inbox prompt is still left alone.
	prompted := evidence
	prompted.Messages = append(append([]suggestMessage(nil), evidence.Messages[:len(evidence.Messages)-2]...),
		suggestMessage{Role: "user", Text: closeoutPrompt}, suggestMessage{Role: "assistant", Text: "All done."})
	if got := finished.closeoutTier(prompted); got != closeoutLeave {
		t.Fatalf("prompted excerpt tier = %v, want leave", got)
	}
}

func TestJevFinishExcerptVerdictOnTheBoard(t *testing.T) {
	request, _ := hiddenRequest()
	evidence := jevFinishEvidence("Ship the dashboard work", []search.Message{
		{Role: "user", Text: "Ship the dashboard work"},
		{Role: "assistant", Text: "On it."},
		{Role: "user", Text: request},
		{Role: "assistant", Text: "The new dashboard is live on staging."},
	}, jevFinishMessages, jevFinishMessageChars)
	finished := jevFinishVerdict{SameGoal: 0.99, Finished: 0.99, MissingChrome: 0.01, NeedsUser: 0.01}
	for _, closeout := range []bool{false, true} {
		t.Run(fmt.Sprintf("closeout=%v", closeout), func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "excerpt", t.TempDir(), "")
			m.jevFinishCheck = true
			m.cfg.FinishCheck.Closeout = new(closeout)
			m.sessions[0].Status = status.Finished
			m.sessions[0].LastStatusAt = time.Now()
			sess := m.sessions[0]
			cmd := m.applyJevFinish(jevFinishResultMsg{id: sess.ID, identity: jevFinishIdentity(sess), ok: true,
				input: evidence, verdict: finished})
			if strings.Contains(m.errBar.text, "looks complete") || strings.Contains(m.errBar.text, "is done") {
				t.Fatalf("status bar = %q, want no done notice for an excerpt", m.errBar.text)
			}
			if cmd != nil || strings.Contains(m.errBar.text, "close-out") {
				t.Fatalf("sent = %v, status bar = %q, want the session left alone", cmd != nil, m.errBar.text)
			}
		})
	}
}

// The finished question warns the classifier about an excerpt, and only then:
// whole evidence keeps the question its thresholds were measured on.
func TestJevFinishAsksAboutAnExcerptOnlyWhenThereIsOne(t *testing.T) {
	var questions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Questions map[string]map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		q, _ := json.Marshal(body.Questions["finished"])
		questions = append(questions, string(q))
		_, _ = w.Write([]byte(`{"model":"` + jevModel + `","answers":{"same_goal":{"type":"noul","noul":0.9},"finished":{"type":"noul","noul":0.9},"missing_chrome":{"type":"noul","noul":0.1},"needs_user":{"type":"noul","noul":0.1}}}`))
	}))
	defer server.Close()
	whole := jevFinishInput{InitialRequest: "Fix the test", Messages: []suggestMessage{{Role: "assistant", Text: "Fixed."}}}
	excerpt := whole
	excerpt.excerpted = true
	for _, input := range []jevFinishInput{whole, excerpt} {
		if _, ok := askJevFinish(context.Background(), classifier.JEV, server.Client(), server.URL, "key", input); !ok {
			t.Fatal("no verdict")
		}
		if _, ok := askCloseout(context.Background(), classifier.JEV, server.Client(), server.URL, "key", input); !ok {
			t.Fatal("no close-out verdict")
		}
	}
	note, _ := json.Marshal(jevFinishExcerptedNote)
	note = note[1 : len(note)-1]
	for i, q := range questions {
		if want := i >= 2; strings.Contains(q, string(note)) != want {
			t.Fatalf("call %d: excerpt note present = %v, want %v", i, !want, want)
		}
	}
	if len(questions) != 4 {
		t.Fatalf("calls = %d", len(questions))
	}
}

// A long latest request pushed out of the turn window by assistant updates
// is still carried, as its excerpt.
func TestJevFinishKeepsALongRequestOutsideTheWindow(t *testing.T) {
	request, _ := hiddenRequest()
	messages := []search.Message{
		{Role: "user", Text: "Ship the dashboard work"},
		{Role: "assistant", Text: "On it."},
		{Role: "user", Text: request},
	}
	for i := range jevFinishMessages + 2 {
		messages = append(messages, search.Message{Role: "assistant", Text: fmt.Sprintf("Update %d", i)})
	}
	evidence := jevFinishEvidence("Ship the dashboard work", messages, jevFinishMessages, jevFinishMessageChars)
	if len(evidence.Messages) != jevFinishMessages || !evidence.excerpted || evidence.Messages[0].Role != "user" ||
		!strings.HasPrefix(evidence.Messages[0].Text, "Deploy the new dashboard") || !strings.Contains(evidence.Messages[0].Text, "omitted by Gate Inbox") {
		t.Fatalf("evidence = %+v", evidence)
	}
}
