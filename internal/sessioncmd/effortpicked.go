package sessioncmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

// EffortPicked is what the board's Claude Code plugin reports when the
// session itself moves to another reasoning level: Effort the level, "" for
// `/effort auto`, which hands the level back to default_effort. Seen marks a
// level the plugin only saw on the next turn's first request (the /effort
// picker, the /model picker's effort slider) rather than one /effort named.
type EffortPicked struct {
	Effort string `json:"effort"`
	Seen   bool   `json:"seen,omitempty"`
}

// EffortPickedHook records a level a running session moved to on its row, so
// every later launch of it (a restart, a wake, a revive) passes that level
// again (launch.WithEffort). A level the session's CLI does not take is
// dropped, and so is a level only seen that is the default_effort a row with
// no pick of its own launched at: nobody changed it, and freezing it would
// stop the session following the default. Every failure writes nothing.
func EffortPickedHook(configDir, sessionID string, payload []byte) {
	var picked EffortPicked
	if sessionID == "" || json.Unmarshal(payload, &picked) != nil {
		return
	}
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return
	}
	st, err := store.Open(path)
	if err != nil {
		return
	}
	defer st.Close()
	sess, err := st.Get(sessionID)
	if err != nil {
		return
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return
	}
	tool, ok := cfg.Tools[sess.Tool]
	if !ok {
		return
	}
	level := strings.TrimSpace(picked.Effort)
	if level != "" && !slices.Contains(providers.EffortLevels(providers.EffortCLI(sess.Tool, tool)), level) {
		return
	}
	if picked.Seen && sess.Effort == "" && level == strings.TrimSpace(tool.DefaultEffort) {
		return
	}
	if level == sess.Effort {
		return
	}
	_ = st.SetEffort(sessionID, level)
}

// The rollout is read backwards a chunk at a time until the baseline turn
// shows, and no further than codexTurnScan from its end: a few turns run
// past 4 MiB, and a turn longer than the limit shows no change.
const (
	codexTurnChunk = 1 << 20
	codexTurnScan  = 64 << 20
)

// CodexTurnHook is EffortPickedHook and ModelPickedHook for Codex, from its
// Stop hook. Codex has no plugin to see its /model picker, but its rollout
// records the model and level each turn ran on (turn_context), so the
// current turn running on another one than the last earlier turn that
// finished shows the session moved, the way a Claude Code picker shows at
// the next turn. The rollout must be the thread's own.
func CodexTurnHook(configDir, sessionID, thread, rollout string) {
	if thread == "" || !strings.HasSuffix(filepath.Base(rollout), thread+".jsonl") {
		return
	}
	from, to, ok := codexTurnMove(rollout)
	if !ok {
		return
	}
	if from.Effort != "" && to.Effort != "" && from.Effort != to.Effort {
		if payload, err := json.Marshal(EffortPicked{Effort: to.Effort, Seen: true}); err == nil {
			EffortPickedHook(configDir, sessionID, payload)
		}
	}
	if from.Model != "" && to.Model != "" && from.Model != to.Model {
		if payload, err := json.Marshal(ModelPicked{Model: to.Model, Seen: true}); err == nil {
			ModelPickedHook(configDir, sessionID, payload)
		}
	}
}

// codexRan is what a Codex turn ran on.
type codexRan struct{ Effort, Model string }

// codexRecord is the part of a rollout line codexTurnMove reads: a
// turn_context's model and level, or an event_msg that ends a turn.
type codexRecord struct {
	Type    string `json:"type"`
	Payload struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
		Root   string `json:"root_turn_id"`
		Effort string `json:"effort"`
		Model  string `json:"model"`
		Mode   struct {
			Mode string `json:"mode"`
		} `json:"collaboration_mode"`
	} `json:"payload"`
}

// codexTurnMove is what the rollout's last user turn ran on (to) and what
// the last earlier one that finished ran on (from), ok when both are found.
// A turn is its turn_id, however many turn_context records Codex wrote for
// it. Only a top-level turn in the default mode counts: a sub-turn
// (root_turn_id another turn's) and Plan mode run on models and levels of
// their own. An interrupted turn is no baseline, as its Stop never ran.
func codexTurnMove(path string) (from, to codexRan, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return from, to, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return from, to, false
	}
	finished := map[string]bool{}
	current := ""
	// visit reads one line, newest first; true once the baseline is found.
	visit := func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"turn_context"`)) && !bytes.Contains(line, []byte(`"task_complete"`)) {
			return false
		}
		var rec codexRecord
		if json.Unmarshal(line, &rec) != nil || rec.Payload.TurnID == "" {
			return false
		}
		p := rec.Payload
		switch {
		case rec.Type == "event_msg" && p.Type == "task_complete":
			finished[p.TurnID] = true
			return false
		case rec.Type != "turn_context" || p.Effort == "" && p.Model == "":
			return false
		case p.Root != "" && p.Root != p.TurnID:
			return false
		case p.Mode.Mode != "" && p.Mode.Mode != "default":
			return false
		}
		if current == "" {
			current, to = p.TurnID, codexRan{Effort: p.Effort, Model: p.Model}
			return false
		}
		if p.TurnID != current && finished[p.TurnID] {
			from = codexRan{Effort: p.Effort, Model: p.Model}
			return true
		}
		return false
	}
	end := info.Size()
	var carry []byte
	for end > 0 && info.Size()-end < codexTurnScan {
		start := max(end-codexTurnChunk, 0)
		buf := make([]byte, end-start, end-start+int64(len(carry)))
		if _, err := f.ReadAt(buf, start); err != nil {
			return from, to, false
		}
		lines := bytes.Split(append(buf, carry...), []byte("\n"))
		carry = nil
		if start > 0 {
			// The chunk's first line may begin in the one before it.
			carry, lines = lines[0], lines[1:]
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if visit(lines[i]) {
				return from, to, true
			}
		}
		end = start
	}
	return from, to, false
}
