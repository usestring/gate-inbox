package search

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/opencode"
)

type Message struct {
	Role string
	Text string
}

// ReadFirstPrompts shares the conversation filter so injected instructions
// and Codex's duplicate event records cannot become the opening prompt.
func ReadFirstPrompts(target Target, count int) ([]string, error) {
	return readFirstPrompts(target, count, func(text string) bool { return !band.Has(text) })
}

// ReadFirstWorkPrompt reads the original assignment from the start of the
// conversation. A recent tail can begin with a follow-up or a different task.
func ReadFirstWorkPrompt(target Target) (string, error) {
	prompts, err := readFirstPrompts(target, 1, func(text string) bool {
		return ClassifyTurn(text) == TurnWork
	})
	if len(prompts) == 0 {
		return "", err
	}
	return prompts[0], err
}

func readFirstPrompts(target Target, count int, accept func(string) bool) ([]string, error) {
	f, err := os.Open(target.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 16 << 20
	scanner := bufio.NewScanner(io.LimitReader(f, limit))
	scanner.Buffer(make([]byte, 64<<10), limit)
	var prompts []string
	for len(prompts) < count && scanner.Scan() {
		if message, ok := parseMessage(scanner.Bytes(), target.Tool); ok && message.Role == "user" && accept(message.Text) {
			prompts = append(prompts, message.Text)
		}
	}
	return prompts, scanner.Err()
}

func ReadCodexTail(path string) ([]Message, error) {
	return readMessagesTail(Target{Tool: ToolCodex, Path: path}, 128<<10)
}

// ReadCodexSince reads visible prose from a rollout, ignoring the duplicate
// event records, tool traffic and harness instructions.
func ReadCodexSince(path string, offset int64) (convo.Delta, error) {
	return convo.SinceProse(path, offset, func(line []byte) (string, string) {
		message, ok := parseMessage(line, ToolCodex)
		if !ok {
			return "", ""
		}
		return message.Role, message.Text
	})
}

// ReadLastOperatorPrompt is the newest prompt the user sent, read from a
// tail that widens only until one turns up. It runs on every transcript
// change while a live pane is on screen, so a turn deep in tool calls must
// not cost a 16MB read each time.
func ReadLastOperatorPrompt(target Target) string {
	info, err := os.Stat(target.Path)
	if err != nil {
		return ""
	}
	for window := int64(256 << 10); ; window *= 4 {
		window = min(window, 16<<20)
		messages, err := readMessagesTail(target, window)
		if err != nil {
			return ""
		}
		operator := OperatorMessages(messages)
		for i := len(operator) - 1; i >= 0; i-- {
			if operator[i].Role == "user" {
				return strings.TrimSpace(operator[i].Text)
			}
		}
		if window >= info.Size() || window >= 16<<20 {
			return ""
		}
	}
}

// ReadMessages reads a bounded tail without admitting tool or harness traffic.
func ReadMessages(target Target, database string) ([]Message, error) {
	if target.Tool == ToolOpenCode {
		return readOpenCodeMessages(database, target.AgentID)
	}
	return readMessagesTail(target, 16<<20)
}

func readMessagesTail(target Target, limit int64) ([]Message, error) {
	var messages []Message
	err := walkMessagesTail(target, limit, func(message Message, _ json.RawMessage) {
		messages = append(messages, message)
	})
	return messages, err
}

// ReadConversationMessages reads the same prose as ReadMessages. For Claude
// and Codex it also passes the transcript timestamp to activity, so the board
// can distinguish a delivery from a later paste of the same text.
func ReadConversationMessages(target Target, database string, activity func(Message, time.Time)) error {
	if target.Tool != ToolClaude && target.Tool != ToolCodex {
		messages, err := ReadMessages(target, database)
		for _, message := range OperatorMessages(messages) {
			activity(message, time.Time{})
		}
		return err
	}
	return walkMessagesTail(target, 16<<20, func(message Message, timestamp json.RawMessage) {
		var at time.Time
		if message.Role == "user" {
			_ = json.Unmarshal(timestamp, &at)
		}
		activity(message, at)
	})
}

func walkMessagesTail(target Target, limit int64, visit func(Message, json.RawMessage)) error {
	lines, err := tailLines(target.Path, limit)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if message, at, ok := parseRecordedMessage(line, target.Tool); ok {
			visit(message, at)
		}
	}
	return nil
}

// tailLines is the whole lines in the last limit bytes of a file.
func tailLines(path string, limit int64) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := max(int64(0), info.Size()-limit)
	data, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return nil, err
	}
	if start > 0 {
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	return bytes.Split(data, []byte("\n")), nil
}

