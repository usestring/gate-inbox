package piproposals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/usestring/gate-inbox/internal/classifier"
	"github.com/usestring/gate-inbox/internal/sessioncost"
)

// OpenRouter asks a chat model through OpenRouter, with the board's
// OpenRouter key, the one pi's auto mode already uses.
type OpenRouter struct {
	// Key is read on each call, so a key saved after the board started is
	// used.
	Key func() string
	// Endpoint is classifier.OpenRouterEndpoint when empty.
	Endpoint string
	// Client is classifier.HTTPClient when nil.
	Client *http.Client
}

// ErrNoKey is a call with no OpenRouter key saved.
var ErrNoKey = errors.New("no OpenRouter key: save one in Settings > Classifier, or set " + classifier.OpenRouter.KeyEnv())

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model          string        `json:"model"`
	Messages       []chatMessage `json:"messages"`
	MaxTokens      int           `json:"max_tokens"`
	ResponseFormat any           `json:"response_format"`
	// Usage asks OpenRouter to report the call's cost in its reply.
	Usage map[string]bool `json:"usage"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64    `json:"prompt_tokens"`
		CompletionTokens int64    `json:"completion_tokens"`
		Cost             *float64 `json:"cost"`
	} `json:"usage"`
}

const maxReply = 1 << 20

// Propose asks model about p. Its errors never include the key.
func (o OpenRouter) Propose(ctx context.Context, model string, p Pattern) (Proposal, Usage, error) {
	usage := Usage{Model: model, CostSource: "unknown"}
	key := ""
	if o.Key != nil {
		key = o.Key()
	}
	if key == "" {
		return Proposal{}, usage, ErrNoKey
	}
	pattern, err := json.MarshalIndent(p, "", " ")
	if err != nil {
		return Proposal{}, usage, err
	}
	body, err := json.Marshal(chatRequest{
		Model: model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: string(pattern)},
		},
		MaxTokens:      3000,
		ResponseFormat: proposalSchema,
		Usage:          map[string]bool{"include": true},
	})
	if err != nil {
		return Proposal{}, usage, err
	}
	endpoint := o.Endpoint
	if endpoint == "" {
		endpoint = classifier.OpenRouterEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Proposal{}, usage, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	client := classifier.HTTPClient
	if o.Client != nil {
		client = o.Client
	}
	// Copy even an injected client so the key cannot follow a redirect.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		// The key travels in a header, so the transport's error, which
		// names only the URL, cannot carry it.
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return Proposal{}, usage, fmt.Errorf("OpenRouter did not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Proposal{}, usage, fmt.Errorf("OpenRouter answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(data) > maxReply {
		return Proposal{}, usage, errors.New("OpenRouter's reply could not be read")
	}
	var reply chatResponse
	if err := json.Unmarshal(data, &reply); err != nil {
		return Proposal{}, usage, errors.New("OpenRouter's reply was not JSON")
	}
	if reply.Model != "" {
		usage.Model = reply.Model
	}
	usage.InputTokens, usage.OutputTokens = reply.Usage.PromptTokens, reply.Usage.CompletionTokens
	switch {
	case reply.Usage.Cost != nil:
		usage.CostUSD, usage.CostSource = *reply.Usage.Cost, "openrouter"
	default:
		if usd, _, ok := sessioncost.Cost(model, sessioncost.Usage{Input: usage.InputTokens, Output: usage.OutputTokens}); ok {
			usage.CostUSD, usage.CostSource = usd, "list price"
		}
	}
	if len(reply.Choices) == 0 {
		return Proposal{}, usage, errors.New("OpenRouter's reply had no answer")
	}
	prop, ok := parse(reply.Choices[0].Message.Content)
	if !ok {
		return Proposal{}, usage, errors.New("the model's reply was not a proposal")
	}
	return prop, usage, nil
}
