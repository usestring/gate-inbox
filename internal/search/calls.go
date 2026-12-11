package search

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/usestring/gate-inbox/internal/workspec"
)

// toolCall is one half of a tool invocation as a transcript records it: the
// command a call ran, or the output its result carried, joined by id.
type toolCall struct {
	id     string
	result bool
	text   string
	poll   bool
	// publish marks a call that publishes a page, and title is what the call named it, when it
	// said. Its result is read for the page's address rather than for a pull request.
	publish bool
	title   string
	// host is which configured page host a publish call published to, counted from 1; 0 is
	// Claude Code's own Artifact tool.
	host int
}

// pendingPublish is a publish call waiting on its result.
type pendingPublish struct {
	title string
	host  int
}

// artifactMark finds the calls that publish a page with Claude Code's own Artifact tool, and
// artifactResultMark the results that can carry a published page's address. Pages an
// extension's tool publishes are not read from the transcript: the extension attaches them to
// the session itself, through extension.AttachWork. A configured page host carries its own
// marks; see workspec.PageHost.
var (
	artifactMark       = []byte(`"name":"Artifact"`)
	artifactResultMark = []byte(`/artifact/`)
)

var (
	// createsPR is the command a session opens a pull request with. The
	// repo's create-pr skill routes every PR through gh-pr-create.sh and
	// hard-blocks raw gh, so the wrapper is the common case and gh the
	// fallback for a standalone checkout.
	createsPR = regexp.MustCompile(`gh-pr-create\.sh|\bgh\s+pr\s+create\b`)
	pullURL   = regexp.MustCompile(`https://github\.com/[^/\s"]+/[^/\s"]+/pull/\d+`)

	// Prefilters, so the full parse below runs on the few rows that can
	// carry a creation and not on every turn of every transcript.
	prCreateMark   = []byte(`pr-create`)
	ghPrMark       = []byte(`gh pr create`)
	pullMark       = []byte(`/pull/`)
	codexCallOut   = []byte(`_call_output"`)
	pollMark       = []byte(`write_stdin`)
	waitMark       = []byte(`"wait"`)
	pollsCommand   = regexp.MustCompile(`\btools\.write_stdin\s*\(`)
	wrapperCreated = regexp.MustCompile(`gh-pr-create: labeled PR #([0-9]+) as '[^'\r\n]+'(?:\r?\n|\\n)(https://github\.com/[^/\s"]+/[^/\s"]+/pull/([0-9]+))(?:\r?\n|\\n|$)`)
	// wrapperConfirmed is wrapperCreated held to whole lines joined by a real
	// newline. It is the only evidence taken from a result whose call did not
	// name the wrapper: a script that runs it, or a waiter tailing its log.
	// Source and transcripts quoting the confirmation carry it escaped or
	// behind a line-number gutter, and do not match.
	wrapperConfirmed = regexp.MustCompile(`(?m)^gh-pr-create: labeled PR #([0-9]+) as '[^'\r\n]+'\r?\n(https://github\.com/[^/\s"]+/[^/\s"]+/pull/([0-9]+))\r?$`)
)

// lineCalls reads the tool calls out of one transcript row. Most rows carry
// none and are rejected by a byte search before any JSON is decoded.
func lineCalls(tool string, line []byte, hosts []workspec.PageHost) []toolCall {
	command := bytes.Contains(line, prCreateMark) || bytes.Contains(line, ghPrMark) || bytes.Contains(line, pollMark) || bytes.Contains(line, waitMark)
	address := bytes.Contains(line, pullMark) || bytes.Contains(line, artifactResultMark)
	command = command || bytes.Contains(line, artifactMark)
	for _, host := range hosts {
		command = command || bytes.Contains(line, host.PublishMark)
		address = address || bytes.Contains(line, host.URLMark)
	}
	result := address && bytes.Contains(line, toolResultMark) || bytes.Contains(line, codexCallOut)
	if !command && !result {
		return nil
	}
	switch tool {
	case ToolClaude:
		return claudeCalls(line, hosts)
	case ToolCodex:
		return codexCalls(line, hosts)
	}
	return nil
}

// hostPublish is which configured host a shell command publishes to, counted from 1, or 0 when it
// publishes to none of them.
func hostPublish(hosts []workspec.PageHost, command string) int {
	for i, host := range hosts {
		if host.Publish.MatchString(command) {
			return i + 1
		}
	}
	return 0
}

