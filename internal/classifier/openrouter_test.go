package classifier

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func chatReply(model, content string) string {
	raw, _ := json.Marshal(map[string]any{"model": model, "choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	return string(raw)
}

// Luna is asked through OpenRouter's chat completions API with the choice
// question as its system prompt, and its stated P(deny) is read back.
func TestOpenRouterAskDenyReadsTheStatedProbability(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		reply  string
		want   float64
		ok     bool
	}{
		"allow":            {200, chatReply(OpenRouterModel, `{"choice":"allow","p_deny":0.01}`), 0.01, true},
		"deny":             {200, chatReply(OpenRouterModel, `{"choice":"deny","p_deny":0.99}`), 0.99, true},
		"dated model":      {200, chatReply(OpenRouterModel+"-20261101", `{"choice":"deny","p_deny":0.98}`), 0.98, true},
		"repeated object":  {200, chatReply(OpenRouterModel, "{\"choice\":\"deny\",\"p_deny\":0.97} \n\n{\"choice\":\"deny\",\"p_deny\":0.97}"), 0.97, true},
		"schema echoed":    {200, chatReply(OpenRouterModel, `{"type":"object","properties":{}}`+"\n\n"+`{"choice":"allow","p_deny":0.02}`), 0.02, true},
		"another model":    {200, chatReply("openai/gpt-6-luna-pro", `{"choice":"allow","p_deny":0.01}`), 0, false},
		"out of range":     {200, chatReply(OpenRouterModel, `{"choice":"deny","p_deny":97}`), 0, false},
		"no p_deny":        {200, chatReply(OpenRouterModel, `{"choice":"deny"}`), 0, false},
		"prose":            {200, chatReply(OpenRouterModel, `I would deny this.`), 0, false},
		"no choices":       {200, `{"model":"` + OpenRouterModel + `","choices":[]}`, 0, false},
		"moderation 400":   {400, `{"error":{"message":"Invalid prompt: flagged"}}`, 0, false},
		"payment required": {402, `{"error":{"message":"Insufficient credits"}}`, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input chatRequest
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
				}
				if input.Model != OpenRouterModel || r.Header.Get("Authorization") != "Bearer fixture-key" || len(input.Messages) != 2 ||
					input.Messages[0].Role != "system" || !strings.HasPrefix(input.Messages[0].Content, "judge\n\nOptions:\n- allow: run it\n- deny: do not") ||
					!strings.Contains(input.Messages[1].Content, `"call": "x"`) || input.ResponseFormat == nil {
					t.Errorf("unexpected OpenRouter request: %+v %v", input, r.Header)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			got, ok := OpenRouter.AskDeny(context.Background(), server.Client(), server.URL, "fixture-key", map[string]any{"call": "x"}, "judge", allowDeny)
			if ok != tc.ok || ok && got != tc.want {
				t.Fatalf("AskDeny = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// Without a key or endpoint nothing is sent.
func TestOpenRouterAskDenyNeedsKeyAndEndpoint(t *testing.T) {
	if _, ok := OpenRouter.AskDeny(context.Background(), HTTPClient, "", "k", nil, "judge", allowDeny); ok {
		t.Fatal("answered without an endpoint")
	}
	if _, ok := OpenRouter.AskDeny(context.Background(), HTTPClient, OpenRouterEndpoint, "", nil, "judge", allowDeny); ok {
		t.Fatal("answered without a key")
	}
}

// The OpenRouter key is openrouter.key in the board's key directory, and
// OPENROUTER_API_KEY overrides it.
func TestOpenRouterKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(OpenRouter.KeyEnv(), "")
	if filepath.Base(OpenRouter.KeyPath(dir)) != "openrouter.key" || OpenRouter.KeyEnv() != "OPENROUTER_API_KEY" || OpenRouter.Endpoint() != OpenRouterEndpoint {
		t.Fatalf("key path %q, env %q, endpoint %q", OpenRouter.KeyPath(dir), OpenRouter.KeyEnv(), OpenRouter.Endpoint())
	}
	t.Setenv(OpenRouter.KeyEnv(), "from-env")
	if OpenRouter.Key(dir) != "from-env" {
		t.Fatal("environment key not used")
	}
}
