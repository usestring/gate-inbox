package agentsession

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
)

// ClaudeTranscriptAge is how long since the conversation last wrote an entry
// to its transcript, or false when there is none to read.
//
// The file's modification time is not that. A running Claude Code process
// touches its transcript about once an hour with nothing new in it: on
// 2026-10-14 a child whose last entry was at 20:26 had its transcript
// modified at 01:01 and 02:01, as had a dozen idle sessions days after their
// last entry. Read by mtime, no transcript ever went quiet for
// status.BackgroundTailTrust, so a turn that ended with "1 shell still
// running" read working for good and its parent was never told it stopped.
// So the age is taken from the newest entry's own timestamp, and from the
// modification time only when the tail holds no timestamped entry.
func ClaudeTranscriptAge(cwd, sessionID string, now time.Time) (time.Duration, bool) {
	if sessionID == "" {
		return 0, false
	}
	path, err := ClaudeTranscriptPath(cwd, sessionID)
	if err != nil {
		return 0, false
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, false
	}
	if written, ok := newestEntryTimeOnce(path, file, info); ok {
		return now.Sub(written), true
	}
	return now.Sub(info.ModTime()), true
}

// The board asks for the age of every row with a background tail on every
// poll, and past an idle compaction the read widens to megabytes. The answer
// depends only on what the file holds, so it is kept until the file changes.
var (
	ageMemoMu sync.Mutex
	ageMemo   = map[string]ageRead{}
)

type ageRead struct {
	size    int64
	mod     time.Time
	written time.Time
	ok      bool
}

func newestEntryTimeOnce(path string, file *os.File, info os.FileInfo) (time.Time, bool) {
	ageMemoMu.Lock()
	read, seen := ageMemo[path]
	ageMemoMu.Unlock()
	if seen && read.size == info.Size() && read.mod.Equal(info.ModTime()) {
		return read.written, read.ok
	}
	written, ok := newestEntryTime(file, info.Size())
	ageMemoMu.Lock()
	ageMemo[path] = ageRead{size: info.Size(), mod: info.ModTime(), written: written, ok: ok}
	ageMemoMu.Unlock()
	return written, ok
}

// newestEntryTime is the latest timestamp on an entry of the conversation
// in the transcript's tail. Metadata lines such as ai-title or
// permission-mode carry none. An idle compaction's entries are not the
// conversation writing (see idleCompactionWindows), so when they are all the
// tail holds the window widens back past them.
func newestEntryTime(file *os.File, size int64) (time.Time, bool) {
	for window := int64(claudeTailBytes); ; window *= 4 {
		offset := max(0, size-window)
		raw := make([]byte, size-offset)
		if _, err := file.ReadAt(raw, offset); err != nil {
			return time.Time{}, false
		}
		lines := strings.Split(string(raw), "\n")
		if offset > 0 && len(lines) > 0 {
			lines = lines[1:]
		}
		newest, compacted := newestOf(lines)
		if !newest.IsZero() || !compacted || offset == 0 || window >= maxAgeWindow {
			return newest, !newest.IsZero()
		}
	}
}

// maxAgeWindow bounds how far back newestEntryTime reads past an idle
// compaction, whose summary, skill listing and tool lists run to megabytes.
const maxAgeWindow = 64 << 20

type ageEntry struct {
	Type             string    `json:"type"`
	Subtype          string    `json:"subtype"`
	Tag              string    `json:"tag"`
	Timestamp        time.Time `json:"timestamp"`
	IsCompactSummary bool      `json:"isCompactSummary"`
}

// spoken is an entry the conversation itself wrote: a prompt, a tool
// result or a reply, rather than a compaction's summary or bookkeeping.
func (e ageEntry) spoken() bool {
	return e.Type == "assistant" || e.Type == "user" && !e.IsCompactSummary
}

// newestOf is the newest timestamp on lines outside an idle compaction, and
// whether lines held an idle compaction at all.
func newestOf(lines []string) (time.Time, bool) {
	entries := make([]ageEntry, 0, len(lines))
	for _, line := range lines {
		var entry ageEntry
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		entries = append(entries, entry)
	}
	skip, windows := idleCompactionWindows(entries)
	var newest time.Time
	for i, entry := range entries {
		if skip[i] || !entry.spoken() && withinAny(entry.Timestamp, windows) {
			continue
		}
		if entry.Timestamp.After(newest) {
			newest = entry.Timestamp
		}
	}
	return newest, len(windows) > 0
}

// Claude Code compacts a conversation left idle about 55 minutes after its
// turn ended, and writes a compact_boundary, the summary, an attachment for
// each file, skill and background task it carries over, and a
// "compacted_while_away" notice. None of it is work: read as such, it
// restarted the quiet clock status.BackgroundTailTrust runs on, so a dead
// shell's tail was believed for an hour longer than any other.
//
// idleCompactionWindows marks the entries from each such notice back to its
// boundary, and the span of time each took. Bookkeeping lines Claude rewrote
// alongside it (pr-link) carry a timestamp within that span. A compaction in
// the middle of a turn writes no notice, and a spoken entry ends the walk back,
// so neither is ever skipped.
func idleCompactionWindows(entries []ageEntry) (map[int]bool, [][2]time.Time) {
	skip := map[int]bool{}
	var windows [][2]time.Time
	for i, entry := range entries {
		if entry.Type != "system" || entry.Tag != "compacted_while_away" {
			continue
		}
		from := entry.Timestamp
		for j := i; j >= 0; j-- {
			if entries[j].spoken() {
				break
			}
			skip[j] = true
			if !entries[j].Timestamp.IsZero() && entries[j].Timestamp.Before(from) {
				from = entries[j].Timestamp
			}
			if entries[j].Type == "system" && entries[j].Subtype == "compact_boundary" {
				break
			}
		}
		windows = append(windows, [2]time.Time{from.Add(-compactionSlack), entry.Timestamp.Add(compactionSlack)})
	}
	return skip, windows
}

// compactionSlack is how far around a compaction's own entries a
// bookkeeping line rewritten with it can fall.
const compactionSlack = 5 * time.Second

func withinAny(at time.Time, windows [][2]time.Time) bool {
	for _, w := range windows {
		if !at.Before(w[0]) && !at.After(w[1]) {
			return true
		}
	}
	return false
}
