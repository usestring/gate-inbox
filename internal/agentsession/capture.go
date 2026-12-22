// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

// Package agentsession reads back the conversation id an agent CLI minted
// for a session the manager launched, for tools that do not accept a
// chosen id at launch (codex, opencode, agy). Revive resumes that
// exact id instead of the working directory's most recent conversation, which
// is the wrong one whenever sessions share a directory.
package agentsession

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
)

// clockSlack absorbs small differences between the manager's launch clock
// and the filesystem timestamp on the store entry the CLI writes.
const clockSlack = 10 * time.Second

// codexExcerptLen is how much of each message's head and tail the screen
// check looks for: long enough that two conversations do not share one.
const codexExcerptLen = 80

// Evidence is what a launch knows about its own conversation beyond its
// directory and launch time. Codex and OpenCode capture require a match
// because a fan-out, an adopted pane and a hand-started session can all
// open conversations in one directory within seconds of each other.
type Evidence struct {
	// Prompt is the prompt the session was launched with, empty if none.
	Prompt string
	// Screen is the pane's visible text, empty if it could not be read.
	Screen string
}

// opencodeScanLimit caps how many of the most-recent sessions we inspect per
// capture. `opencode session list` is newest-first, so a just-launched
// session sits near the top; scanning further only spends process spawns.
const opencodeScanLimit = 40

// opencodeCLITimeout bounds each opencode subprocess so a hung CLI cannot
// stall the poll loop.
const opencodeCLITimeout = 15 * time.Second

// opencodeExportHeadBytes is how much of `opencode session export` output to
// read. The payload leads with the session's info block, then streams the
// entire conversation, which for a long session takes far longer than the
// metadata is worth waiting for. Reading a bounded prefix captures the info
// block and lets us stop before the transcript.
const opencodeExportHeadBytes = 64 * 1024

// Capture returns the conversation id a tool wrote for a session launched
// in cwd at or after launchedAt. sessionStore selects the on-disk format
// ("codex", "opencode" or "antigravity"). claimed holds ids already
// bound to other sessions, so two sessions started in one directory do not
// capture the same conversation. It returns ok=false when no confident match
// exists yet; the caller retries on the next poll. evidence is used by codex
// and opencode capture.
func Capture(sessionStore, cwd string, launchedAt time.Time, claimed map[string]bool, evidence Evidence) (string, bool) {
	switch sessionStore {
	case "codex":
		return captureCodex(codexRoot(), cwd, launchedAt, claimed, evidence)
	case "opencode":
		return captureOpencode(cwd, launchedAt, claimed, evidence)
	case AntigravityStore:
		return captureAntigravity(antigravityRoot(), cwd, launchedAt, claimed)
	case "":
		return "", false
	default:
		return captureDriver(sessionStore, cwd, launchedAt, claimed)
	}
}

// Snapshot records every conversation the store currently holds for cwd
// with its last activity time, taken just before a relaunch pane starts.
// Recapture then admits only conversations whose activity outruns what this
// saw, which tells the conversation the picker selected apart from ones that
// merely predate the launch. ok=false when the store cannot be read; the
// relaunch proceeds without a snapshot and recapture refuses to guess.
func Snapshot(sessionStore, cwd string) (map[string]int64, bool) {
	switch sessionStore {
	case "codex":
		cands, err := codexCandidates(codexRoot(), cwd, time.Time{}, nil)
		if err != nil {
			return nil, false
		}
		snapshot := make(map[string]int64, len(cands))
		for _, cand := range cands {
			snapshot[cand.ID] = cand.Updated.UnixNano()
		}
		return snapshot, true
	case "opencode":
		entries, ok := opencodeSessionListJSON(cwd)
		if !ok {
			return nil, false
		}
		snapshot := map[string]int64{}
		for _, e := range entries {
			if e.ID == "" || !extension.SamePath(e.Directory, cwd) {
				continue
			}
			snapshot[e.ID] = e.Updated * int64(time.Millisecond)
		}
		return snapshot, true
	default:
		return nil, false
	}
}