type messageEnvelope struct {
	Role      string          `json:"role"`
	Type      string          `json:"type"`
	Channel   string          `json:"channel"`
	Recipient string          `json:"recipient"`
	Content   json.RawMessage `json:"content"`
	Text      string          `json:"text"`
	Synthetic bool            `json:"synthetic"`
	Ignored   bool            `json:"ignored"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func parseMessage(line []byte, tool string) (Message, bool) {
	message, _, ok := parseRecordedMessage(line, tool)
	return message, ok
}

func parseRecordedMessage(line []byte, tool string) (Message, json.RawMessage, bool) {
	var row struct {
		Timestamp json.RawMessage `json:"timestamp"`
		Type      string          `json:"type"`
		IsMeta    bool            `json:"isMeta"`
		IsSummary bool            `json:"isCompactSummary"`
		Message   messageEnvelope `json:"message"`
		Payload   messageEnvelope `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.IsMeta || row.IsSummary {
		return Message{}, nil, false
	}
	var envelope messageEnvelope
	switch tool {
	case ToolClaude:
		if row.Type != "user" && row.Type != "assistant" {
			return Message{}, nil, false
		}
		envelope = row.Message
	case ToolCodex:
		if row.Type == "event_msg" && row.Payload.Type == "task_complete" && row.Payload.Error != nil {
			text := strings.TrimSpace(row.Payload.Error.Message)
			return Message{Role: "error", Text: text}, row.Timestamp, text != ""
		}
		if row.Type != "response_item" || row.Payload.Type != "message" {
			return Message{}, nil, false
		}
		envelope = row.Payload
	case ToolPi, ToolOmp:
		if row.Type != "message" {
			return Message{}, nil, false
		}
		envelope = row.Message
	default:
		return Message{}, nil, false
	}
	message, ok := visibleMessage(envelope)
	return message, row.Timestamp, ok
}

func visibleMessage(envelope messageEnvelope) (Message, bool) {
	if envelope.Synthetic || envelope.Ignored {
		return Message{}, false
	}
	if envelope.Role != "user" && envelope.Role != "assistant" {
		return Message{}, false
	}
	if envelope.Recipient != "" && envelope.Recipient != "all" {
		return Message{}, false
	}
	if envelope.Channel != "" && envelope.Channel != "final" && envelope.Channel != "commentary" {
		return Message{}, false
	}
	var parts []string
	var text string
	if json.Unmarshal(envelope.Content, &text) == nil && text != "" && !injectedMessage(text) {
		parts = append(parts, text)
	}
	var blocks []messageEnvelope
	if json.Unmarshal(envelope.Content, &blocks) == nil {
		for _, block := range blocks {
			if block.Synthetic || block.Ignored {
				continue
			}
			switch block.Type {
			case "text", "input_text", "output_text":
				if !injectedMessage(block.Text) {
					parts = append(parts, block.Text)
				}
			case "image", "input_image":
				if envelope.Role == "user" {
					parts = append(parts, "[Image]")
				}
			}
		}
	}
	if envelope.Text != "" && !injectedMessage(envelope.Text) {
		parts = append(parts, envelope.Text)
	}
	text = strings.TrimSpace(strings.Join(parts, "\n\n"))
	return Message{Role: envelope.Role, Text: text}, text != ""
}

func injectedMessage(text string) bool {
	if proseKind(KindUser, text) == KindSystem {
		return true
	}
	for _, prefix := range []string{"# AGENTS.md instructions for ", "<environment_context>", "<turn_aborted>", "<subagent_notification>", "<teammate-message", "<instructions>", "<permissions instructions>", "<hook_prompt ", "<hook_prompt>"} {
		if strings.HasPrefix(strings.TrimSpace(text), prefix) {
			return true
		}
	}
	return false
}

func readOpenCodeMessages(path, id string) ([]Message, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	layout, err := opencode.Layout(db)
	if err != nil || layout != opencode.SchemaV2 {
		return nil, err
	}
	query := `SELECT id, data, type FROM (SELECT id, data, type, time_created FROM session_message
		WHERE session_id = ? ORDER BY time_created DESC, id DESC LIMIT 512) ORDER BY time_created, id`
	rows, err := db.Query(query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []Message
	lastID := ""
	for rows.Next() {
		var messageID, data, meta string
		if err := rows.Scan(&messageID, &data, &meta); err != nil {
			return nil, err
		}
		var envelope messageEnvelope
		if err := json.Unmarshal([]byte(data), &envelope); err != nil {
			return nil, err
		}
		envelope.Role = meta
		if message, ok := visibleMessage(envelope); ok {
			if messageID == lastID {
				messages[len(messages)-1].Text += "\n\n" + message.Text
			} else {
				messages = append(messages, message)
				lastID = messageID
			}
		}
	}
	return messages, rows.Err()
}
