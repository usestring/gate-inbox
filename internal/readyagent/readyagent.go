// Package readyagent keeps one Claude Code and one Codex agent started ahead
// of the operator's next launch, so New Session can hand over a pane that has
// already booted instead of waiting out a cold start. "The form" below means
// either of New Session's launches: the card's one-key start or the full
// form.
//
// A ready agent is a real launch made early: the board reserves the session
// id (and, for Claude Code, the conversation id) and runs exactly the command
// and environment the form would run for the spec the operator last
// launched, under a tmux name no board listing reads. A launch takes it only
// when the plan it would start with, composed the same way, fingerprints the
// same; anything else ends it and launches cold. The record file is the
// claim: renaming it away is atomic, so two launches can never take one.
//
// It never has a row. Nothing shows it on the board, counts it, or keeps its
// files once it ends, and a board that starts ends any a crash left behind.
package readyagent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Tools is what a ready agent can be started for, by the status source or
// session store that identifies each CLI in the config.
const (
	ToolClaude = "claude"
	ToolCodex  = "codex"
)

// DemandWindow is how recently a CLI must have been launched from the form
// for the board to keep one of it ready: OpenCode's standby rule
// (opencode.StandbyDemandWindow).
const DemandWindow = 3 * time.Hour

// TTL is how long an unclaimed ready agent lives before it is ended, so an
// agent idles for at most this long and starts from files no older. It is
// under the hooks directory's orphan grace, so nothing the agent wrote is
// swept while it might still be claimed.
const TTL = 30 * time.Minute

// claimGrace is how long a claim may hold a pane before a sweep takes the
// pane for one whose launch died between the claim and the rename.
const claimGrace = time.Minute

// Spec is what a launch from the form is fixed to at start, beyond the
// board's own configuration: the fields a ready agent is started for.
type Spec struct {
	// Kind is ToolClaude or ToolCodex (ToolKind): at most one ready agent
	// of each is kept, whatever its tool is named in the config.
	Kind string `json:"kind"`
	// Tool is the tool's name in the config.
	Tool    string `json:"tool"`
	Dir     string `json:"dir"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Account string `json:"account,omitempty"`
	Skip    bool   `json:"skip,omitempty"`
}

// Record is a running ready agent.
type Record struct {
	// ID is the board session id it was started under, which the launch
	// that claims it takes as its own.
	ID string `json:"id"`
	// AgentSessionID is the conversation id it was started under, for a CLI
	// that takes one on its command line.
	AgentSessionID string `json:"agent_session_id,omitempty"`
	Spec           Spec   `json:"spec"`
	// Fingerprint digests the command, environment and context it started
	// with (Fingerprint). No secret is stored: the environment's values are
	// only ever hashed.
	Fingerprint string `json:"fingerprint"`
	// Context is the Context digest it started with, which the warmer
	// checks on every pass: an agent whose files changed under it is
	// ended and started again rather than left for a launch to refuse.
	Context string `json:"context"`
	// CLI is the binary it runs, whose stamp the context carries.
	CLI string `json:"cli,omitempty"`
	// ConfigEnv is where the agent's CLI read its configuration from
	// (ContextInputs.Env), so the warmer checks the same files.
	ConfigEnv map[string]string `json:"config_env,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	// claim is the claim file a launch won this record under (Claim),
	// which Done removes; "" for a record no launch claimed.
	claim string
}

func dir(configDir string) string {
	return filepath.Join(configDir, "ready-agent")
}

func recordPath(configDir, kind string) string {
	return filepath.Join(dir(configDir), kind+".json")
}

// claimPrefix begins the name of every claim file on id's pane. Each claim
// adds a token of its own, so no two claims rename onto one name: a claim
// that lost a race can never overwrite the winner's file, which is what
// keeps the sweep off the winner's pane (Claiming).
func claimPrefix(kind, id string) string {
	return kind + ".claimed-" + id + "."
}

func demandPath(configDir, kind string) string {
	return filepath.Join(dir(configDir), kind+".demand")
}

