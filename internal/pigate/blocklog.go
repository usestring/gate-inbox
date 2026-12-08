package pigate

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/hooks"
)

// The block log of the Pi gate proposals trial (config [pi_gate_proposals]):
// every call the gate denied or asked about, with the user messages it was
// decided under, and then what the user did next, which
// `gate-inbox pi-proposals export` turns into labelled eval cases. It holds
// call text and user messages, so it stays on this machine: one file in the
// board's config dir, mode 0600, rotated at blockLogMax, sent nowhere.
// Writing it is best effort; no call waits on it or fails because of it.

const (
	// BlockLogName is the log's file in the board's config dir. The one
	// before it, once rotated, has ".1" added.
	BlockLogName = "pi-gate-blocks.jsonl"
	// openBlocksMax caps a session's open-blocks file
	// (hooks.PiOpenBlocksSuffix); a session past it stops adding to it.
	openBlocksMax = 256 << 10
	// clipString is the most of any one string argument the log keeps, and
	// clipArgs the most of all of a call's arguments together.
	clipString = 2000
	clipArgs   = 16000
	// clipMessage is the most of one user message the log keeps, as much as
	// the extension sends.
	clipMessage = 4000
)

// blockLogMax is the size the log is rotated at, a variable so a test can
// rotate a small one.
var blockLogMax int64 = 8 << 20

// The log's events.
const (
	// EventBlock is a call the gate denied or asked about.
	EventBlock = "block"
	// EventChoice is the user's answer at an ask's dialog.
	EventChoice = "choice"
	// EventRan is a call of a blocked call's shape running later in the same
	// session, after a new user message: the user overruled the block.
	EventRan = "ran"
)

// The answers at a permission dialog, as the extension sends them.
const (
	ChoiceYes    = "yes"
	ChoiceAlways = "always"
	ChoiceNo     = "no"
	ChoiceCancel = "cancel"
)

// BlockEvent is one line of the block log. Every event names its block by
// Session and ID; the rest is a block's.
type BlockEvent struct {
	Event string    `json:"event"`
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	// Session is the board's session the call was made in.
	Session string `json:"session,omitempty"`
	// Tool is pi's own name for the tool, and Args its arguments, each
	// string cut to clipString and tokens redacted.
	Tool      string         `json:"tool,omitempty"`
	MCPServer string         `json:"mcp_server,omitempty"`
	MCPTool   string         `json:"mcp_tool,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	// Repo is the name of the repository the call was made in, without its
	// path.
	Repo     string   `json:"repo,omitempty"`
	Shape    string   `json:"shape,omitempty"`
	Decision string   `json:"decision,omitempty"`
	Layer    string   `json:"layer,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	PDeny    *float64 `json:"p_deny,omitempty"`
	// Brief and Recent are the session's first and latest user messages, as
	// the gate saw them.
	Brief  string   `json:"brief,omitempty"`
	Recent []string `json:"recent,omitempty"`
	// Choice is an EventChoice's answer.
	Choice string `json:"choice,omitempty"`
}

// BlockLogPaths are the board's block log files, oldest first.
func BlockLogPaths(configDir string) []string {
	path := filepath.Join(configDir, BlockLogName)
	return []string{path + ".1", path}
}

// openBlock is one line of a session's open-blocks file: a block waiting on
// what the user does next, or, Closed, one that no longer is.
type openBlock struct {
	ID     string `json:"id"`
	Shape  string `json:"shape,omitempty"`
	Turn   int    `json:"turn,omitempty"`
	Last   string `json:"last,omitempty"`
	Closed bool   `json:"closed,omitempty"`
}

// turn is where a session's conversation stood at a call: how many user
// messages it held, and a digest of the latest one, for an extension that
// does not send the count.
type turn struct {
	n    int
	last string
}

func turnOf(req Request) turn {
	t := turn{n: req.UserTurns}
	if len(req.Recent) > 0 {
		sum := sha256.Sum256([]byte(req.Recent[len(req.Recent)-1]))
		t.last = hex.EncodeToString(sum[:8])
	}
	return t
}

// after reports whether the user has written since b was blocked.
func (t turn) after(b openBlock) bool {
	if t.n > 0 && b.Turn > 0 {
		return t.n > b.Turn
	}
	return t.last != "" && t.last != b.Last
}

// logDecision records the gate's decision d on req: a deny or ask as a block,
// and an allow as the run that overrules the session's earlier blocks of the
// same shape.
func logDecision(configDir, sessionID, statusFile string, req Request, d Decision, home string, now time.Time) {
	t := turnOf(req)
	if d.Decision == Allow {
		if open := readOpenBlocks(statusFile); len(open) != 0 {
			overrule(configDir, sessionID, statusFile, open, ShapeOf(req, home), t, now)
		}
		return
	}
	id := req.ToolUseID
	if id == "" {
		id = randomID()
	}
	shape := ShapeOf(req, home)
	recent := make([]string, len(req.Recent))
	for i, m := range req.Recent {
		recent[i] = clip(RedactTokens(m), clipMessage)
	}
	budget := clipArgs
	args, _ := clipped(req.ToolInput, &budget).(map[string]any)
	appendBlockLog(configDir, BlockEvent{
		Event: EventBlock, ID: id, At: now, Session: sessionID,
		Tool: req.ToolName, MCPServer: req.MCPServer, MCPTool: req.MCPTool, Args: args,
		Repo: repoName(req.Cwd), Shape: shape,
		Decision: d.Decision, Layer: d.Layer, Reason: RedactTokens(d.Reason), PDeny: d.PDeny,
		Brief: clip(RedactTokens(req.Brief), clipMessage), Recent: recent,
	})
	if statusFile != "" {
		appendOpenBlock(statusFile, openBlock{ID: id, Shape: shape, Turn: t.n, Last: t.last})
	}
}

