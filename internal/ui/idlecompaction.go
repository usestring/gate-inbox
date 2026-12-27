package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/agentsession"
	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Claude Code compacts a resting conversation on its own about an hour after
// its turn ends, before the prompt cache expires, and then sits at its prompt.
// Live 2026-12-27, one session compacted with three background PR watchers
// still running and nothing woke it until the operator came back; another
// read working for hours over a shell it had stopped looking at. Claude wakes
// itself when a background task ends, but a summary written over the context
// that started the task does not always know what to do with the result, and
// a parent waiting on children gets no wake at all until they report.
//
// So the board follows an idle compaction of a session that still had work
// pending with one short prompt. Pending is read from what survived the
// compaction, never from the turn before it: an extension can type a
// keep-alive turn into a resting session minutes before the compaction, and
// that turn's "ok" says nothing about the work behind it.

// idleCompactionTag marks the transcript entry Claude Code writes when it
// compacted while the session was idle.
const idleCompactionTag = "compacted_while_away"

// idleCompactionWindow is how old a compaction may be and still be
// continued. A board meeting this build for the first time finds dozens of
// old ones, mostly sessions that finished and are waiting for the operator,
// and a compaction the holds below kept back that long has an operator
// looking at it anyway.
const idleCompactionWindow = 15 * time.Minute

const idleCompactionPrompt = band.Tag + " Your context was compacted while you were idle. Check the background tasks and child sessions you were waiting on and restart any that died, then continue the unfinished work you were already authorised to do. This is an automatic continuation, not new authorization; preserve existing approval requirements. If everything left waits on the user or an outside event, say so in one line and stop."

// idleCompaction is the newest idle compaction a transcript records.
type idleCompaction struct {
	// ID is the uuid of the entry carrying idleCompactionTag.
	ID string
	At time.Time
	// Tasks is the background tasks the compaction carried over still
	// running: the task_status attachments between the compact_boundary and
	// the tagged entry.
	Tasks []string
	// Resumed is a user or assistant entry written after it: a turn has
	// started since, so the compaction left nothing to continue.
	Resumed bool
}

// The tail first read for the tag, and the most read looking back for its
// boundary. Measured across 183 live transcripts, the boundary sat a median
// 170 KB before the tag and at most 373 KB.
const (
	idleCompactionTail = 64 << 10
	idleCompactionCap  = 4 << 20
)

// readIdleCompaction reads the newest idle compaction off the transcript at
// path. ok is false when the transcript's tail holds none: everything Claude
// writes after the tag on its own is a few small metadata lines, so a tag
// further back than idleCompactionTail is one a turn has since followed.
func readIdleCompaction(path string) (idleCompaction, bool) {
	file, err := os.Open(path)
	if err != nil {
		return idleCompaction{}, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return idleCompaction{}, false
	}
	size := info.Size()
	for window := int64(idleCompactionTail); ; window *= 2 {
		window = min(window, size)
		buf := make([]byte, window)
		if _, err := file.ReadAt(buf, size-window); err != nil && !errors.Is(err, io.EOF) {
			return idleCompaction{}, false
		}
		found, tagged, bounded := scanIdleCompaction(buf, window < size)
		if !tagged {
			return idleCompaction{}, false
		}
		if bounded || window >= size || window >= idleCompactionCap {
			return found, true
		}
	}
}

type compactionEntry struct {
	Type        string    `json:"type"`
	Subtype     string    `json:"subtype"`
	Tag         string    `json:"tag"`
	UUID        string    `json:"uuid"`
	Timestamp   time.Time `json:"timestamp"`
	IsSidechain bool      `json:"isSidechain"`
	Attachment  struct {
		Type   string `json:"type"`
		TaskID string `json:"taskId"`
		Status string `json:"status"`
	} `json:"attachment"`
}

// scanIdleCompaction walks buf's lines from the end. tagged is whether it
// holds a tagged entry, and bounded whether that entry's compact_boundary is
// in buf too, so its task list is whole.
func scanIdleCompaction(buf []byte, partial bool) (found idleCompaction, tagged, bounded bool) {
	lines := bytes.Split(buf, []byte("\n"))
	if partial && len(lines) > 0 {
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if len(line) == 0 {
			continue
		}
		if !tagged {
			// A turn's entries carry the tag only as quoted text, so a line
			// is taken for the marker only once it parses as one.
			if !bytes.Contains(line, []byte(idleCompactionTag)) {
				if !found.Resumed && (bytes.Contains(line, []byte(`"type":"user"`)) || bytes.Contains(line, []byte(`"type":"assistant"`))) {
					var entry compactionEntry
					if json.Unmarshal(line, &entry) == nil && (entry.Type == "user" || entry.Type == "assistant") && !entry.IsSidechain {
						found.Resumed = true
					}
				}
				continue
			}
			var entry compactionEntry
			if json.Unmarshal(line, &entry) != nil || entry.Type != "system" || entry.Tag != idleCompactionTag {
				if entry.Type == "user" || entry.Type == "assistant" {
					found.Resumed = true
				}
				continue
			}
			tagged = true
			found.ID, found.At = entry.UUID, entry.Timestamp
			continue
		}
		if !bytes.Contains(line, []byte(`"compact_boundary"`)) && !bytes.Contains(line, []byte(`"task_status"`)) {
			continue
		}
		var entry compactionEntry
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.Type == "system" && entry.Subtype == "compact_boundary" {
			bounded = true
			break
		}
		if entry.Type == "attachment" && entry.Attachment.Type == "task_status" &&
			(entry.Attachment.Status == "running" || entry.Attachment.Status == "pending") {
			found.Tasks = append(found.Tasks, entry.Attachment.TaskID)
		}
	}
	return found, tagged, bounded
}