// Recapture returns the conversation a resumed session picked, admitting
// only conversations whose activity outruns the pre-launch snapshot: picking
// an existing conversation shows as activity after the snapshot, where a
// plain launch cutoff would also admit conversations merely predating the
// launch. A nil snapshot or several qualifying conversations refuses rather
// than guess.
func Recapture(sessionStore, cwd string, snapshot map[string]int64, claimed map[string]bool) (string, bool) {
	if snapshot == nil {
		return "", false
	}
	var matched []string
	switch sessionStore {
	case "codex":
		cands, err := codexCandidates(codexRoot(), cwd, time.Time{}, claimed)
		if err != nil {
			return "", false
		}
		for _, cand := range cands {
			if afterSnapshot(snapshot, cand.ID, cand.Updated.UnixNano()) {
				matched = append(matched, cand.ID)
			}
		}
	case "opencode":
		entries, ok := opencodeSessionListJSON(cwd)
		if !ok {
			return "", false
		}
		for _, e := range entries {
			if e.ID == "" || claimed[e.ID] || !extension.SamePath(e.Directory, cwd) {
				continue
			}
			if afterSnapshot(snapshot, e.ID, e.Updated*int64(time.Millisecond)) {
				matched = append(matched, e.ID)
			}
		}
	default:
		return "", false
	}
	if len(matched) != 1 {
		return "", false
	}
	return matched[0], true
}

// afterSnapshot reports whether the conversation's activity postdates what
// the pre-launch snapshot recorded: a conversation the snapshot never saw
// was minted since, and a seen one must have moved since it was recorded.
func afterSnapshot(snapshot map[string]int64, id string, activity int64) bool {
	prev, seen := snapshot[id]
	return !seen || activity > prev
}

// captureDriver asks the extension driver named by sessionStore. A store no
// driver answers is refused at startup and at launch, so here it simply
// captures nothing.
func captureDriver(sessionStore, cwd string, launchedAt time.Time, claimed map[string]bool) (string, bool) {
	driver, ok, err := tooldrivers.Lookup(sessionStore)
	if err != nil || !ok {
		return "", false
	}
	ctx, cancel := tooldrivers.Context()
	defer cancel()
	id, err := driver.CaptureSession(ctx, extension.CaptureRequest{
		Directory:  cwd,
		LaunchedAt: launchedAt,
		Claimed:    func(id string) bool { return claimed[id] },
	})
	if err != nil || id == "" || claimed[id] || !extension.ValidSessionID(id) {
		return "", false
	}
	return id, true
}

func codexRoot() string {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return filepath.Join(home, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions")
}

// runOpencode runs an opencode subcommand from cwd and returns its stdout.
// Reading ids and metadata from opencode's own CLI keeps capture working
// when opencode changes its private on-disk storage layout between releases,
// which a hardcoded store path does not survive. The command runs in cwd
// because `opencode session list` is scoped to the calling directory's
// project, so a session's own conversations only surface from its cwd.
func runOpencode(cwd string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opencodeCLITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "opencode", args...)
	cmd.Dir = cwd
	return cmd.Output()
}

// runOpencodeHead runs an opencode subcommand from cwd and returns at most
// opencodeExportHeadBytes of stdout, killing the process once it has that
// much. `opencode session export` on a long session would otherwise stream
// the whole transcript and blow past the timeout before the leading info
// block is even consumed. A variable so tests can stub the CLI surface per
// version.
var runOpencodeHead = func(cwd string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), opencodeCLITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "opencode", args...)
	cmd.Dir = cwd
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	buf := make([]byte, opencodeExportHeadBytes)
	n, _ := io.ReadFull(pipe, buf)
	cancel()
	_ = cmd.Wait()
	return buf[:n], nil
}

var opencodeIDPattern = regexp.MustCompile(`ses_[A-Za-z0-9]+`)

// opencodeListIDs returns session ids newest-first from `opencode session
// list` run in cwd. A package variable so tests substitute canned output.
var opencodeListIDs = func(cwd string) ([]string, bool) {
	out, err := runOpencode(cwd, "session", "list")
	if err != nil {
		return nil, false
	}
	return dedupeOrdered(opencodeIDPattern.FindAllString(string(out), -1)), true
}

// opencodeListEntry is one row of `opencode session list --format json`,
// which carries the update time snapshot and recapture compare against in
// one subprocess, where the table output keeps only the id. Updated is a
// Unix timestamp in milliseconds.
type opencodeListEntry struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
	Updated   int64  `json:"updated"`
}

// A package variable so tests substitute canned output.
var opencodeSessionListJSON = func(cwd string) ([]opencodeListEntry, bool) {
	out, err := runOpencode(cwd, "session", "list", "--format", "json")
	if err != nil {
		return nil, false
	}
	var entries []opencodeListEntry
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, false
	}
	return entries, true
}

// opencodeSessionExport returns a bounded head of `opencode session export
// <id>` run in cwd: enough for the info block and the opening messages.
// A package variable so tests substitute canned output.
var opencodeSessionExport = func(cwd, id string) ([]byte, bool) {
	out, err := runOpencodeHead(cwd, "session", "export", id)
	return out, err == nil
}

