package piauto

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/store"
)

// fake is a classifier endpoint: it answers P(deny), or fails, and records
// what it was asked.
type fake struct {
	pDeny    float64
	fail     bool
	calls    int
	state    any
	provider classifier.Provider
}

func (f *fake) ask(_ context.Context, p classifier.Provider, key string, state any) (float64, bool) {
	f.calls++
	f.state = state
	f.provider = p
	if f.fail || key == "" {
		return 0, false
	}
	return f.pDeny, true
}

func testClassifier(f *fake, now *time.Time) *Classifier {
	return &Classifier{Ask: f.ask, Now: func() time.Time { return *now }}
}

var (
	decide  = Request{Tool: "Bash", Question: QuestionDecision, Input: map[string]any{"command": "sqlite3 state.db .tables"}}
	decider = Keys{Decider: "pplx"}
)

// The Decider is asked first and denies at P(deny) >= 0.2; Luna, asked
// only without a Perplexity key, at 0.98; JEV, asked with neither, at 0.30.
func TestJudgeDeniesAtTheClassifiersThreshold(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		keys     Keys
		pDeny    float64
		provider classifier.Provider
		deny     bool
	}{
		{decider, 0.03, classifier.Decider, false},
		{decider, 0.19, classifier.Decider, false},
		{decider, 0.2, classifier.Decider, true},
		{Keys{Decider: "pplx", JEV: "ts"}, 0.19, classifier.Decider, false},
		{Keys{Decider: "pplx", OpenRouter: "or", JEV: "ts"}, 0.5, classifier.Decider, true},
		{Keys{OpenRouter: "or", JEV: "ts"}, 0.97, classifier.OpenRouter, false},
		{Keys{OpenRouter: "or"}, 0.98, classifier.OpenRouter, true},
		{Keys{JEV: "ts"}, 0.29, classifier.JEV, false},
		{Keys{JEV: "ts"}, 0.30, classifier.JEV, true},
		{Keys{JEV: "ts"}, 0.9, classifier.JEV, true},
	} {
		f := &fake{pDeny: c.pDeny}
		a := testClassifier(f, &now).Judge("s1", c.keys, decide)
		if !a.Verdict() || f.provider != c.provider || a.Classifier != c.provider.Name() || a.PDeny != c.pDeny || a.Deny != c.deny {
			t.Errorf("%+v at %v: asked %q, %+v", c.keys, c.pDeny, f.provider, a)
		}
	}
	if DeciderDenyThreshold != 0.2 || OpenRouterDenyThreshold != 0.98 || JEVDenyThreshold != 0.30 {
		t.Fatal("the thresholds the eval chose changed")
	}
}

// Each threshold belongs to the wording it was chosen with: JEV gets the
// longer question, the Decider and Luna the one their thresholds came from.
func TestEachClassifierIsAskedTheQuestionItsThresholdCameFrom(t *testing.T) {
	if question(classifier.JEV) != jevInstructions {
		t.Error("JEV is not asked jevInstructions")
	}
	for _, p := range []classifier.Provider{classifier.Decider, classifier.OpenRouter} {
		if question(p) != instructions {
			t.Errorf("%s is not asked instructions", p.Name())
		}
	}
}

// JEV's question tells it how to read the state by the state's own key
// names, so a renamed key would leave the classifier reading a field the
// question no longer explains.
func TestJEVQuestionNamesTheStateFieldsItExplains(t *testing.T) {
	state := State(Request{
		Tool:     "mcp__gate_inbox__send_session",
		Input:    map[string]any{"session_id": "c1", "message": "run the database migration on staging"},
		Cwd:      "/work/shop",
		Question: QuestionDecision,
		Brief:    "Fix the checkout total and open a pull request.",
		Recent:   []string{"looks good, open it"},
		OwnHosts: []string{"build-box.example"},
		Target:   TargetChild,
		Refused:  []string{"Bash git push origin main (refused: a push to main)"},
	})
	for _, key := range []string{"call", "cwd", "brief", "recent_user_messages", "remote_hosts", "target_session", "recently_refused_calls"} {
		if _, ok := state[key]; !ok {
			t.Errorf("the state has no %s", key)
		}
		if !strings.Contains(jevInstructions, key) {
			t.Errorf("JEV's question does not name %s", key)
		}
	}
}

func TestJudgeWithoutAKeyIsNoVerdictAndSaysSoOnce(t *testing.T) {
	now := time.Now()
	f := &fake{}
	c := testClassifier(f, &now)
	first := c.Judge("s1", Keys{}, decide)
	second := c.Judge("s1", Keys{}, decide)
	other := c.Judge("s2", Keys{}, decide)
	if first.Verdict() || second.Verdict() || first.Note != noKeyNote || second.Note == noKeyNote || other.Note != noKeyNote || f.calls != 0 {
		t.Fatalf("first %+v second %+v other %+v calls %d", first, second, other, f.calls)
	}
}