// NewID mints a board session id in the form the board's own are in.
func NewID() string {
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// Save records rec as tool's ready agent, replacing any record already
// there. The file is written aside and renamed in, so a claim reads either
// the whole record or none.
func Save(configDir string, rec Record) error {
	if err := os.MkdirAll(dir(configDir), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeAtomic(recordPath(configDir, rec.Spec.Kind), data)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// Peek reads tool's ready agent without claiming it.
func Peek(configDir, kind string) (Record, bool) {
	return read(recordPath(configDir, kind))
}

func read(path string) (Record, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, false
	}
	var rec Record
	if json.Unmarshal(data, &rec) != nil || rec.ID == "" {
		return Record{}, false
	}
	return rec, true
}

// Claim takes tool's ready agent for one launch. One past TTL is still
// claimed, so the caller ends it (Fresh) as it would a mismatch. The rename
// is the claim: of two launches racing for the record, exactly one renames
// it, and the other finds none and launches cold. The caller owns the pane
// from here and must call Done once the launch has either taken it or ended
// it.
func Claim(configDir, kind string, now time.Time) (Record, bool) {
	rec, ok := Peek(configDir, kind)
	if !ok {
		return Record{}, false
	}
	return claim(configDir, kind, rec.ID, now)
}

// claim is Claim once it has peeked the record named peeked.
func claim(configDir, kind, peeked string, now time.Time) (Record, bool) {
	token := NewID()
	claimed := filepath.Join(dir(configDir), claimPrefix(kind, peeked)+token)
	if err := os.Rename(recordPath(configDir, kind), claimed); err != nil {
		return Record{}, false
	}
	// Read back from the claimed file: the record may have been replaced
	// between the peek and the rename, and the one renamed is the one won.
	won, ok := read(claimed)
	if !ok {
		os.Remove(claimed)
		return Record{}, false
	}
	if won.ID != peeked {
		named := filepath.Join(dir(configDir), claimPrefix(kind, won.ID)+token)
		if err := os.Rename(claimed, named); err != nil {
			os.Remove(claimed)
			return Record{}, false
		}
		claimed = named
	}
	// Touched so the sweep's grace runs from the claim, not the save.
	_ = os.Chtimes(claimed, now, now)
	won.claim = claimed
	return won, true
}

// Fresh reports whether a claimed record is young enough to take.
func (r Record) Fresh(now time.Time) bool {
	return now.Sub(r.CreatedAt) < TTL
}

// Done releases a claim once the launch that made it has taken the pane or
// ended it.
func Done(rec Record) {
	if rec.claim != "" {
		os.Remove(rec.claim)
	}
}

// Forget drops tool's record if it still names id, as when the warmer ends
// the agent it describes.
func Forget(configDir, kind, id string) {
	if rec, ok := Peek(configDir, kind); ok && rec.ID == id {
		os.Remove(recordPath(configDir, kind))
	}
}

// Claiming reports whether a launch claimed id within claimGrace, so a
// sweep leaves the pane to it.
func Claiming(configDir, id string, now time.Time) bool {
	entries, err := os.ReadDir(dir(configDir))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, claimPrefix(ToolClaude, id)) && !strings.HasPrefix(name, claimPrefix(ToolCodex, id)) {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) < claimGrace {
			return true
		}
	}
	return false
}

// Recorded reports whether id is the ready agent a record names.
func Recorded(configDir, id string) bool {
	for _, kind := range []string{ToolClaude, ToolCodex} {
		if rec, ok := Peek(configDir, kind); ok && rec.ID == id {
			return true
		}
	}
	return false
}

// SweepClaims removes claim files older than claimGrace, left by a launch
// that died between its claim and Done.
func SweepClaims(configDir string, now time.Time) {
	entries, err := os.ReadDir(dir(configDir))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.Contains(entry.Name(), ".claimed-") {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) >= claimGrace {
			os.Remove(filepath.Join(dir(configDir), entry.Name()))
		}
	}
}

// Reset removes every record, claim and demand marker: what a board starting
// does once it has ended the panes they describe. Demand goes too, so a
// board that restarts only keeps an agent ready again after a launch says
// one is wanted.
func Reset(configDir string) error {
	err := os.RemoveAll(dir(configDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// TouchDemand records that the operator just launched spec from the form:
// the window in which one like it is kept ready runs from now, and the next
// one is started for this spec.
func TouchDemand(configDir string, spec Spec) error {
	if err := os.MkdirAll(dir(configDir), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	return writeAtomic(demandPath(configDir, spec.Kind), data)
}

// Demand is the spec tool was last launched with from the form, when that
// was within DemandWindow of now.
func Demand(configDir, kind string, now time.Time) (Spec, bool) {
	path := demandPath(configDir, kind)
	info, err := os.Stat(path)
	if err != nil || now.Sub(info.ModTime()) >= DemandWindow {
		return Spec{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, false
	}
	var spec Spec
	if json.Unmarshal(data, &spec) != nil || spec.Kind != kind {
		return Spec{}, false
	}
	return spec, true
}

var wake = make(chan struct{}, 1)

// Poke wakes the warmer, as a launch from the form does, so the next ready
// agent is started without waiting out its tick.
func Poke() {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Woken is what Poke signals.
func Woken() <-chan struct{} {
	return wake
}
