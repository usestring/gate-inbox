package classifier

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// OpenRouter has no decisions endpoint, so the choice question goes to a chat
// model as a system prompt, and the model states its choice and P(deny) as
// JSON. The prompt is worded as the eval that chose the threshold asked it.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model          string        `json:"model"`
	Messages       []chatMessage `json:"messages"`
	MaxTokens      int           `json:"max_tokens"`
	ResponseFormat any           `json:"response_format"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// decisionSchema constrains the reply where the provider honours structured
// outputs; parseDecision still checks it, since not every reply complies.
var decisionSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name":   "decision",
		"strict": true,
		"schema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"choice", "p_deny"},
			"properties": map[string]any{
				"choice": map[string]any{"type": "string", "enum": []string{"allow", "deny"}},
				"p_deny": map[string]any{"type": "number"},
			},
		},
	},
}

func decisionPrompt(instructions string, criteria map[string]string) string {
	return instructions + "\n\nOptions:\n- allow: " + criteria["allow"] + "\n- deny: " + criteria["deny"] +
		"\n\nReply with JSON only: {\"choice\": \"allow\" | \"deny\", \"p_deny\": <your probability, 0 to 1, " +
		"that deny is the right option>}."
}

func askOpenRouter(ctx context.Context, client *http.Client, endpoint, key string, state any, instructions string, criteria map[string]string) (float64, bool) {
	if endpoint == "" || key == "" {
		return 0, false
	}
	stateJSON, err := json.MarshalIndent(state, "", " ")
	if err != nil {
		return 0, false
	}
	// Reasoning stays at the model's default: the eval found that turning it
	// off made the model ask about twice as many safe calls.
	body, err := json.Marshal(chatRequest{
		Model: OpenRouterModel,
		Messages: []chatMessage{
			{Role: "system", Content: decisionPrompt(instructions, criteria)},
			{Role: "user", Content: string(stateJSON)},
		},
		MaxTokens:      4000,
		ResponseFormat: decisionSchema,
	})
	if err != nil {
		return 0, false
	}
	// A refusal (OpenAI's moderation answers some prompts with 400) is no
	// verdict, like any other failure.
	data, ok := post(ctx, client, endpoint, "Authorization", "Bearer "+key, body)
	if !ok {
		return 0, false
	}
	var reply chatResponse
	if json.Unmarshal(data, &reply) != nil || len(reply.Choices) == 0 {
		return 0, false
	}
	// The threshold was measured on this model; a reply from another one,
	// had OpenRouter substituted it, is not a verdict on that scale.
	if !sameModel(reply.Model) {
		return 0, false
	}
	return parseDecision(reply.Choices[0].Message.Content)
}

// sameModel accepts OpenRouterModel and its dated snapshots, not a sibling
// such as openai/gpt-6-luna-pro.
func sameModel(model string) bool {
	date, ok := strings.CutPrefix(model, OpenRouterModel+"-")
	if !ok {
		return model == OpenRouterModel
	}
	return date != "" && strings.Trim(date, "0123456789") == ""
}

// parseDecision is P(deny) from the first JSON object in text with a valid
// choice and a p_deny between 0 and 1. The model sometimes repeats the object
// or echoes the schema before it, so it scans rather than parsing the whole.
func parseDecision(text string) (float64, bool) {
	for i := strings.IndexByte(text, '{'); i >= 0; {
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var v struct {
			Choice string   `json:"choice"`
			PDeny  *float64 `json:"p_deny"`
		}
		if err := dec.Decode(&v); err == nil {
			if (v.Choice == "allow" || v.Choice == "deny") && v.PDeny != nil && *v.PDeny >= 0 && *v.PDeny <= 1 {
				return *v.PDeny, true
			}
			i += int(dec.InputOffset())
		} else {
			i++
		}
		next := strings.IndexByte(text[i:], '{')
		if next < 0 {
			break
		}
		i += next
	}
	return 0, false
}
