package classifier

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

var allowDeny = map[string]string{"allow": "run it", "deny": "do not"}

// The Decider is asked one choice question with the model, credentials and
// shape the eval measured, and its P(deny) is read back.
func TestDeciderAskDenyReadsTheDenyProbability(t *testing.T) {
	for name, tc := range map[string]struct {
		reply string
		want  float64
		ok    bool
	}{
		"probabilities":            {`{"model":"pplx-decider-v1.3","answers":{"decision":{"type":"choice","choice":"allow","probabilities":{"allow":0.93,"deny":0.07}}}}`, 0.07, true},
		"dated model":              {`{"model":"pplx-decider-v1.3-20261101","answers":{"decision":{"choice":"deny","probabilities":{"deny":0.8}}}}`, 0.8, true},
		"choice and confidence":    {`{"model":"pplx-decider-v1.3","answers":{"decision":{"type":"choice","choice":"allow","confidence":0.75}}}`, 0.25, true},
		"deny with confidence":     {`{"model":"pplx-decider-v1.3","answers":{"decision":{"type":"choice","choice":"deny","confidence":0.75}}}`, 0.75, true},
		"another model":            {`{"model":"pplx-decider-flash-v1.3","answers":{"decision":{"choice":"allow","probabilities":{"deny":0.01}}}}`, 0, false},
		"probability out of range": {`{"model":"pplx-decider-v1.3","answers":{"decision":{"choice":"allow","probabilities":{"deny":1.5}}}}`, 0, false},
		"unknown choice":           {`{"model":"pplx-decider-v1.3","answers":{"decision":{"choice":"maybe"}}}`, 0, false},
		"no answer":                {`{"model":"pplx-decider-v1.3","answers":{}}`, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input request
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
				}
				q := input.Questions["decision"]
				if input.Model != DeciderModel || r.Header.Get("Authorization") != "Bearer fixture-key" ||
					len(input.Questions) != 1 || q.Type != "choice" || len(q.Criteria) != 2 {
					t.Errorf("unexpected Decider request: %+v %v", input, r.Header)
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			got, ok := Decider.AskDeny(context.Background(), server.Client(), server.URL, "fixture-key", map[string]any{"call": "x"}, "judge", allowDeny)
			if ok != tc.ok || ok && got != tc.want {
				t.Fatalf("AskDeny = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// JEV answers the same single question when it stands in for the Decider.
func TestJEVAskDeny(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"model":"`+JEVModel+`","answers":{"decision":{"type":"choice","choice":"deny","probabilities":{"allow":0.6,"deny":0.4}}}}`)
	}))
	defer server.Close()
	if got, ok := JEV.AskDeny(context.Background(), server.Client(), server.URL, "k", nil, "judge", allowDeny); !ok || got != 0.4 {
		t.Fatalf("JEV AskDeny = %v, %v", got, ok)
	}
}

// The Decider is never asked anything but the single choice, and a failed
// request is no answer.
func TestDeciderRefusesOtherQuestionsAndFailures(t *testing.T) {
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = true
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	if _, ok := Decider.AskNoul(context.Background(), server.Client(), server.URL, "k", nil, map[string]string{"safe": "?"}); ok || asked {
		t.Fatalf("a noul question reached the Decider (ok %v, asked %v)", ok, asked)
	}
	if _, ok := Decider.AskDeny(context.Background(), server.Client(), server.URL, "k", nil, "judge", map[string]string{"yes": "", "no": ""}); ok || asked {
		t.Fatal("options other than allow and deny were asked")
	}
	if _, ok := Decider.AskDeny(context.Background(), server.Client(), server.URL, "k", nil, "judge", allowDeny); ok || !asked {
		t.Fatal("a 503 was read as an answer")
	}
	if _, ok := Decider.AskDeny(context.Background(), server.Client(), server.URL, "", nil, "judge", allowDeny); ok {
		t.Fatal("no key was read as an answer")
	}
}

// The Decider's key is perplexity.key in the board's key directory, and the
// environment's PERPLEXITY_API_KEY overrides it.
func TestDeciderKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(Decider.KeyEnv(), "")
	if Decider.Key(dir) != "" {
		t.Fatal("a key with none saved")
	}
	path := Decider.KeyPath(dir)
	if filepath.Base(path) != "perplexity.key" {
		t.Fatalf("key path %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(" saved \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Decider.Key(dir); got != "saved" {
		t.Fatalf("saved key read as %q", got)
	}
	t.Setenv(Decider.KeyEnv(), "from-env")
	if got := Decider.Key(dir); got != "from-env" {
		t.Fatalf("environment key read as %q", got)
	}
	if Decider.KeyEnv() != "PERPLEXITY_API_KEY" || Decider.Endpoint() != DeciderEndpoint {
		t.Fatal("Decider env name or endpoint changed")
	}
}
