package providers

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// wireTracked is wire with the launch's environment carrying a tracked
// workload the way the board puts it there, and the provider's headers as
// given.
func wireTracked(t *testing.T, toolName, provider, model string, headers map[string]string, workload string) (string, map[string]string) {
	t.Helper()
	cfg := testConfig(t)
	p := cfg.Providers[provider]
	p.Headers = headers
	env := map[string]string{hooks.EnvSessionID: "abcd1234", trackusage.Env: workload, trackusage.RunEnv: "abcd1234"}
	command, err := Wire(Request{
		Name: provider, Provider: p, ToolName: toolName, Tool: cfg.Tools[toolName],
		Command: toolName, Env: env, SessionID: "abcd1234", Model: model, HooksDir: t.TempDir(), DryRun: true,
	})
	if err != nil {
		t.Fatalf("Wire(%s on %s): %v", toolName, provider, err)
	}
	return command, env
}

// A tracked claude sends both workload headers beside the profile's, and
// the session's declared workload replaces one the profile sets.
func TestATrackedClaudeSendsTheWorkloadHeaders(t *testing.T) {
	_, env := wireTracked(t, "claude", "proxy", "", map[string]string{"X-Team": "core", "x-workload": "profile"}, "raf-every-6h")
	want := "X-Team: core\nX-Workload: raf-every-6h\nX-Workload-Run: abcd1234"
	if got := env["ANTHROPIC_CUSTOM_HEADERS"]; got != want {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want %q", got, want)
	}
}

// An untracked launch sends neither header and leaves the profile's as
// they are, a withheld workload included.
func TestAnUntrackedLaunchSendsNoWorkload(t *testing.T) {
	for _, workload := range []string{"", tmux.Withheld} {
		_, env := wireTracked(t, "claude", "proxy", "", map[string]string{"X-Team": "core"}, workload)
		if got := env["ANTHROPIC_CUSTOM_HEADERS"]; got != "X-Team: core" {
			t.Errorf("workload %q: ANTHROPIC_CUSTOM_HEADERS = %q", workload, got)
		}
		_, env = wireTracked(t, "claude", "proxy", "", nil, workload)
		if got, set := env["ANTHROPIC_CUSTOM_HEADERS"]; set {
			t.Errorf("workload %q: ANTHROPIC_CUSTOM_HEADERS = %q, want none", workload, got)
		}
		command, _ := wireTracked(t, "codex", "codex-proxy", "gpt-5.5", nil, workload)
		if strings.Contains(command, "X-Workload") {
			t.Errorf("workload %q: codex sends a workload: %s", workload, command)
		}
	}
}

// codex reads the workload headers from the variables the session already
// carries them in, so neither value is in its argv.
func TestATrackedCodexReadsTheWorkloadFromItsEnvironment(t *testing.T) {
	command, _ := wireTracked(t, "codex", "codex-proxy", "gpt-5.5", map[string]string{"X-Workload": "profile"}, "pr-attention")
	want := `env_http_headers={"X-Session-ID"="GATE_INBOX_SESSION_ID","X-Workload"="GATE_INBOX_TRACK_USAGE_AS","X-Workload-Run"="GATE_INBOX_TRACK_USAGE_RUN"}`
	if !strings.Contains(command, want) {
		t.Errorf("command = %s\nwant it to carry %s", command, want)
	}
	if strings.Contains(command, "pr-attention") || strings.Contains(command, "profile") {
		t.Errorf("a header value is in argv: %s", command)
	}
}

func TestATrackedOpencodeSendsTheWorkloadHeaders(t *testing.T) {
	_, env := wireTracked(t, "opencode", "glm", "glm/glm-5", nil, "review-pr")
	var content struct {
		Provider map[string]struct {
			Options struct {
				Headers map[string]string `json:"headers"`
			} `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content); err != nil {
		t.Fatal(err)
	}
	headers := content.Provider["glm"].Options.Headers
	if headers[trackusage.Header] != "review-pr" || headers[trackusage.RunHeader] != "abcd1234" {
		t.Errorf("opencode headers = %v", headers)
	}
}

func TestATrackedPiAndOmpSendTheWorkloadHeaders(t *testing.T) {
	for _, tool := range []string{"pi", "omp"} {
		_, env := wireTracked(t, tool, "proxy", "", map[string]string{"X-Team": "core"}, "goal-x")
		var got struct {
			Config struct {
				Headers map[string]string `json:"headers"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(env[PiProviderEnv]), &got); err != nil {
			t.Fatal(err)
		}
		h := got.Config.Headers
		if h[trackusage.Header] != "goal-x" || h[trackusage.RunHeader] != "abcd1234" || h["X-Team"] != "core" {
			t.Errorf("%s headers = %v", tool, h)
		}
	}
}
