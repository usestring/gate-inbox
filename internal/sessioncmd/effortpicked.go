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

// codexEffortTail is how much of a rollout's end CodexEffortHook reads for
// its last two turns. A turn longer than this shows no change, which writes
// nothing.
const codexEffortTail = 4 << 20

// CodexEffortHook is EffortPickedHook for Codex, from its Stop hook. Codex
// has no plugin to see its /model picker, but its rollout records the level
// each turn ran at (turn_context's effort), so a turn that ran at another
// level than the one before it shows the session moved, the way a Claude
// Code picker shows at the next turn. Plan mode runs at a level of its own
// and is skipped. The rollout must be the thread's own.
func CodexEffortHook(configDir, sessionID, thread, rollout string) {
	if thread == "" || !strings.HasSuffix(filepath.Base(rollout), thread+".jsonl") {
		return
	}
	levels := codexTurnEfforts(rollout)
	if len(levels) < 2 || levels[len(levels)-1] == levels[len(levels)-2] {
		return
	}
	payload, err := json.Marshal(EffortPicked{Effort: levels[len(levels)-1], Seen: true})
	if err != nil {
		return
	}
	EffortPickedHook(configDir, sessionID, payload)
}

// codexTurnEfforts are the levels the default-mode turns near a rollout's
// end ran at, oldest first.
func codexTurnEfforts(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	offset := max(info.Size()-codexEffortTail, 0)
	tail := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(tail, offset); err != nil {
		return nil
	}
	lines := bytes.Split(tail, []byte("\n"))
	if offset > 0 {
		lines = lines[1:]
	}
	var levels []string
	for _, line := range lines {
		if !bytes.Contains(line, []byte(`"turn_context"`)) {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Effort string `json:"effort"`
				Mode   struct {
					Mode string `json:"mode"`
				} `json:"collaboration_mode"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "turn_context" || rec.Payload.Effort == "" {
			continue
		}
		if mode := rec.Payload.Mode.Mode; mode != "" && mode != "default" {
			continue
		}
		levels = append(levels, rec.Payload.Effort)
	}
	return levels
}
