package classifier

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

var HTTPClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

type question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

type answer struct {
	Type   string   `json:"type"`
	Noul   *float64 `json:"noul"`
	Choice string   `json:"choice"`
	// Probabilities are a choice answer's per-option probabilities, and
	// Confidence its chosen option's when it gives no probabilities.
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    *float64           `json:"confidence"`
}

type request struct {
	Model     string              `json:"model"`
	State     any                 `json:"state"`
	Questions map[string]question `json:"questions"`
}

type response struct {
	Model   string            `json:"model"`
	Answers map[string]answer `json:"answers"`
}

// AskDeny asks one choice question whose options are "allow" and "deny" and
// returns P(deny): the answer's own probability for deny, or, from a
// provider that gives only the choice and its confidence, that confidence
// read toward deny. ok is false when no usable answer came back.
func (p Provider) AskDeny(ctx context.Context, client *http.Client, endpoint, key string, state any, instructions string, criteria map[string]string) (float64, bool) {
	if _, ok := criteria["allow"]; !ok {
		return 0, false
	}
	if _, ok := criteria["deny"]; !ok || len(criteria) != 2 {
		return 0, false
	}
	if p == OpenRouter {
		return askOpenRouter(ctx, client, endpoint, key, state, instructions, criteria)
	}
	answers := p.ask(ctx, client, endpoint, key, state, map[string]question{
		"decision": {Type: "choice", Instructions: instructions, Criteria: criteria},
	})
	a, ok := answers["decision"]
	if !ok || a.Type != "" && a.Type != "choice" {
		return 0, false
	}
	if deny, ok := a.Probabilities["deny"]; ok {
		if deny < 0 || deny > 1 {
			return 0, false
		}
		return deny, true
	}
	if a.Choice != "allow" && a.Choice != "deny" {
		return 0, false
	}
	confidence := 1.0
	if a.Confidence != nil {
		if *a.Confidence < 0 || *a.Confidence > 1 {
			return 0, false
		}
		confidence = *a.Confidence
	}
	if a.Choice == "deny" {
		return confidence, true
	}
	return 1 - confidence, true
}

func (p Provider) AskNoul(ctx context.Context, client *http.Client, endpoint, key string, state any, questions map[string]string) (map[string]float64, bool) {
	if len(questions) == 0 || len(questions) > 64 {
		return nil, false
	}
	asked := make(map[string]question, len(questions))
	for name, instructions := range questions {
		asked[name] = question{Type: "noul", Instructions: instructions}
	}
	answers := p.ask(ctx, client, endpoint, key, state, asked)
	out := make(map[string]float64, len(questions))
	for name := range questions {
		answer := answers[name]
		if answer.Type != "noul" || answer.Noul == nil || *answer.Noul < 0 || *answer.Noul > 1 {
			return nil, false
		}
		out[name] = *answer.Noul
	}
	return out, true
}

func (p Provider) AskChoice(ctx context.Context, client *http.Client, endpoint, key string, state any, instructions string, criteria map[string]string) string {
	answers := p.ask(ctx, client, endpoint, key, state, map[string]question{
		"next": {Type: "choice", Instructions: instructions, Criteria: criteria},
	})
	pick := answers["next"]
	if _, ok := criteria[pick.Choice]; pick.Type == "choice" && ok {
		return pick.Choice
	}
	return ""
}

func (p Provider) ask(ctx context.Context, client *http.Client, endpoint, key string, state any, questions map[string]question) map[string]answer {
	if endpoint == "" || key == "" {
		return nil
	}
	input := request{State: state, Questions: questions}
	var payload any
	switch p {
	case JEV:
		input.Model = JEVModel
		payload = input
	case Decider:
		// Only a single choice question is asked of it (AskDeny).
		if len(questions) != 1 || questions["decision"].Type != "choice" {
			return nil
		}
		input.Model = DeciderModel
		payload = input
	case Clef:
		input.Model = ClefModel
		payload = struct {
			Model string  `json:"model"`
			Input request `json:"input"`
		}{WorkerModel, input}
	default:
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	header, value := "Authorization", "Bearer "+key
	if p == Clef {
		header, value = "X-Authorization", key
	}
	data, ok := post(ctx, client, endpoint, header, value, body)
	if !ok {
		return nil
	}
	var reply response
	if p == Clef {
		var results []response
		if json.Unmarshal(data, &results) != nil || len(results) != 1 {
			return nil
		}
		reply = results[0]
	} else if json.Unmarshal(data, &reply) != nil {
		return nil
	}
	if reply.Model != input.Model && !(p == Decider && strings.HasPrefix(reply.Model, input.Model+"-")) {
		return nil
	}
	return reply.Answers
}

// post sends body to endpoint with one credential header and returns a 200
// reply's body. Any other status, a redirect or a reply over 1 MiB is ok false.
func post(ctx context.Context, client *http.Client, endpoint, header, value string, body []byte) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, value)
	// Copy even an injected client so no credential can follow a redirect.
	transport := *client
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := transport.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	const maxResponse = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return nil, false
	}
	return data, true
}
