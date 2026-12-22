package search

import "bytes"

// lineWanted answers false for a transcript line that cannot decode into a
// visible message, so a read can skip the JSON decode that dominates it. A Pi
// session is mostly tool results, and decoding each of those records costs
// far more than the bytes test that rejects it.
//
// It is a filter, not a parser. A line it admits is still decoded, and the
// only lines it rejects are the ones the parser would have rejected too; a
// test holds it against the parser over each tool's own record shapes.
func lineWanted(tool string, line []byte) bool {
	switch tool {
	case ToolClaude:
		// Only these two record types carry a message. Meta and summary
		// records are admitted and dropped by the parser, which costs nothing
		// beside the tool results this skips.
		return fieldIsString(line, "type", "user") || fieldIsString(line, "type", "assistant")
	case ToolCodex:
		// Prose is a response_item and an errored turn is an event_msg. The
		// duplicated user_message events are admitted here and dropped by the
		// parser, which is cheaper than telling them apart twice.
		return fieldIsString(line, "type", "event_msg") || fieldIsString(line, "type", "response_item")
	case ToolPi, ToolOmp:
		// A pi or omp turn is a "message" entry whose role says who spoke.
		// Tool results are messages too, and they are most of the file.
		return fieldIsString(line, "type", "message") &&
			(fieldIsString(line, "role", "user") || fieldIsString(line, "role", "assistant"))
	}
	return true
}

// fieldIsString reports whether line carries key as the JSON string value,
// allowing the spacing JSON permits around the colon. Only the bytes are
// examined: a multi-megabyte record is never decoded to be rejected.
func fieldIsString(line []byte, key, value string) bool {
	for from := 0; ; {
		at := bytes.IndexByte(line[from:], '"')
		if at < 0 {
			return false
		}
		i := from + at + 1
		from = i
		if i+len(key)+1 > len(line) || line[i+len(key)] != '"' || string(line[i:i+len(key)]) != key {
			continue
		}
		j := skipJSONSpace(line, i+len(key)+1)
		if j >= len(line) || line[j] != ':' {
			continue
		}
		j = skipJSONSpace(line, j+1)
		if j >= len(line) || line[j] != '"' {
			continue
		}
		j++
		if j+len(value)+1 > len(line) || line[j+len(value)] != '"' || string(line[j:j+len(value)]) != value {
			continue
		}
		return true
	}
}

// skipJSONSpace returns the first index at or after i that is not whitespace
// JSON allows between tokens.
func skipJSONSpace(line []byte, i int) int {
	for i < len(line) {
		switch line[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}