// hasPublishMark reports whether data holds any configured host's publish pre-check text.
func hasPublishMark(hosts []workspec.PageHost, data []byte) bool {
	for _, host := range hosts {
		if bytes.Contains(data, host.PublishMark) {
			return true
		}
	}
	return false
}

// publishes reports whether a tool call publishes a page with Claude Code's Artifact tool: its
// publish action, which is also what it does with no action at all. Reading, listing or opening
// an artifact is not publishing one.
func publishes(name, action string) bool {
	return name == "Artifact" && (action == "" || action == "publish")
}

// publishTitle is what a publish call named its page: a title when it gave one, otherwise the
// file it published, without its directory or extension.
func publishTitle(input publishInput) string {
	if input.Title != "" {
		return input.Title
	}
	if input.FilePath == "" {
		return ""
	}
	base := filepath.Base(input.FilePath)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// publishInput is the part of a publish call's arguments the board reads.
type publishInput struct {
	Action   string `json:"action"`
	Title    string `json:"title"`
	FilePath string `json:"file_path"`
	// Asset is the Artifact tool uploading a file into an existing page, not publishing one.
	Asset bool `json:"asset"`
}

// publishCall is a call that publishes a page, as a toolCall.
func publishCall(id string, input publishInput) toolCall {
	return toolCall{id: id, publish: true, title: publishTitle(input)}
}

// claudeCalls: tool_use blocks sit in assistant rows and tool_result blocks in
// the user rows that follow, each result naming its call by tool_use_id.
func claudeCalls(line []byte, hosts []workspec.PageHost) []toolCall {
	var row struct {
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil || row.Message == nil || len(row.Message.Content) == 0 || row.Message.Content[0] != '[' {
		return nil
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(row.Message.Content, &blocks) != nil {
		return nil
	}
	var calls []toolCall
	for _, block := range blocks {
		switch block.Type {
		case "tool_use":
			var publish publishInput
			if json.Unmarshal(block.Input, &publish) == nil && !publish.Asset && publishes(block.Name, publish.Action) {
				calls = append(calls, publishCall(block.ID, publish))
				continue
			}
			var input struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(block.Input, &input) == nil && input.Command != "" {
				if host := hostPublish(hosts, input.Command); host > 0 {
					calls = append(calls, toolCall{id: block.ID, publish: true, host: host})
					continue
				}
				calls = append(calls, toolCall{id: block.ID, text: input.Command})
			}
		case "tool_result":
			calls = append(calls, toolCall{id: block.ToolUseID, result: true, text: resultText(block.Content, resultScan)})
		}
	}
	return calls
}

// resultScan is how far into a result the URL is looked for. The wrapper
// prints it last, after the principles and the label line, and a result
// longer than this is a different command's output.
const resultScan = 64 << 10

// codexCalls: function_call rows carry the shell arguments as a JSON string
// with the command inside; function_call_output rows carry the output and the
// call_id that names their call.
func codexCalls(line []byte, hosts []workspec.PageHost) []toolCall {
	var row struct {
		Payload *struct {
			Type      string          `json:"type"`
			CallID    string          `json:"call_id"`
			Arguments string          `json:"arguments"`
			Input     string          `json:"input"`
			Name      string          `json:"name"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.Payload == nil {
		return nil
	}
	p := row.Payload
	switch p.Type {
	case "function_call":
		poll := p.Name == "write_stdin" || p.Name == "wait"
		if host := hostPublish(hosts, p.Arguments); host > 0 && !poll {
			return []toolCall{{id: p.CallID, publish: true, host: host}}
		}
		return []toolCall{{id: p.CallID, text: p.Arguments, poll: poll}}
	case "custom_tool_call":
		poll := pollsCommand.MatchString(p.Input)
		if host := hostPublish(hosts, p.Input); host > 0 && !poll {
			return []toolCall{{id: p.CallID, publish: true, host: host}}
		}
		return []toolCall{{id: p.CallID, text: p.Input, poll: poll}}
	case "function_call_output", "custom_tool_call_output":
		return []toolCall{{id: p.CallID, result: true, text: resultText(p.Output, resultScan)}}
	}
	return nil
}

// confirmedURLs is every pull request URL the wrapper's confirmation names,
// kept only where the label line and the URL agree on the number.
func confirmedURLs(re *regexp.Regexp, text string) []string {
	var urls []string
	for _, match := range re.FindAllStringSubmatch(text, -1) {
		if match[1] == match[3] {
			urls = append(urls, match[2])
		}
	}
	return urls
}