// opencodeSessionMeta returns a session's working directory and creation
// time from `opencode session export <id>` run in cwd. A package variable so
// tests substitute canned output.
var opencodeSessionMeta = func(cwd, id string) (directory string, created time.Time, ok bool) {
	out, ok := opencodeSessionExport(cwd, id)
	if !ok {
		return "", time.Time{}, false
	}
	return parseOpencodeExport(out)
}

// dedupeOrdered removes duplicates while keeping first-seen order.
func dedupeOrdered(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := items[:0]
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// parseOpencodeExport reads directory and creation time from the info block
// of an `opencode session export` payload. The output leads with a human preamble
// and is read only as a prefix, so it extracts just the info object by brace
// matching rather than decoding the whole (possibly truncated) document.
// The directory is nested under location.
func parseOpencodeExport(out []byte) (directory string, created time.Time, ok bool) {
	obj, found := extractInfoObject(out)
	if !found {
		return "", time.Time{}, false
	}
	var info struct {
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
		Time struct {
			Created int64 `json:"created"`
		} `json:"time"`
	}
	if err := json.Unmarshal(obj, &info); err != nil {
		return "", time.Time{}, false
	}
	dir := info.Location.Directory
	if dir == "" {
		return "", time.Time{}, false
	}
	return dir, time.UnixMilli(info.Time.Created), true
}

// extractInfoObject returns the JSON object that follows the "info" key,
// balancing braces so a truncated export prefix still yields a complete info
// object as long as that block was fully read.
func extractInfoObject(out []byte) ([]byte, bool) {
	key := bytes.Index(out, []byte(`"info"`))
	if key < 0 {
		return nil, false
	}
	open := bytes.IndexByte(out[key:], '{')
	if open < 0 {
		return nil, false
	}
	start := key + open
	depth, inString, escaped := 0, false, false
	for i := start; i < len(out); i++ {
		c := out[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return out[start : i+1], true
			}
		}
	}
	return nil, false
}

// captureCodex scans rollout-*.jsonl files, each whose first line is a
// session_meta record carrying the session id and the directory it ran
// in. Activity in an old conversation must not bind it to a new launch.
// A rollout that cannot be read fails the scan rather than capture from a partial list.
//
// A matching launch prompt or visible message must identify one conversation.
// Directory and time only limit the candidates: an older unbound pane must
// not claim the next conversation another pane happens to start there. Keep
// claimed conversations in the match so shared evidence stays ambiguous.
func captureCodex(root, cwd string, launchedAt time.Time, claimed map[string]bool, evidence Evidence) (string, bool) {
	pool, err := codexCandidates(root, cwd, launchedAt.Add(-clockSlack), nil)
	if err != nil {
		return "", false
	}
	if prompt := convo.Normalize(evidence.Prompt); prompt != "" {
		var matched bool
		pool, matched = narrowCodex(pool, func(cand codexCandidate) bool { return codexOpenedOn(cand.Path, prompt) })
		if matched && len(pool) == 1 {
			return pool[0].ID, !claimed[pool[0].ID]
		}
	}
	if screen := convo.Normalize(evidence.Screen); screen != "" {
		var matched bool
		pool, matched = narrowCodex(pool, func(cand codexCandidate) bool { return codexShownOn(cand.Path, screen) })
		if matched && len(pool) == 1 {
			return pool[0].ID, !claimed[pool[0].ID]
		}
	}
	return "", false
}

// narrowCodex keeps the candidates match accepts, or all of them when it
// accepts none; matched reports which.
func narrowCodex(cands []codexCandidate, match func(codexCandidate) bool) (kept []codexCandidate, matched bool) {
	for _, cand := range cands {
		if match(cand) {
			kept = append(kept, cand)
		}
	}
	if len(kept) == 0 {
		return cands, false
	}
	return kept, true
}

// codexOpenedOn reports whether one of the conversation's first prompts
// carries the normalized launch prompt.
func codexOpenedOn(path, prompt string) bool {
	opening, err := search.ReadFirstPrompts(search.Target{Tool: search.ToolCodex, Path: path}, 3)
	if err != nil {
		return false
	}
	for _, text := range opening {
		if strings.Contains(convo.Normalize(text), prompt) {
			return true
		}
	}
	return false
}

// codexShownOn reports whether the normalized screen shows a message from
// the conversation.
func codexShownOn(path, screen string) bool {
	excerpts, err := CodexExcerpts(path)
	if err != nil {
		return false
	}
	for _, excerpt := range excerpts {
		if strings.Contains(screen, excerpt) {
			return true
		}
	}
	return false
}

