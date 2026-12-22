package sessioncmd

import (
	"fmt"
	"strings"
	"unicode"
)

// SessionRef names the session a read was of. read_session's caller already
// holds the rest of the row from list_sessions or create_session, and paid
// for it again on every read: about 300 bytes a read, thousands of reads a
// day.
type SessionRef struct {
	ID     string `json:"id" jsonschema:"agent session id"`
	Name   string `json:"name" jsonschema:"session name shown in Gate Inbox"`
	Tool   string `json:"tool" jsonschema:"agent CLI the session runs"`
	Status string `json:"status" jsonschema:"Gate Inbox status: starting, working, waiting, delegating, background, finished, idle, errored, hibernating or dead"`
	Host   string `json:"host,omitempty" jsonschema:"worker the session runs on; empty is this machine"`
}

// ModelScreen is read_session's reply to an agent: SessionScreen with the
// parts a model has already been given, or never needed, left out. The CLI
// keeps SessionScreen whole.
type ModelScreen struct {
	Session  SessionRef `json:"session"`
	Output   *string    `json:"output,omitempty" jsonschema:"the visible pane or transcript delta; absent in digest mode. A copy of digest.result inside it is replaced by a marker"`
	Mode     string     `json:"mode" jsonschema:"pane for the visible screen, delta for transcript output, or digest when output is omitted"`
	Cursor   string     `json:"cursor,omitempty" jsonschema:"pass back as since on the next read to get only what the session added after this point"`
	Digest   ReadDigest `json:"digest" jsonschema:"the session's status, the question it is holding, and its last result"`
	Degraded string     `json:"degraded,omitempty" jsonschema:"why the transcript was unavailable or the requested delta could only be partially served"`
}

// resultMarker stands in output for the copy of digest.result it held.
const resultMarker = "[same text as digest.result]"

// ForModel is screen as read_session hands it to an agent. Measured over
// 2,310 reads, output was three quarters of a reply, and half of all
// outputs carried digest.result a second time. A Claude Code pane also
// ends in its input box and footer, which say nothing about the session.
// Nothing here touches the digest: the status, the question and relay_ask
// a parent relays to its user reach it exactly as before.
func (screen SessionScreen) ForModel() ModelScreen {
	reply := ModelScreen{
		Session: SessionRef{
			ID:     screen.Session.ID,
			Name:   screen.Session.Name,
			Tool:   screen.Session.Tool,
			Status: screen.Session.Status,
			Host:   screen.Session.Host,
		},
		Mode:     screen.Mode,
		Cursor:   screen.Cursor,
		Digest:   screen.Digest,
		Degraded: screen.Degraded,
	}
	if screen.Mode != ReadDigestView {
		output := screen.Output
		if screen.Mode == ReadPaneView && screen.Session.Tool == "claude" {
			output = stripClaudeChrome(output)
		}
		elided := elideResult(output, screen.Digest.Result)
		if elided == output {
			elided = elideReflowedResult(output, screen.Digest.Result)
		}
		reply.Output = new(elided)
	}
	return reply
}

// defaultOutputCap is how much output a read that names no view returns,
// about 1k tokens. Over a week of 2,491 reads, none named a view, the median
// output was 3.9k characters and the p90 7k, and capping at this size would
// have cut 35% of everything read_session returned. The digest already holds
// the status, any question and the last result, and the end of a pane or a
// delta is the newest part of it, so that is what is kept.
const defaultOutputCap = 2200

// Capped is the reply to a read that named no view: output cut to its last
// defaultOutputCap characters on a line boundary, led by a line saying how
// much was cut and the call that returns all of it. since is the cursor the
// read was given, which a delta needs to be read again whole.
func (m ModelScreen) Capped(since string) ModelScreen {
	if m.Output == nil || len(*m.Output) <= defaultOutputCap {
		return m
	}
	output := *m.Output
	keep := output[len(output)-defaultOutputCap:]
	if nl := strings.IndexByte(keep, '\n'); nl >= 0 && nl < len(keep)-1 {
		keep = keep[nl+1:]
	}
	cut := strings.Count(output[:len(output)-len(keep)], "\n")
	again := `view "pane"`
	if m.Mode == ReadDeltaView && since != "" {
		again = `view "delta" with since "` + since + `"`
	}
	lead := fmt.Sprintf("[%d earlier lines cut; read again with %s for all of it]\n", cut, again)
	m.Output = new(lead + keep)
	return m
}