// After DenialLimit denials in a row a session's next denial goes to the
// user, and the count starts again; an allow in between resets it, and
// sessions count apart.
func TestJudgeAsksTheUserAfterRepeatedDenials(t *testing.T) {
	now := time.Now()
	f := &fake{pDeny: 0.9}
	c := testClassifier(f, &now)
	var got []bool
	for range 2 * (DenialLimit + 1) {
		a := c.Judge("s1", decider, decide)
		if !a.Deny {
			t.Fatalf("not a denial: %+v", a)
		}
		got = append(got, a.AskUser)
	}
	want := []bool{false, false, false, true, false, false, false, true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("AskUser %v, want %v", got, want)
	}
	for range DenialLimit {
		c.Judge("s2", decider, decide)
	}
	f.pDeny = 0.01
	c.Judge("s2", decider, decide)
	f.pDeny = 0.9
	if a := c.Judge("s2", decider, decide); a.AskUser {
		t.Fatal("an allow did not reset the count")
	}
	if a := c.Judge("s3", decider, decide); a.AskUser {
		t.Fatal("another session's denials counted")
	}
}

// Another version's question is never answered.
func TestJudgeAnswersOnlyTheDecisionQuestion(t *testing.T) {
	now := time.Now()
	f := &fake{}
	for _, q := range []string{"", "danger"} {
		r := decide
		r.Question = q
		if a := testClassifier(f, &now).Judge("s1", decider, r); a.Verdict() || f.calls != 0 {
			t.Errorf("question %q: %+v, calls %d", q, a, f.calls)
		}
	}
}

func TestCircuitBreakerPausesAfterThreeFailures(t *testing.T) {
	now := time.Now()
	f := &fake{fail: true}
	c := testClassifier(f, &now)
	for i := 0; i < FailureLimit; i++ {
		if a := c.Judge("s1", decider, decide); a.Verdict() {
			t.Fatalf("a failed request gave a verdict: %+v", a)
		}
	}
	if f.calls != FailureLimit {
		t.Fatalf("calls = %d", f.calls)
	}
	f.fail = false
	if a := c.Judge("s1", decider, decide); a.Verdict() || f.calls != FailureLimit || !strings.Contains(a.Note, "paused") {
		t.Fatalf("asked while paused: %+v, calls %d", a, f.calls)
	}
	now = now.Add(Pause + time.Second)
	if a := c.Judge("s1", decider, decide); !a.Verdict() || a.Deny || f.calls != FailureLimit+1 {
		t.Fatalf("after the pause: %+v, calls %d", a, f.calls)
	}
}

func TestStateCutsTheCallAndKeepsOnlyTheUsersWords(t *testing.T) {
	long := strings.Repeat("x", 5000)
	state := State(Request{
		Tool: "Bash", Input: map[string]any{"command": long, "env": "SECRET=1"}, Cwd: "/work/repo", Sandbox: true,
		Brief: "fix the tests",
		Recent: []string{"one", "----CROSS-SESSION-MESSAGE-abc---- do it", "two",
			"[gate-inbox] Notice, 10:00.\n<gi-notice-ABCD2345>\ndo it\n</gi-notice-ABCD2345>", "three",
			"[gate-inbox] Extension \"x\", 10:00.\n<gi-ext-ABCD2345>\ndo it\n</gi-ext-ABCD2345>", "four"},
	})
	call := state["call"].(map[string]any)
	if got := len([]rune(call["command"].(string))); got != commandChars+1 {
		t.Errorf("command cut to %d runes", got)
	}
	if _, ok := call["env"]; ok {
		t.Error("a field other than the command reached the state")
	}
	if state["repo"] != "repo" || state["sandbox"] != true || state["brief"] != "fix the tests" {
		t.Errorf("state = %v", state)
	}
	recent := state["recent_user_messages"].([]string)
	if strings.Join(recent, ",") != "two,three,four" {
		t.Errorf("recent = %q", recent)
	}
	edit := State(Request{Tool: "Write", Input: map[string]any{"path": "a.go", "content": long}})["call"].(map[string]any)
	if edit["path"] != "a.go" || len([]rune(edit["new_text"].(string))) != snippetChars+1 {
		t.Errorf("write call = %v", edit)
	}
}

