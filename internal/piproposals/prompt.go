package piproposals

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/internal/pigate"
)

// systemPrompt tells the model how the gate decides and what it may
// propose. The gate's own check refuses what breaks these rules anyway; the
// prompt is so the model does not waste the call.
const systemPrompt = `You review one pattern of tool calls that Gate Inbox's permission gate for the pi coding agent keeps blocking. Propose at most one narrow change, or say the gate is right to block.

How the gate decides a call, in order; the first step that answers wins:
1. The user's own settings rules, grants and merge gate. You cannot change these.
2. A call that only reads inside the working directory is allowed.
3. The danger list: fixed patterns for calls that are dangerous or hard to undo, such as deleting outside the project, pushing to a shared branch, publishing a package, dumping the environment, writing shell start-up files, running as another user, or sending data out over HTTP. A call on it is denied.
4. Production changes: git push, gh writes and other outward-facing calls ask the user.
5. The classifier: a model that estimates P(deny) and denies at or above a threshold.

The change you can propose, as "kind":
- "allow_rule": rules that let the calls they match run without asking. It applies after the danger list and before steps 4 and 5, so it cannot help a call the danger list blocks.
- "danger_precision": takes one danger-list entry ("danger_entry", spelled exactly as the samples spell it) off the calls the rules match. Steps 4 and 5 still decide them. Use it when the entry fires on a call that does not do what the entry is about.
- "classifier_hint": a note ("hint", under 300 characters) the classifier is shown with the calls the rules match, giving the context that makes them routine. The classifier still decides each call.
- "keep_blocking": change nothing. Use it when the calls are outward-facing, destructive outside the project, touch credentials or secrets, or when no narrow rule could cover them, and say in "reason" what the agent should do instead.

Rules are in Claude Code's permission syntax; give 1 to 3:
- Bash(exact command) matches that command only. Bash(prefix:*) matches the prefix and anything after it. A * anywhere else is a wildcard too, even inside quotes.
- A rule matches one simple command. A line joined by &&, ;, or | is covered only when every command on it is matched by a rule or only reads inside the working directory, so give a rule for each command.
- No rule matches a command whose own text has $, a backquote, ;, |, &, <, > or a newline, even inside quotes, so such a command cannot be covered.
- Read(path), Write(path), Edit(path) take a path relative to the working directory; ** matches any depth.
- A rule may not name sudo, .ssh, .aws, .claude, a settings.json, or a credential or secrets store; the gate refuses one that does.

Be narrow:
- Prefer the exact commands in the samples. Use a prefix rule only when nothing after the prefix can reach outside the project or the machine; never use one for rm, find, chmod, mv, cp, curl, wget, git push, gh, a package publish, sudo, or a command that runs a script.
- Never cover deleting outside the working directory or temporary files; credentials or secret files such as .env, ~/.ssh or ~/.aws; shell start-up or agent settings files; pushing or publishing; sending data out; piping a download into a shell; running as another user; or turning off a security tool.
- The gate checks your proposal against calls that must stay blocked and refuses it if any would run. The user approves or rejects what is left.

Reply with JSON only: {"kind": "...", "rules": ["..."], "danger_entry": "...", "hint": "...", "reason": "<one or two sentences for the user>"}. Leave a field empty when the kind does not use it.`

// proposalSchema constrains the reply where the provider honours structured
// outputs; parse still checks it.
var proposalSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name":   "proposal",
		"strict": true,
		"schema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"kind", "rules", "danger_entry", "hint", "reason"},
			"properties": map[string]any{
				"kind":         map[string]any{"type": "string", "enum": pigate.FixKinds},
				"rules":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"danger_entry": map[string]any{"type": "string"},
				"hint":         map[string]any{"type": "string"},
				"reason":       map[string]any{"type": "string"},
			},
		},
	},
}

// parse is the first JSON object in text with a known kind. The model may
// write around it, so it scans rather than parsing the whole.
func parse(text string) (Proposal, bool) {
	for i := strings.IndexByte(text, '{'); i >= 0 && i < len(text); {
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var p Proposal
		if err := dec.Decode(&p); err == nil {
			if slices.Contains(pigate.FixKinds, strings.TrimSpace(p.Kind)) {
				return p, true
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
	return Proposal{}, false
}