// logChoice records the user's answer at the dialog for block id. The block
// is settled by it; and a yes runs the call, which overrules the session's
// earlier blocks of its shape as an allow would.
func logChoice(configDir, sessionID, statusFile, id, choice string, now time.Time) {
	if id == "" || !slices.Contains([]string{ChoiceYes, ChoiceAlways, ChoiceNo, ChoiceCancel}, choice) {
		return
	}
	appendBlockLog(configDir, BlockEvent{Event: EventChoice, ID: id, At: now, Session: sessionID, Choice: choice})
	open := readOpenBlocks(statusFile)
	i := slices.IndexFunc(open, func(b openBlock) bool { return b.ID == id })
	if i < 0 {
		return
	}
	asked := open[i]
	appendOpenBlock(statusFile, openBlock{ID: id, Closed: true})
	if choice == ChoiceYes || choice == ChoiceAlways {
		overrule(configDir, sessionID, statusFile, slices.Delete(open, i, i+1), asked.Shape, turn{n: asked.Turn, last: asked.Last}, now)
	}
}

// overrule logs each of open of shape blocked before the user's latest
// message t as overruled by a call that ran, and closes it.
func overrule(configDir, sessionID, statusFile string, open []openBlock, shape string, t turn, now time.Time) {
	for _, b := range open {
		if b.Shape != shape || !t.after(b) {
			continue
		}
		appendBlockLog(configDir, BlockEvent{Event: EventRan, ID: b.ID, At: now, Session: sessionID})
		appendOpenBlock(statusFile, openBlock{ID: b.ID, Closed: true})
	}
}

// readOpenBlocks is a session's open blocks, oldest first.
func readOpenBlocks(statusFile string) []openBlock {
	if statusFile == "" {
		return nil
	}
	raw, err := os.ReadFile(statusFile + hooks.PiOpenBlocksSuffix)
	if err != nil {
		return nil
	}
	var out []openBlock
	for line := range bytes.Lines(raw) {
		var b openBlock
		if json.Unmarshal(line, &b) != nil || b.ID == "" {
			continue
		}
		out = slices.DeleteFunc(out, func(o openBlock) bool { return o.ID == b.ID })
		if !b.Closed {
			out = append(out, b)
		}
	}
	return out
}

func appendOpenBlock(statusFile string, b openBlock) {
	path := statusFile + hooks.PiOpenBlocksSuffix
	if info, err := os.Stat(path); err == nil && info.Size() > openBlocksMax && !b.Closed {
		return
	}
	if line, err := json.Marshal(b); err == nil {
		_ = appendJSONLine(path, line)
	}
}

// appendBlockLog adds e to the board's block log, first rotating a log that
// would grow past blockLogMax. Two hooks rotating at once can lose the older
// file; the log is a sample, not a record.
func appendBlockLog(configDir string, e BlockEvent) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	paths := BlockLogPaths(configDir)
	if info, err := os.Stat(paths[1]); err == nil && info.Size()+int64(len(line)) >= blockLogMax {
		_ = os.Rename(paths[1], paths[0])
	}
	_ = appendJSONLine(paths[1], line)
}

// appendJSONLine appends line in one write, so lines from concurrent hooks
// never interleave.
func appendJSONLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ReadBlockLog is every event in the board's block log, oldest first. A line
// it cannot read is skipped.
func ReadBlockLog(configDir string) ([]BlockEvent, error) {
	var out []BlockEvent
	for _, path := range BlockLogPaths(configDir) {
		f, err := os.Open(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		r := bufio.NewReader(f)
		for {
			line, err := r.ReadBytes('\n')
			var e BlockEvent
			if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &e) == nil && e.ID != "" {
				out = append(out, e)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				f.Close()
				return nil, err
			}
		}
		f.Close()
	}
	return out, nil
}

// repoName is the name of the repository dir is in: the base name of the
// nearest directory at or above it holding .git, or "" outside one.
func repoName(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for d := filepath.Clean(dir); ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return filepath.Base(d)
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// clipped is v with each string in it cut to clipString, and all of them
// together to budget, and tokens redacted. Keys are walked in order, so the
// same call is always cut the same way.
func clipped(v any, budget *int) any {
	switch x := v.(type) {
	case string:
		s := clip(RedactTokens(x), min(clipString, max(*budget, 0)))
		*budget -= len(s)
		return s
	case map[string]any:
		out := make(map[string]any, len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			out[k] = clipped(x[k], budget)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = clipped(e, budget)
		}
		return out
	}
	return v
}

// clip cuts s to at most n bytes, on a rune boundary, marking a cut with "…".
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n = max(n-len("…"), 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "gate-" + hex.EncodeToString(b[:])
}

// tokenLike matches the common shapes of an API token.
var tokenLike = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)`)

// RedactTokens is s with anything shaped like an API token replaced.
func RedactTokens(s string) string {
	return tokenLike.ReplaceAllString(s, "<redacted>")
}
