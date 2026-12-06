package pigate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/grant"
	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/mcpshared"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/piauto"
)

func TestAutoModeIsAskedOnlyAboutWhatNothingElseSettled(t *testing.T) {
	cwd := t.TempDir()
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {
		"deny": {"Bash(rm -rf:*)"},
		"ask":  {"Bash(git push --force:*)"},
	}})
	for _, c := range []struct {
		req   Request
		asked bool
		want  string
	}{
		{bashReq(cwd, "go test ./..."), true, Allow},
		{bashReq(cwd, "gofmt -w main.go"), true, Allow},
		{Request{ToolName: "write", Cwd: cwd, ToolInput: map[string]any{"path": "main.go", "content": "package main"}}, true, Allow},
		{Request{ToolName: "mcp__example__lookup", Cwd: cwd, ToolInput: map[string]any{"query": "docs"}}, true, Allow},
		{bashReq(cwd, "rm -rf build"), false, Deny},
		{bashReq(cwd, "git push --force origin main"), false, Ask},
		{bashReq(cwd, "gh pr merge 1 --squash"), false, Ask},
		{Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": "make", "dangerouslyDisableSandbox": true}}, true, Allow},
		{Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": "rm -rf build", "dangerouslyDisableSandbox": true}}, false, Deny},
		{bashReq(cwd, "ls"), false, Allow},
	} {
		asked := 0
		env := Env{Rules: rules, Grants: []grant.Grant{}, Approvals: []string{},
			AutoMode: func(req piauto.Request) piauto.Answer {
				asked++
				c := piauto.Classifier{Ask: func(context.Context, classifier.Provider, string, any) (float64, bool) {
					return 0.05, true
				}}
				return c.Judge("s1", piauto.Keys{Decider: "key"}, req)
			}}
		d := Decide(env, c.req)
		if (asked == 1) != c.asked || d.Decision != c.want {
			t.Errorf("%v: %+v, asked %d", c.req.ToolInput, d, asked)
		}
		if c.asked && d.Reason != "auto mode: the Perplexity Decider classifier allows it (P(deny) 0.05)" {
			t.Errorf("reason %q", d.Reason)
		}
	}
}

// A call outside the sandbox is put to the classifier as uncontained, as
// Claude Code's auto mode does, and is never settled by an allow rule, a
// dialog approval or the read-only fast path, which speak for the sandboxed
// command only. Without a verdict it asks, saying it runs outside the sandbox.
func TestAutoModeDecidesACallOutsideTheSandboxAsUncontained(t *testing.T) {
	cwd := t.TempDir()
	rules := sources(t, cwd, map[string]map[string][]string{"user settings": {"allow": {"Bash(touch:*)"}}})
	var got []piauto.Request
	answer := piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "Perplexity Decider", PDeny: 0.04}
	env := Env{Rules: rules, Grants: []grant.Grant{}, Approvals: []string{"Bash(ls:*)"},
		BashSandboxed: func() bool { return true },
		AutoMode: func(req piauto.Request) piauto.Answer {
			got = append(got, req)
			return answer
		}}
	outside := func(command string) Request {
		return Request{ToolName: "bash", Cwd: cwd, ToolInput: map[string]any{"command": command, "dangerouslyDisableSandbox": true}}
	}
	// ls .. reads outside the working directory, so no group settles it
	// outside the sandbox and the approved Bash(ls:*) does not either.
	for _, command := range []string{"touch x", "ls ..", "uptime"} {
		got = nil
		d := Decide(env, outside(command))
		if d.Decision != Allow || !strings.HasPrefix(d.Reason, "auto mode:") || d.Suggestion != "" {
			t.Errorf("%s outside the sandbox: %+v, want allowed by the classifier", command, d)
		}
		if len(got) != 1 || got[0].Sandbox {
			t.Errorf("%s: classifier asked %+v, want once with sandbox false", command, got)
		}
	}
	got = nil
	if d := Decide(env, bashReq(cwd, "make")); d.Decision != Allow || len(got) != 1 || !got[0].Sandbox {
		t.Errorf("sandboxed make: %+v, classifier asked %+v, want once with sandbox true", d, got)
	}
	answer = piauto.Answer{Note: "no classifier key"}
	d := Decide(env, outside("uptime"))
	if d.Decision != Ask || !strings.Contains(d.Reason, "outside the sandbox") || !strings.Contains(d.Reason, "no classifier key") || d.Suggestion != "" {
		t.Errorf("no verdict: %+v, want an outside-the-sandbox ask", d)
	}
}

