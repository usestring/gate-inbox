package hooks

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// OrphanGrace is how long a session's file must have gone unwritten before
// the sweep may take it. A launch can write its first file before its row is
// listed, and a minute-old file is not one a sweep should race; an hour is
// far past any launch and still clears a deleted session the same day.
const OrphanGrace = time.Hour

// orphanBatch is the most files one sweep takes. The sweep runs on the board's
// event loop, and a directory long unswept held 1,609 of the launch stamps and
// settings files added here, which one pass would unlink in a single stall.
// A backlog drains over the next few sweeps instead; a board kept swept never
// has more than a handful to take, so nothing else notices.
const orphanBatch = 200

// PruneOrphans removes the files deleted sessions left in the hooks
// directory: each session's status log and the stamps beside it, its pending
// AskUserQuestion call, its exit code and its conversation pointer. Remove
// takes only the status file, because a killed session can be revived and
// keeps the rest, and a session deleted from the store (by the archive
// sweep, a failed launch, or the CLI) has no single exit that knows about
// every file.
//
// A file is a session's when the part of its name before the first dot is a
// session id: lowercase hex, eight characters or more. Two families carry the
// id second instead -- the launch stamp compact-launched.<id> and the
// session's own settings file claude-settings.<id>.json -- and are taken by
// the same rule (see sessionOf). Shared files (claude-settings-*.json, the
// MCP configs, the bare claude-settings.json) and directories never match.
// live names every row the store still holds, archived included, since a
// restored row reads its files again.
//
// Unlike a status log, a launch stamp or a settings file is written once at
// launch and never again, so its age says nothing about whether its agent is
// still running. Those two are taken only when nothing else of the session
// was written within the grace either: a row deleted from under a running
// agent keeps writing its status, and its settings stay put.
//
// One sweep takes at most orphanBatch files.
func (m *Manager) PruneOrphans(live map[string]bool, now time.Time) (int, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	var errs []error
	take := func(name string) {
		if err := removeIfExists(filepath.Join(m.dir, name)); err != nil {
			errs = append(errs, err)
			return
		}
		removed++
	}
	// recent are the deleted sessions with a file written inside the grace.
	// stale are the launch stamps and settings files that are old enough to
	// take, held back until the whole directory has been read to say whether
	// their session is still writing.
	recent := map[string]bool{}
	type stampedFile struct{ name, id string }
	var stale []stampedFile
	for _, entry := range entries {
		if removed >= orphanBatch {
			// The grace of a stamp or settings file is judged against what the
			// rest of the directory says, which this pass did not finish
			// reading: those wait for a sweep that does.
			return removed, errors.Join(errs...)
		}
		if !entry.Type().IsRegular() {
			continue
		}
		id, leading, found := sessionOf(entry.Name())
		if !found || live[id] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < OrphanGrace {
			recent[id] = true
			continue
		}
		if !leading {
			stale = append(stale, stampedFile{entry.Name(), id})
			continue
		}
		take(entry.Name())
	}
	for _, file := range stale {
		if removed >= orphanBatch {
			break
		}
		if !recent[file.id] {
			take(file.name)
		}
	}
	return removed, errors.Join(errs...)
}

// sessionOf is the session id a hooks-directory file is named for, and whether
// the id leads the name. Most files lead with it (<id>.status, <id>.ask.json);
// the launch stamp and the session's own settings file name it second, and
// only in the exact shapes the manager writes them: compact-launched.<id> and
// claude-settings.<id>.json. Anything else, a shared file included, names no
// session.
func sessionOf(name string) (id string, leading, ok bool) {
	first, rest, found := strings.Cut(name, ".")
	if !found {
		return "", false, false
	}
	if isSessionID(first) {
		return first, true, true
	}
	switch first {
	case launchedCompactPrefix:
		return rest, false, isSessionID(rest)
	case sessionSettingsPrefix:
		id, ext, found := strings.Cut(rest, ".")
		return id, false, found && ext == "json" && isSessionID(id)
	}
	return "", false, false
}

// isSessionID reports whether name has the shape the board gives a session
// id: four random bytes in hex, or the longer timestamp fallback.
func isSessionID(name string) bool {
	if len(name) < 8 {
		return false
	}
	for _, r := range name {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// RemoveSession deletes every file this directory keeps for id, now rather
// than after OrphanGrace. It is for a session that never had a row and
// never will -- an agent started ahead of demand that nothing claimed
// (package readyagent) -- whose files no poll is waiting to read.
func (m *Manager) RemoveSession(id string) error {
	if id == "" {
		return nil
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		if owner, _, found := sessionOf(entry.Name()); found && owner == id {
			errs = append(errs, removeIfExists(filepath.Join(m.dir, entry.Name())))
		}
	}
	return errors.Join(errs...)
}