// CodexExcerpts returns the normalized head and tail of each long message in
// the tail of a Codex rollout, which a pane showing that conversation has on
// screen once the message is drawn.
func CodexExcerpts(path string) ([]string, error) {
	messages, err := search.ReadCodexTail(path)
	if err != nil {
		return nil, err
	}
	var excerpts []string
	for _, message := range messages {
		if band.Has(message.Text) {
			continue
		}
		text := convo.Normalize(message.Text)
		if len(text) < codexExcerptLen {
			continue
		}
		excerpts = append(excerpts, strings.Clone(text[:codexExcerptLen]), strings.Clone(text[len(text)-codexExcerptLen:]))
	}
	return excerpts, nil
}

type codexCandidate struct {
	ID      string
	Path    string
	Created time.Time
	Updated time.Time
}

func codexCandidates(root, cwd string, cutoff time.Time, claimed map[string]bool) ([]codexCandidate, error) {
	if root == "" {
		return nil, os.ErrNotExist
	}
	var cands []codexCandidate
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().Before(cutoff) {
			return nil
		}
		id, metaCwd, created, subagent, err := codexMeta(path)
		if err != nil {
			return err
		}
		// A guardian or a spawned thread writes its own rollout in the parent's
		// directory a moment after it; no pane is running that conversation.
		if id == "" || subagent || !extension.SamePath(metaCwd, cwd) || claimed[id] || !cutoff.IsZero() && (created.IsZero() || created.Before(cutoff)) {
			return nil
		}
		cands = append(cands, codexCandidate{ID: id, Path: path, Created: created, Updated: info.ModTime()})
		return nil
	})
	return cands, err
}

// codexMeta reads the session id and cwd from a rollout's first line. A
// malformed or overlong first line yields no id and no error.
func codexMeta(path string) (id, cwd string, created time.Time, subagent bool, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", time.Time{}, false, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
			return "", "", time.Time{}, false, err
		}
		return "", "", time.Time{}, false, nil
	}
	var line struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			SessionID string    `json:"session_id"`
			ID        string    `json:"id"`
			Timestamp time.Time `json:"timestamp"`
			Cwd       string    `json:"cwd"`
			// Source is a string such as "cli" or "vscode", or an object
			// naming the subagent that wrote the rollout.
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(scanner.Bytes(), &line) != nil || line.Type != "session_meta" {
		return "", "", time.Time{}, false, nil
	}
	id = line.Payload.ID
	if id == "" {
		id = line.Payload.SessionID
	}
	if !extension.ValidSessionID(id) {
		return "", "", time.Time{}, false, nil
	}
	created = line.Payload.Timestamp
	if created.IsZero() {
		created = line.Timestamp
	}
	var source struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	subagent = json.Unmarshal(line.Payload.Source, &source) == nil && len(source.Subagent) > 0
	return id, line.Payload.Cwd, created, subagent, nil
}

// captureOpencode finds the conversation opencode minted for a session
// launched in cwd, reading ids and metadata from opencode's public CLI
// rather than its private storage. It inspects the most-recent sessions and
// keeps those whose directory matches and that were created at or after
// launch.
//
// A matching launch prompt or visible message must identify one
// conversation, as in captureCodex: directory and time only limit the
// candidates. Hand-started panes and subagents open conversations in the
// same directory interleaved with board launches, so picking the earliest
// unclaimed conversation by time alone binds each launch to another
// session's conversation — and shifts every later claim in that directory
// by one. Keep claimed conversations in the match so shared evidence
// stays ambiguous.
func captureOpencode(cwd string, launchedAt time.Time, claimed map[string]bool, evidence Evidence) (string, bool) {
	prompt := convo.Normalize(evidence.Prompt)
	screen := convo.Normalize(evidence.Screen)
	if prompt == "" && screen == "" {
		return "", false
	}
	ids, ok := opencodeListIDs(cwd)
	if !ok {
		return "", false
	}
	cutoff := launchedAt.Add(-clockSlack)
	var pool []opencodeCandidate
	for i, id := range ids {
		if i >= opencodeScanLimit {
			break
		}
		out, ok := opencodeSessionExport(cwd, id)
		if !ok {
			continue
		}
		dir, created, ok := parseOpencodeExport(out)
		if !ok || !extension.SamePath(dir, cwd) || created.Before(cutoff) {
			continue
		}
		prompts, excerpts := opencodeExportTexts(out)
		pool = append(pool, opencodeCandidate{
			id: id, claimed: claimed[id], prompts: prompts, excerpts: excerpts,
		})
	}
	if prompt != "" {
		var matched bool
		pool, matched = narrowOpencode(pool, func(cand opencodeCandidate) bool {
			return opencodeOpenedOn(cand.prompts, prompt)
		})
		if matched && len(pool) == 1 {
			return pool[0].id, !pool[0].claimed
		}
	}
	if screen != "" {
		var matched bool
		pool, matched = narrowOpencode(pool, func(cand opencodeCandidate) bool {
			return opencodeShownOn(cand.excerpts, screen)
		})
		if matched && len(pool) == 1 {
			return pool[0].id, !pool[0].claimed
		}
	}
	return "", false
}

