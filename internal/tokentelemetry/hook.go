package tokentelemetry

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// hookFlush is the longest a hook process waits for its ledger write before
// exiting. The agent waits on the hook, so a slow write is dropped.
const hookFlush = 250 * time.Millisecond

// HookOutput passes a hook's stdout through unchanged and counts the text in
// it that reaches the model: additionalContext, and a block's reason, which
// the agent reads as its next instruction. Done records it.
type HookOutput struct {
	out       io.Writer
	configDir string
	receiver  string
	verb      string
	texts     []string
}

// CountHook wraps out for one `gate-inbox hook <args>` run. receiver is the
// session the output reaches, empty when the hook cannot tell (a codex hook
// runs in codex's shared daemon).
func CountHook(out io.Writer, configDir, receiver string, args []string) *HookOutput {
	return &HookOutput{out: out, configDir: configDir, receiver: receiver, verb: strings.Join(args, "/")}
}

func (h *HookOutput) Write(p []byte) (int, error) {
	if text := injected(p); text != "" {
		h.texts = append(h.texts, text)
	}
	return h.out.Write(p)
}

// Done queues what the hook injected and waits briefly for it to be
// written.
func (h *HookOutput) Done() {
	if len(h.texts) == 0 || Disabled() {
		return
	}
	r := ForDir(h.configDir)
	for _, text := range h.texts {
		r.Record(Event(FeatureHook, h.verb, "", h.receiver, Prose, text))
	}
	r.Flush(hookFlush)
}

// injected reads one line of hook output as Claude Code's and Codex's hook
// JSON and returns the text the model is given.
func injected(line []byte) string {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return ""
	}
	var out struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		Specific struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(line, &out) != nil {
		return ""
	}
	text := out.Specific.AdditionalContext
	if out.Decision == "block" && out.Reason != "" {
		text = strings.TrimSpace(text + "\n" + out.Reason)
	}
	return text
}

// Record is a short-lived process's one-shot write: the `gate-inbox tokens
// record` command a hook outside this repository calls.
func RecordNow(configDir string, ev store.TokenEvent) {
	r := ForDir(configDir)
	r.Record(ev)
	r.Flush(hookFlush)
}