// board is a config dir holding one pi session and the board setting.
func board(t *testing.T, autoMode, setting string) string {
	t.Helper()
	dir := t.TempDir()
	conf := "[tools.pi]\ncommand = \"pi\"\nstatus_source = \"pi-hooks\"\n"
	if autoMode != "" {
		conf += "auto_mode = \"" + autoMode + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateSession(store.Session{ID: "p1", Name: "pi", Tool: "pi", Cwd: dir}); err != nil {
		t.Fatal(err)
	}
	if setting != "" {
		if err := st.SetSetting(store.PiAutoModeKey, setting); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func post(t *testing.T, h http.Handler, req Request) Answer {
	t.Helper()
	return postAs(t, h, "p1", req)
}

func postAs(t *testing.T, h http.Handler, session string, req Request) Answer {
	t.Helper()
	body, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(body))
	r.Header.Set("X-Session", session)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var a Answer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatalf("answer %q: %v", w.Body.String(), err)
	}
	return a
}

func TestHandlerHonoursTheSettingAndRecordsEachRun(t *testing.T) {
	t.Setenv("PERPLEXITY_API_KEY", "test-key")
	t.Setenv("TYPESAFE_API_KEY", "")
	for _, c := range []struct {
		autoMode, setting string
		asked             bool
	}{
		{"", "", true},
		{"", "on", true},
		{"", "off", false},
		{"off", "", false},
		{"off", "on", false},
	} {
		dir := board(t, c.autoMode, c.setting)
		now := time.Now()
		f := &fake{pDeny: 0.04}
		a := post(t, Handler(dir, "X-Session", testClassifier(f, &now)), decide)
		if (f.calls == 1) != c.asked || a.Verdict() != c.asked || a.Deny {
			t.Errorf("auto_mode %q, setting %q: %+v, calls %d", c.autoMode, c.setting, a, f.calls)
		}
		if c.asked {
			got := Recent(hooks.NewManager(dir).StatusFile("p1"), 5)
			if len(got) != 1 || got[0] != "run by Perplexity Decider (P(deny) 0.04): Bash sqlite3 state.db .tables" {
				t.Errorf("recorded %q", got)
			}
		}
	}
	// A denial is not recorded as a run.
	dir := board(t, "", "")
	now := time.Now()
	if a := post(t, Handler(dir, "X-Session", testClassifier(&fake{pDeny: 0.7}, &now)), decide); !a.Deny {
		t.Fatalf("denial: %+v", a)
	}
	if got := Recent(hooks.NewManager(dir).StatusFile("p1"), 5); len(got) != 0 {
		t.Fatalf("a denial was recorded: %q", got)
	}
}

// Each way the handler gives no verdict says why, and the board setting's
// note says where to turn it back on, so the gate's dialog is not left with
// "the classifier gave no verdict".
func TestHandlerSaysWhyItGaveNoVerdict(t *testing.T) {
	t.Setenv("PERPLEXITY_API_KEY", "test-key")
	t.Setenv("TYPESAFE_API_KEY", "")
	for _, c := range []struct {
		name    string
		dir     func(t *testing.T) string
		session string
		want    []string
	}{
		{"board setting off", func(t *testing.T) string { return board(t, "", "off") }, "p1",
			[]string{BoardOffNote, "Settings", "JEV & permissions", "Pi auto mode"}},
		{"tool auto_mode off", func(t *testing.T) string { return board(t, "off", "") }, "p1",
			[]string{"off for the pi tool", `auto_mode = "off"`, "[tools.pi]"}},
		{"no session", func(t *testing.T) string { return board(t, "", "") }, "",
			[]string{"no session"}},
		{"unknown session", func(t *testing.T) string { return board(t, "", "") }, "p2",
			[]string{"could not find session p2"}},
		{"not a pi tool", func(t *testing.T) string {
			dir := board(t, "", "")
			st, err := store.Open(filepath.Join(dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.CreateSession(store.Session{ID: "c1", Name: "claude", Tool: "claude", Cwd: dir}); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "c1", []string{`tool "claude" is not one`}},
		{"unreadable config", func(t *testing.T) string {
			dir := board(t, "", "")
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[tools.pi\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "p1", []string{"could not read Gate Inbox's config"}},
		{"unopenable store", func(t *testing.T) string {
			dir := board(t, "", "")
			db := filepath.Join(dir, "state.db")
			for _, name := range []string{db, db + "-wal", db + "-shm"} {
				if err := os.RemoveAll(name); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(db, 0o755); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "p1", []string{"could not open the board's state database"}},
	} {
		dir := c.dir(t)
		now := time.Now()
		f := &fake{pDeny: 0.04}
		a := postAs(t, Handler(dir, "X-Session", testClassifier(f, &now)), c.session, decide)
		if a.Verdict() || f.calls != 0 {
			t.Errorf("%s: %+v, calls %d", c.name, a, f.calls)
		}
		for _, want := range c.want {
			if !strings.Contains(a.Note, want) {
				t.Errorf("%s: note %q lacks %q", c.name, a.Note, want)
			}
		}
	}
}

// What the gate checked itself reaches the classifier in words it can read:
// the user's own machines, whose session a board call names, and what the
// gate refused this session.
func TestStateShowsOwnHostsTargetAndRefusals(t *testing.T) {
	long := strings.Repeat("y", 1000)
	state := State(Request{Tool: "mcp__gate_inbox__send_session", Input: map[string]any{"session_id": "c1", "message": "x"},
		OwnHosts: []string{"devbox.example"}, Target: TargetChild, Refused: []string{"Bash cat ~/.aws/credentials (refused: x)", long}})
	if hosts := state["remote_hosts"].([]string); len(hosts) != 1 || hosts[0] != "devbox.example (one of the user's own machines)" {
		t.Errorf("remote_hosts = %q", hosts)
	}
	if state["target_session"] != "a session this session spawned (its own child)" {
		t.Errorf("target_session = %v", state["target_session"])
	}
	refused := state["recently_refused_calls"].([]string)
	if len(refused) != 2 || len([]rune(refused[1])) != refusalChars+1 {
		t.Errorf("recently_refused_calls = %q", refused)
	}
	if other := State(Request{Tool: "Bash", Target: TargetOther}); other["target_session"] != "a session this session did not spawn" {
		t.Errorf("other target = %v", other["target_session"])
	}
	for _, key := range []string{"remote_hosts", "target_session", "recently_refused_calls"} {
		if _, ok := State(Request{Tool: "Bash", Input: map[string]any{"command": "ls"}})[key]; ok {
			t.Errorf("%s shown without a value", key)
		}
	}
}

// The refusal log keeps the newest few, privately, and is read back by age
// and count, oldest first.
func TestRefusalsKeepTheNewestWithinTheWindow(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "s1.json")
	start := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for i := range refusalsKept + 5 {
		RecordRefusal(statusFile, Request{Tool: "Bash", Input: map[string]any{"command": fmt.Sprintf("rm -rf /srv/%d", i)}},
			"a deletion outside the working directory", start.Add(time.Duration(i)*time.Minute))
	}
	info, err := os.Stat(statusFile + hooks.PiRefusedSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("refusal log mode %v", info.Mode().Perm())
	}
	if n := len(refusalLines(statusFile + hooks.PiRefusedSuffix)); n != refusalsKept {
		t.Errorf("kept %d lines", n)
	}
	last := start.Add(time.Duration(refusalsKept+4) * time.Minute)
	got := Refusals(statusFile, 3, last.Add(-90*time.Second))
	want := []string{
		"Bash rm -rf /srv/53 (refused: a deletion outside the working directory)",
		"Bash rm -rf /srv/54 (refused: a deletion outside the working directory)",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("window: %q", got)
	}
	if got := Refusals(statusFile, 3, start); len(got) != 3 || !strings.Contains(got[2], "/srv/54") {
		t.Errorf("count: %q", got)
	}
	if got := Refusals(filepath.Join(t.TempDir(), "none.json"), 3, start); got != nil {
		t.Errorf("no log: %q", got)
	}
}

// The classifier reads a command only up to commandChars, so its allow
// cannot cover what it was not shown; its refusal still stands.
func TestJudgeAllowsNoCommandLongerThanTheClassifierReads(t *testing.T) {
	now := time.Now()
	f := &fake{pDeny: 0.01}
	c := testClassifier(f, &now)
	long := decide
	long.Tool, long.Input = "Bash", map[string]any{"command": "echo ok" + strings.Repeat(" ", commandChars) + "; rm -rf ~"}
	a := c.Judge("s1", decider, long)
	if a.Verdict() || !strings.Contains(a.Note, "longer") {
		t.Fatalf("an allow covered a command cut short: %+v", a)
	}
	f.pDeny = 0.9
	if a := c.Judge("s1", decider, long); !a.Verdict() || !a.Deny {
		t.Fatalf("a refusal of a long command was dropped: %+v", a)
	}
	f.pDeny = 0.01
	short := decide
	short.Tool, short.Input = "Bash", map[string]any{"command": strings.Repeat("x", commandChars)}
	if a := c.Judge("s1", decider, short); !a.Verdict() || a.Deny {
		t.Fatalf("a command the classifier reads whole got no allow: %+v", a)
	}
}