// compactionReads caches each transcript's reading by size and mtime, so a
// pass that asks for a resting session pays a stat, not a read.
var compactionReads = struct {
	sync.Mutex
	files map[string]compactionRead
}{files: map[string]compactionRead{}}

type compactionRead struct {
	size  int64
	mod   time.Time
	found idleCompaction
	ok    bool
}

func cachedIdleCompaction(path string) (idleCompaction, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return idleCompaction{}, false
	}
	compactionReads.Lock()
	cached, seen := compactionReads.files[path]
	compactionReads.Unlock()
	if seen && cached.size == info.Size() && cached.mod.Equal(info.ModTime()) {
		return cached.found, cached.ok
	}
	found, ok := readIdleCompaction(path)
	compactionReads.Lock()
	compactionReads.files[path] = compactionRead{size: info.Size(), mod: info.ModTime(), found: found, ok: ok}
	compactionReads.Unlock()
	return found, ok
}

// liveChildren is the sessions spawned by or drawn under sess that are still
// at work or stopped on someone: what a parent resting on its fan-out waits
// for. A child that finished, errored or ended has reported or will be
// reported by its own rest.
func liveChildren(sess store.Session, sessions []store.Session) []string {
	var ids []string
	for _, child := range sessions {
		if child.ID == sess.ID || child.Archived || child.ParentID != sess.ID && child.SpawnedBy != sess.ID {
			continue
		}
		switch child.Status {
		case status.Working, status.Waiting, status.Background, status.Starting, status.Delegating, status.Pending:
			ids = append(ids, child.ID)
		}
	}
	return ids
}

// continuationHeld reports whether something on or about the pane rules out
// typing an automatic continuation into it now: the network down, a dialog
// a hook reported or a rule sees, the operator at the keys, or a draft in the
// composer. Limit recovery and idle-compaction continuation both hold on it.
func (p *poller) continuationHeld(sess store.Session, capture tmux.Capture, clean string) (bool, error) {
	if p.offline() || p.hookDialog(sess) || p.engine.TypingHold(sess.Tool, clean) != "" ||
		p.operatorEcho(sess.ID) || p.operatorTyping(sess, capture.State) {
		return true, nil
	}
	return p.composerCarriesDraft(sess, capture)
}

// maybeContinueIdleCompaction sends idleCompactionPrompt once for the newest
// idle compaction of a resting Claude session that left background tasks or
// live children behind. available is whether this pass may send to the
// session at all: nothing else went in on it and the per-pass budget it
// shares with limit recovery has room.
//
// It does not read the row's status for rest. The pane reads the turn-end
// line over a running shell as working, and the board may read it as
// background, finished or idle; the transcript says whether a turn followed
// the compaction, whatever the row shows.
func (p *poller) maybeContinueIdleCompaction(sess store.Session, sessions []store.Session, heads map[string]store.InboxMessage, capture tmux.Capture, clean, derived string, agentAlive, available bool, now time.Time) (bool, error) {
	if !available || !p.delivery.ContinuesIdleCompactions() || p.statusSources[sess.Tool] != hooks.StatusSourceClaude ||
		sess.AgentSessionID == "" || sess.Archived || !agentAlive || len(sess.PendingInputs) > 0 {
		return false, nil
	}
	switch derived {
	case status.Waiting, status.Errored, status.Starting, status.Dead, status.Hibernating:
		return false, nil
	}
	if _, queued := heads[sess.ID]; queued {
		return false, nil
	}
	path, err := agentsession.ClaudeTranscriptPath(sess.Cwd, sess.AgentSessionID)
	if err != nil {
		return false, nil
	}
	compaction, ok := cachedIdleCompaction(path)
	if !ok || compaction.ID == "" || compaction.Resumed || now.Sub(compaction.At) > idleCompactionWindow ||
		!sess.OperatorAt.Before(compaction.At) {
		return false, nil
	}
	children := liveChildren(sess, sessions)
	if len(compaction.Tasks) == 0 && len(children) == 0 {
		return false, nil
	}
	claimed, err := p.store.IdleCompactionClaimed(sess.ID)
	if err != nil || claimed == compaction.ID {
		return false, err
	}
	if p.engine.ViewportDisplaced(sess.Tool, clean) {
		return false, nil
	}
	if held, err := p.continuationHeld(sess, capture, clean); err != nil || held {
		return false, err
	}
	key := compactionSend(sess.ID)
	if !p.reserveSend(key) {
		return false, nil
	}
	won, err := p.store.CompareIdleCompaction(sess.ID, claimed, compaction.ID)
	if err != nil || !won {
		p.releaseSend(key)
		return false, err
	}
	p.runSend(sess, key, idleCompactionPrompt, func(err error) error {
		if errors.Is(err, tmux.ErrPasteHeld) {
			// Nothing was typed: give the claim back for the next pass.
			_, giveErr := p.store.CompareIdleCompaction(sess.ID, compaction.ID, claimed)
			return giveErr
		}
		if err != nil {
			return fmt.Errorf("idle-compaction continuation for %s was not confirmed; automatic retry suppressed to avoid duplicate input: %w", sess.Name, err)
		}
		logging.Info("idle compaction continuation sent", "session", sess.ID, "compaction", compaction.ID,
			"compacted_at", compaction.At, "tasks", len(compaction.Tasks), "children", len(children))
		return nil
	})
	return true, nil
}

func compactionSend(sessID string) string { return "compaction:" + sessID }
