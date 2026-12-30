package hooks

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

// CompactWindows answers SessionCompactWindow and LaunchedCompactWindow for a
// caller that asks about every session on every pass: the board's poller,
// which reads both files of each unarchived claude session each time round.
// On a board of 473 such sessions that was 946 file reads and 473 JSON
// decodes every two seconds, 36 to 66 ms a pass and 3.7 MB allocated, for
// files that change a few times a day (BenchmarkSyncCompactWindows).
//
// It keeps what it last read of each file and reads the file again only when
// a stat says it may have changed: another inode, size or modification time.
// Several Gate Inbox processes write these files (the board, a launch, the
// priority command, a grant through the MCP server), so nothing here assumes
// the board wrote what it holds. Every writer replaces the file by rename,
// which gives it a new inode, but a freed inode can come back for the next
// file, so the inode alone is not trusted either: a read whose file was
// modified within racyWindow of the stat before it is never served again, as
// git does for an index entry it calls racily clean. A later write could land
// in the same timestamp tick, keep the size and reuse the inode, and nothing
// in a stat would tell the two apart. Once a file has sat unchanged for
// longer than that, any write after the read carries a later time.
//
// Not safe for concurrent use: the poller calls it from its pass, which runs
// one at a time.
type CompactWindows struct {
	m     *Manager
	files map[string]*compactRead
	// now and read stand in for the clock and os.ReadFile in tests.
	now  func() time.Time
	read func(string) ([]byte, error)
}

// racyWindow is how far a file's modification time must be behind the stat
// that read it before the read may be served from memory: wider than the
// timestamp granularity of any filesystem the hooks directory sits on (two
// seconds on FAT, one on HFS+, a scheduler tick on the rest).
const racyWindow = 2 * time.Second

// compactRead is what one file said when last read, and the stat it was read
// under.
type compactRead struct {
	info    fs.FileInfo
	stable  bool
	window  int
	enabled bool
	known   bool
	err     error
	touched bool
}

// CompactWindows is a reader of m's compact-window files for a caller that
// asks on every pass.
func (m *Manager) CompactWindows() *CompactWindows {
	return &CompactWindows{m: m, files: map[string]*compactRead{}, now: time.Now, read: os.ReadFile}
}

// Session is m.SessionCompactWindow(id), read from the file only when it has
// changed since the last read.
func (c *CompactWindows) Session(id string) (int, error) {
	window, _, err := c.SessionAutoCompact(id)
	return window, err
}

// SessionAutoCompact is m.SessionAutoCompact(id), read from the file only
// when it has changed since the last read.
func (c *CompactWindows) SessionAutoCompact(id string) (int, bool, error) {
	path := c.m.SessionSettingsPath(id)
	r := c.load(path, func(raw []byte, r *compactRead) {
		settings, err := parseSessionSettings(path, raw)
		r.window, r.enabled, r.known, r.err = compactWindow(settings), compactEnabled(settings), err == nil, err
	})
	if r == nil {
		return c.m.SessionAutoCompact(id)
	}
	return r.window, r.enabled, r.err
}

// Launched is m.LaunchedCompactWindow(id), read from the stamp only when it
// has changed since the last read.
func (c *CompactWindows) Launched(id string) (int, bool) {
	if checkID(id) != nil {
		return 0, false
	}
	r := c.load(c.m.launchedCompactPath(id), func(raw []byte, r *compactRead) {
		r.window, r.known = launchedCompactWindow(raw)
	})
	if r == nil {
		return c.m.LaunchedCompactWindow(id)
	}
	return r.window, r.known
}

// Sweep forgets every file not asked about since the last sweep, so a session
// that was archived or deleted does not keep its entry.
func (c *CompactWindows) Sweep() {
	for path, r := range c.files {
		if !r.touched {
			delete(c.files, path)
			continue
		}
		r.touched = false
	}
}

// load is path's entry, read again when a stat says it may have changed. A
// missing file has nothing to remember and answers as absent. A stat that
// fails any other way returns nil, and the caller reads the file uncached, so
// the error it reports is the one it always did.
func (c *CompactWindows) load(path string, parse func([]byte, *compactRead)) *compactRead {
	statAt := c.now()
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		delete(c.files, path)
		return &compactRead{}
	}
	if err != nil {
		delete(c.files, path)
		return nil
	}
	if r, ok := c.files[path]; ok && r.stable && unchanged(r.info, info) {
		r.touched = true
		return r
	}
	raw, err := c.read(path)
	if errors.Is(err, fs.ErrNotExist) {
		delete(c.files, path)
		return &compactRead{}
	}
	if err != nil {
		delete(c.files, path)
		return nil
	}
	r := &compactRead{info: info, stable: info.ModTime().Before(statAt.Add(-racyWindow)), touched: true}
	parse(raw, r)
	c.files[path] = r
	return r
}

// unchanged reports whether two stats of one path name the same file at the
// same size and modification time.
func unchanged(was, now fs.FileInfo) bool {
	return os.SameFile(was, now) && was.Size() == now.Size() && was.ModTime().Equal(now.ModTime())
}