type opencodeCandidate struct {
	id      string
	claimed bool
	// prompts are the candidate's opening user texts, band-filtered.
	prompts []string
	// excerpts are the normalized head and tail of each opening message.
	excerpts []string
}

// narrowOpencode keeps the candidates match accepts, or all of them when it
// accepts none; matched reports which.
func narrowOpencode(cands []opencodeCandidate, match func(opencodeCandidate) bool) (kept []opencodeCandidate, matched bool) {
	for _, cand := range cands {
		if match(cand) {
			kept = append(kept, cand)
		}
	}
	if len(kept) == 0 {
		return cands, false
	}
	return kept, true
}

// opencodeOpenedOn reports whether one of the conversation's opening user
// texts carries the normalized launch prompt.
func opencodeOpenedOn(prompts []string, prompt string) bool {
	for _, text := range prompts {
		if strings.Contains(convo.Normalize(text), prompt) {
			return true
		}
	}
	return false
}

// opencodeShownOn reports whether the normalized screen shows a message
// from the conversation.
func opencodeShownOn(excerpts []string, screen string) bool {
	for _, excerpt := range excerpts {
		if strings.Contains(screen, excerpt) {
			return true
		}
	}
	return false
}

// opencodeExportTexts reads an export prefix's opening messages: the user
// texts a launch prompt is matched against, and head/tail excerpts of each
// message a pane screen is matched against, as CodexExcerpts does for a
// rollout. The prefix ends wherever the byte cap fell, so decoding stops
// at the first incomplete message and keeps what completed.
func opencodeExportTexts(out []byte) (prompts, excerpts []string) {
	data := out
	if at := bytes.Index(out, []byte(`"messages"`)); at >= 0 {
		if open := bytes.IndexByte(out[at:], '['); open >= 0 {
			data = out[at+open:]
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, nil
	}
	addExcerpt := func(text string) {
		if band.Has(text) {
			return
		}
		normalized := convo.Normalize(text)
		if len(normalized) < codexExcerptLen {
			return
		}
		excerpts = append(excerpts,
			strings.Clone(normalized[:codexExcerptLen]),
			strings.Clone(normalized[len(normalized)-codexExcerptLen:]))
	}
	for seen := 0; dec.More() && seen < 8; seen++ {
		var msg struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := dec.Decode(&msg); err != nil {
			break
		}
		switch msg.Type {
		case "user":
			if msg.Text != "" && !band.Has(msg.Text) && len(prompts) < 3 {
				prompts = append(prompts, msg.Text)
			}
			addExcerpt(msg.Text)
		case "assistant":
			addExcerpt(msg.Text)
			for _, item := range msg.Content {
				if item.Type == "text" {
					addExcerpt(item.Text)
				}
			}
		}
	}
	return prompts, excerpts
}

// SessionFile is the file on disk holding a conversation, for a fork_command
// that loads one from a file ({session_file}). Only an extension driver
// named by sessionStore knows one; the built-in stores fork by id.
func SessionFile(sessionStore, id string) (string, error) {
	driver, ok, err := tooldrivers.Lookup(sessionStore)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("session_store %q keeps no conversation in a file a fork can load; {session_file} needs an extension driver's store", sessionStore)
	}
	ctx, cancel := tooldrivers.Context()
	defer cancel()
	path, err := driver.SessionFile(ctx, id)
	if errors.Is(err, errors.ErrUnsupported) {
		return "", fmt.Errorf("the %s driver keeps no conversation in a file a fork can load", sessionStore)
	}
	if err != nil {
		return "", fmt.Errorf("locating conversation %s's file: %w", id, err)
	}
	if path == "" {
		return "", fmt.Errorf("the %s driver found no file for conversation %s", sessionStore, id)
	}
	return path, nil
}
