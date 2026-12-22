package classifier

import (
	"net/url"
	"os"
	"strings"

	"github.com/usestring/gate-inbox/internal/envname"
)

type Provider string

const (
	// The zero value preserves JEV for boards without a saved provider setting.
	JEV  Provider = ""
	Clef Provider = "clef"
	// Decider is Perplexity's decision model. Only pi's auto mode asks it,
	// with one allow/deny choice (AskDeny); it is not a board setting.
	Decider Provider = "perplexity"
	// OpenRouter asks OpenRouterModel, a chat model, the same allow/deny
	// choice through OpenRouter's chat completions API (AskDeny only). It is
	// pi auto mode's choice when the board holds its key and no Perplexity key.
	OpenRouter         Provider = "openrouter"
	ProviderSetting             = "classifier_provider"
	JEVEndpoint                 = "https://api.typesafe.ai/v1/systemone"
	JEVModel                    = "jev-1.13.0"
	ClefModel                   = "clef"
	WorkerModel                 = "@cf/cloudflare/clef"
	WorkerURLEnv                = "WORKERS_AI_URL"
	DeciderEndpoint             = "https://api.perplexity.ai/v1/decisions"
	DeciderModel                = "pplx-decider-v1.3"
	OpenRouterEndpoint          = "https://openrouter.ai/api/v1/chat/completions"
	OpenRouterModel             = "openai/gpt-6-luna"
)

func Parse(value string) Provider {
	if value == "jev" {
		return JEV
	}
	return Provider(value)
}

func (p Provider) Name() string {
	switch p {
	case JEV:
		return "JEV"
	case Clef:
		return "Clef"
	case Decider:
		return "Perplexity Decider"
	case OpenRouter:
		return "GPT-6 Luna (OpenRouter)"
	default:
		return "unknown classifier"
	}
}

func (p Provider) KeyEnv() string {
	switch p {
	case JEV:
		return envname.TypeSafeKey
	case Clef:
		return "WORKERS_API_KEY"
	case Decider:
		return envname.PerplexityKey
	case OpenRouter:
		return envname.OpenRouterKey
	default:
		return ""
	}
}

func (p Provider) Endpoint() string {
	switch p {
	case JEV:
		return JEVEndpoint
	case Decider:
		return DeciderEndpoint
	case OpenRouter:
		return OpenRouterEndpoint
	case Clef:
		u, err := url.Parse(strings.TrimSpace(os.Getenv(WorkerURLEnv)))
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			(u.EscapedPath() != "" && u.EscapedPath() != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
			return ""
		}
		u.Path = "/models"
		return u.String()
	default:
		return ""
	}
}