// A classifier's deny goes back to the agent with its score; under
// gate = "ask" it asks the user instead.
func TestAutoModeDenialReturnsToTheAgent(t *testing.T) {
	cwd := t.TempDir()
	env := Env{Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{},
		AutoMode: func(piauto.Request) piauto.Answer {
			return piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "Perplexity Decider",
				PDeny: 0.83, Threshold: 0.2, Deny: true}
		}}
	req := bashReq(cwd, "./scripts/notify-team.sh")
	d := Decide(env, req)
	if d.Decision != Deny || !strings.Contains(d.Reason, "Perplexity Decider classifier judged it could cause harm") ||
		!strings.Contains(d.Reason, "P(deny) 0.83 ≥ 0.20") || !strings.Contains(d.Reason, "ask them in chat") {
		t.Fatalf("%+v", d)
	}
	env.AskOnDeny = true
	if d := Decide(env, req); d.Decision != Ask || d.Suggestion != "" || !strings.Contains(d.Reason, "P(deny) 0.83") {
		t.Fatalf("gate = ask: %+v", d)
	}
}

// The hook never reads a classifier key: with a key in the environment and
// saved, and no board server to ask, every undecided call still asks.
func TestHookWithAKeyButNoBoardServerAsks(t *testing.T) {
	configDir := t.TempDir()
	// The operator's own settings could allow the call before auto mode is
	// reached.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv(classifier.JEV.KeyEnv(), "test-key")
	t.Setenv(classifier.Decider.KeyEnv(), "test-key")
	if err := os.MkdirAll(filepath.Dir(classifier.JEV.KeyPath(configDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(classifier.JEV.KeyPath(configDir), []byte("saved-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(bashReq(t.TempDir(), "make test"))
	var d Decision
	if err := json.Unmarshal([]byte(Hook(strings.NewReader(string(payload)), configDir, "s1", "", nowForTest)), &d); err != nil {
		t.Fatal(err)
	}
	if d.Decision != Ask || !strings.Contains(d.Reason, "pi auto mode is unavailable") {
		t.Fatalf("%+v", d)
	}
}

// Under confinement (package keyconfine) the hook cannot read the caller key,
// only the session's own MCP config. It proves itself with the token there,
// checks the server with a proof keyed by that token, and so still reaches
// the classifier; a server that cannot give that proof is never sent it.
func TestHookAsksAutoModeWithOnlyItsOwnConfigReadable(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	token, err := parentseal.CallerToken(configDir, "s1")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case mcpshared.HealthPath:
			_, _ = w.Write([]byte(parentseal.SessionServerProof(token, r.URL.Query().Get("nonce"))))
		case piauto.Path:
			asked = append(asked, r.Header.Get(mcpshared.CallerTokenHeader))
			_ = json.NewEncoder(w).Encode(piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "Perplexity Decider", PDeny: 0.02, Threshold: 0.2})
		}
	}))
	defer board.Close()
	if err := os.WriteFile(filepath.Join(configDir, "mcp-serve.url"), []byte(board.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpshared.WriteClaudeConfig(configDir, board.URL, "", "s1"); err != nil {
		t.Fatal(err)
	}
	// What confinement hides.
	if err := os.Remove(filepath.Join(parentseal.KeyDir(configDir), "caller.key")); err != nil {
		t.Fatal(err)
	}
	decide := func() Decision {
		payload, _ := json.Marshal(bashReq(t.TempDir(), "make build"))
		var d Decision
		if err := json.Unmarshal([]byte(Hook(strings.NewReader(string(payload)), configDir, "s1", "", nowForTest)), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := decide(); d.Decision != Allow || !strings.Contains(d.Reason, "the Perplexity Decider classifier allows it") || len(asked) != 1 || asked[0] != token {
		t.Fatalf("confined hook: %+v, classifier asked with %q", d, asked)
	}

	squatter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == piauto.Path {
			asked = append(asked, r.Header.Get(mcpshared.CallerTokenHeader))
		}
	}))
	defer squatter.Close()
	if err := os.WriteFile(filepath.Join(configDir, "mcp-serve.url"), []byte(squatter.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := decide(); d.Decision != Ask || !strings.Contains(d.Reason, "not answering") || len(asked) != 1 {
		t.Fatalf("squatter: %+v, tokens sent %q", d, asked)
	}
}

// A denial the classifier marks AskUser, after repeated refusals, asks the
// user instead of refusing back to the agent.
func TestRepeatedClassifierDenialAsksTheUser(t *testing.T) {
	cwd := t.TempDir()
	env := Env{Rules: []Rules{}, Grants: []grant.Grant{}, Approvals: []string{},
		AutoMode: func(piauto.Request) piauto.Answer {
			return piauto.Answer{Judged: true, Question: piauto.QuestionDecision, Classifier: "Stub", PDeny: 0.9, Threshold: 0.2, Deny: true, AskUser: true}
		}}
	d := Decide(env, bashReq(cwd, "sqlite3 state.db .tables"))
	if d.Decision != Ask || !strings.Contains(d.Reason, "refusals in a row") {
		t.Fatalf("%+v", d)
	}
}
