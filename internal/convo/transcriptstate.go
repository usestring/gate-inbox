package convo

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TranscriptState is whether a Claude conversation's transcript can still be
// resumed from disk.
type TranscriptState int

const (
	// TranscriptPresent is a transcript Claude Code can find, or one whose
	// presence could not be settled, which is left for the CLI to judge.
	TranscriptPresent TranscriptState = iota
	// TranscriptInVault is a transcript gone from Claude Code's projects
	// directory but still held in the transcript vault: a relink puts it back.
	TranscriptInVault
	// TranscriptGone is a transcript in neither place: `claude --resume` on
	// it fails with "No conversation found with session ID".
	TranscriptGone
)

type transcriptRoots struct {
	set        bool
	claudeHome string
	vault      string
}

var (
	rootsMu   sync.Mutex
	rootsOver transcriptRoots
)

// UseTranscriptRoots points every transcript check at claudeHome and vault
// instead of the operator's own. An empty claudeHome turns the check off:
// with nowhere to look, no transcript is reported gone. A test suite whose
// fixtures carry made-up conversation ids sets it once, before any test
// runs; a test of the check itself sets it and restores it with the func it
// returns.
func UseTranscriptRoots(claudeHome, vault string) (restore func()) {
	rootsMu.Lock()
	defer rootsMu.Unlock()
	previous := rootsOver
	rootsOver = transcriptRoots{set: true, claudeHome: claudeHome, vault: vault}
	resetTranscriptCache()
	return func() {
		rootsMu.Lock()
		defer rootsMu.Unlock()
		rootsOver = previous
		resetTranscriptCache()
	}
}

// roots is where Claude Code keeps transcripts and where the vault holds
// them: Claude's own home (CLAUDE_CONFIG_DIR honoured) and the vault the
// guard fills, unless a test moved them.
func roots() (claudeHome, vault string) {
	rootsMu.Lock()
	over := rootsOver
	rootsMu.Unlock()
	if over.set {
		return over.claudeHome, over.vault
	}
	// The vault is a tree of hard links a guard job keeps to every
	// transcript under Claude Code's projects directory, at the same
	// relative paths, so a transcript deleted there is still held here.
	if home, err := os.UserHomeDir(); err == nil {
		vault = filepath.Join(home, ".local", "share", "claude-transcript-vault")
	}
	return ClaudeHome(), vault
}

// ClaudeTranscriptState reports whether the transcript of Claude
// conversation sessionID, last run in cwd, is still there to resume, and
// the path Claude Code would keep it at. A row resumed in another directory
// or through a symlink keeps its transcript under a different project, so a
// miss at the direct path falls back to looking across every project
// (convo.TranscriptFor) before the transcript counts as missing.
func ClaudeTranscriptState(cwd, sessionID string) (string, TranscriptState) {
	claudeHome, vault := roots()
	if claudeHome == "" || sessionID == "" {
		return "", TranscriptPresent
	}
	direct := filepath.Join(claudeHome, "projects", projectDir(resolveDir(cwd)), sessionID+".jsonl")
	if _, err := os.Stat(direct); !errors.Is(err, fs.ErrNotExist) {
		return direct, TranscriptPresent
	}
	if found := TranscriptFor(claudeHome, sessionID, cwd); found != "" {
		return found, TranscriptPresent
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "projects")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A projects directory that cannot be read says nothing about
		// whether the transcript is in it.
		return direct, TranscriptPresent
	}
	if vault != "" && TranscriptFor(vault, sessionID, cwd) != "" {
		return direct, TranscriptInVault
	}
	return direct, TranscriptGone
}

// RestoreClaudeTranscript links a transcript the vault holds back to where
// Claude Code keeps it, at the same path relative to the projects directory,
// the way the guard does on its next pass. A hard link, so the vault and
// the restored file stay one inode and the resumed conversation's appends
// land in both. It returns the restored path.
func RestoreClaudeTranscript(cwd, sessionID string) (string, error) {
	claudeHome, vault := roots()
	if claudeHome == "" || vault == "" {
		return "", errors.New("no Claude home or transcript vault to restore between")
	}
	held := TranscriptFor(vault, sessionID, cwd)
	if held == "" {
		return "", fmt.Errorf("the transcript vault holds no copy of conversation %s", sessionID)
	}
	rel, err := filepath.Rel(filepath.Join(vault, "projects"), held)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("vault copy %s is outside the vault's projects directory", held)
	}
	path := filepath.Join(claudeHome, "projects", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.Link(held, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	resetTranscriptCache()
	return path, nil
}

// transcriptIndexTTL is how long ClaudeTranscriptGone trusts one scan. The
// board asks on every draw for every hibernated Claude row, so it reads one
// index of conversation ids rather than walking the projects per row (178
// rows on one board, against some 250 project directories); a transcript
// that goes or comes back shows within the minute, and a relaunch checks
// again unindexed (resumecheck.CheckTranscript).
const transcriptIndexTTL = time.Minute

type transcriptIndex struct {
	// ids is every conversation with a transcript in Claude's projects or
	// the vault; nil when the projects could not be read, which settles
	// nothing.
	ids map[string]bool
	at  time.Time
}

var (
	indexMu sync.Mutex
	index   transcriptIndex
)

func resetTranscriptCache() {
	indexMu.Lock()
	index = transcriptIndex{}
	indexMu.Unlock()
}

// ClaudeTranscriptGone is ClaudeTranscriptState for a caller that only
// shows a status: whether conversation sessionID has a transcript neither
// in any of Claude's projects nor in the vault, from a scan at most a minute
// old.
func ClaudeTranscriptGone(sessionID string) bool {
	claudeHome, vault := roots()
	if claudeHome == "" || sessionID == "" {
		return false
	}
	now := time.Now()
	indexMu.Lock()
	defer indexMu.Unlock()
	if index.at.IsZero() || now.Sub(index.at) >= transcriptIndexTTL {
		index = transcriptIndex{ids: scanTranscriptIDs(claudeHome, vault), at: now}
	}
	return index.ids != nil && !index.ids[sessionID]
}

// scanTranscriptIDs lists the conversation ids with a transcript at
// <root>/projects/<project>/<id>.jsonl, the depth TranscriptFor looks at,
// under Claude's home and the vault. Nil when Claude's projects exist but
// cannot be listed.
func scanTranscriptIDs(claudeHome, vault string) map[string]bool {
	ids := map[string]bool{}
	if err := addTranscriptIDs(ids, claudeHome); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if vault != "" {
		_ = addTranscriptIDs(ids, vault)
	}
	return ids
}

func addTranscriptIDs(ids map[string]bool, root string) error {
	projects := filepath.Join(root, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return err
	}
	for _, project := range entries {
		if !project.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(projects, project.Name()))
		if err != nil {
			continue
		}
		for _, file := range files {
			if id, ok := strings.CutSuffix(file.Name(), ".jsonl"); ok {
				ids[id] = true
			}
		}
	}
	return nil
}

// resolveDir is dir with its symlinks resolved, as Claude Code records it
// when naming the project, or dir itself when it cannot be resolved.
func resolveDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return dir
}
