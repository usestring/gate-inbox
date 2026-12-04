package replygen

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type localTransport func(*http.Request) (*http.Response, error)

func (f localTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGenerateParsesLocalModelDrafts(t *testing.T) {
	const pair = `{"first":"Please verify the keyboard flow.","second":"Show me the pending changes."}`
	for _, tc := range []struct {
		name, content, reason string
		want                  [2]string
	}{
		{"two drafts", pair, "stop", [2]string{"Please verify the keyboard flow.", "Show me the pending changes."}},
		{"duplicate", `{"first":"Check the result","second":"check  the result"}`, "stop", [2]string{}},
		{"truncated", pair, "length", [2]string{}},
		{"extra data", pair + `{}`, "stop", [2]string{}},
		{"control characters", `{"first":"Review now\u001b","second":"Ship later."}`, "stop", [2]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &http.Client{Transport: localTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Host != "127.0.0.1:11434" || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected model request: %s %s", r.Method, r.URL)
				}
				var body struct {
					Model    string
					Stream   bool
					Messages []chatMessage
					Format   json.RawMessage
				}
				defer r.Body.Close()
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Model == "" || body.Stream || len(body.Format) == 0 || len(body.Messages) != 2 {
					t.Errorf("unexpected chat request: %+v", body)
				} else if !strings.Contains(body.Messages[1].Content, "The tests passed.") || body.Messages[1].Role != "user" {
					t.Errorf("recent turn missing from model input: %+v", body.Messages)
				}
				data, err := json.Marshal(map[string]any{
					"done": true, "done_reason": tc.reason, "message": chatMessage{Content: tc.content},
				})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, err
			})}
			got := generate(context.Background(), mock, []Message{
				{Role: "user", Text: "Implement the keyboard flow."},
				{Role: "assistant", Text: "The tests passed."},
			})
			if got != tc.want {
				t.Fatalf("drafts = %q, want %q", got, tc.want)
			}
		})
	}
}