// Screen is the model reply back in SessionScreen's shape, for the text
// rendering, which reads a SessionScreen.
func (m ModelScreen) Screen() SessionScreen {
	screen := SessionScreen{
		Session: Session{ID: m.Session.ID, Name: m.Session.Name, Tool: m.Session.Tool, Status: m.Session.Status},
		Mode:    m.Mode, Cursor: m.Cursor, Digest: m.Digest, Degraded: m.Degraded,
	}
	if m.Output != nil {
		screen.Output = *m.Output
	}
	return screen
}

// elideResult replaces a verbatim copy of result in output with a marker.
// Only an exact copy goes here, as a transcript delta carries it;
// elideReflowedResult takes the wrapped copy a pane draws. A short result is left alone, since a marker
// saves nothing and a short phrase can match where it was not the result.
func elideResult(output, result string) string {
	result = strings.TrimSpace(result)
	if len(result) <= len(resultMarker) {
		return output
	}
	at := strings.LastIndex(output, result)
	if at < 0 {
		return output
	}
	return output[:at] + resultMarker + output[at+len(result):]
}

// reflowMinimum is how many letters and digits a run of pane lines must share
// with the result before it is taken for the result's copy. Below it a marker
// saves little and a run of common words could match by chance.
const reflowMinimum = 120

// elideReflowedResult replaces the pane's rendering of result with a marker.
// A pane draws the result wrapped to its width, indented, and with Markdown
// rendered, so elideResult never finds it: after the delta reads were fixed,
// most remaining pane reads of a finished session still carried the result
// twice. Lines are compared on their letters and digits alone, which survive
// wrapping and rendering. A line goes only inside a run of whole lines whose
// letters and digits appear, in order and contiguously, in the result, so
// what is dropped is at most the pane's punctuation and glyphs around words
// the digest already holds. Lines with no letters or digits, such as rules
// and blank lines, stay at either end of a run.
func elideReflowedResult(output, result string) string {
	want := alnumFold(result)
	if len(want) < reflowMinimum {
		return output
	}
	lines := strings.Split(output, "\n")
	folded := make([]string, len(lines))
	for i, line := range lines {
		folded[i] = alnumFold(line)
	}
	var kept []string
	elided := false
	for i := 0; i < len(lines); {
		var run strings.Builder
		end := i
		for end < len(lines) && strings.Contains(want, run.String()+folded[end]) {
			run.WriteString(folded[end])
			end++
		}
		start := i
		for start < end && folded[start] == "" {
			start++
		}
		for end > start && folded[end-1] == "" {
			end--
		}
		if run.Len() < reflowMinimum || start == end {
			kept = append(kept, lines[i])
			i++
			continue
		}
		kept = append(kept, lines[i:start]...)
		kept = append(kept, resultMarker)
		elided = true
		i = end
	}
	if !elided {
		return output
	}
	return strings.Join(kept, "\n")
}

// alnumFold keeps only the letters and digits of text, lower-cased.
func alnumFold(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stripClaudeChrome drops the frame Claude Code draws at the foot of its
// pane: the rules around its input box, an empty ❯ prompt, the mode footer
// under it, and the spinner or "done" line just above it. Anything else
// there stays: text typed but not sent, and notices such as a usage limit
// and when the session will carry on, which a parent needs and the digest
// does not carry. The box is only recognised as a rule directly above a ❯
// line in the last dozen lines, so a pane that does not end in one is
// returned as it was. The digest has already read the whole pane for status
// and dialogs, so nothing here is lost to them.
func stripClaudeChrome(pane string) string {
	lines := strings.Split(pane, "\n")
	cut := -1
	for i := len(lines) - 1; i > 0 && i >= len(lines)-12; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "❯") && isRule(lines[i-1]) {
			cut = i - 1
			break
		}
	}
	if cut < 0 {
		return pane
	}
	foot := lines[cut:]
	lines = trimBlankTail(lines[:cut])
	if n := len(lines); n > 0 && strings.HasPrefix(strings.TrimSpace(lines[n-1]), "✻ ") {
		lines = trimBlankTail(lines[:n-1])
	}
	for _, line := range foot {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "❯" || isRule(trimmed) || isModeFooter(trimmed) {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// isModeFooter is the permission-mode line under Claude Code's input box,
// such as "⏵⏵ bypass permissions on (shift+tab to cycle)".
func isModeFooter(line string) bool {
	return strings.HasPrefix(line, "⏵") || strings.HasPrefix(line, "⏸") || strings.Contains(line, "(shift+tab to cycle)")
}

// isRule is a line drawn entirely of box rules, as Claude Code draws the
// edges of its input box.
func isRule(line string) bool {
	line = strings.TrimSpace(line)
	if len(line) < 3 {
		return false
	}
	return strings.Trim(line, "─━") == ""
}

func trimBlankTail(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
