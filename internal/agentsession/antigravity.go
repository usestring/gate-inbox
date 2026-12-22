package agentsession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/usestring/gate-inbox/extension"
)

// AntigravityStore is the session_store of Google's Antigravity CLI (agy).
const AntigravityStore = "antigravity"

// antigravityRoot is agy's data directory: conversations/<id>.db holds one
// SQLite file per conversation, and cache/last_conversations.json maps each
// workspace directory to the conversation agy last opened there. agy 1.5.24
// writes that map within a couple of seconds of a launch; its summaries
// database and conversation_metadata.json trail by minutes, so neither is
// read here.
func antigravityRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// captureAntigravity returns the conversation agy opened in cwd for a session
// launched at launchedAt. A fresh launch is the newest conversation in its
// directory, so it is the one last_conversations.json names there, and its
// files were written after the launch. One another session already holds, or
// one untouched since before the launch (the map still naming an older
// conversation), is not taken; the caller retries on the next poll.
func captureAntigravity(root, cwd string, launchedAt time.Time, claimed map[string]bool) (string, bool) {
	id, ok := antigravityLastConversation(root, cwd)
	if !ok || claimed[id] || !extension.ValidSessionID(id) {
		return "", false
	}
	written, ok := antigravityWritten(root, id)
	if !ok || written.Before(launchedAt.Add(-clockSlack)) {
		return "", false
	}
	return id, true
}

// antigravityLastConversation reads the id last_conversations.json holds for
// cwd, comparing directories through their symlinks.
func antigravityLastConversation(root, cwd string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, "cache", "last_conversations.json"))
	if err != nil {
		return "", false
	}
	var last map[string]string
	if err := json.Unmarshal(data, &last); err != nil {
		return "", false
	}
	if id, ok := last[cwd]; ok && id != "" {
		return id, true
	}
	for dir, id := range last {
		if id != "" && extension.SamePath(dir, cwd) {
			return id, true
		}
	}
	return "", false
}

// antigravityWritten is when a conversation's files last changed. SQLite
// leaves a turn in the -wal file until a checkpoint, so it counts too.
func antigravityWritten(root, id string) (time.Time, bool) {
	var newest time.Time
	found := false
	for _, suffix := range []string{".db", ".db-wal"} {
		info, err := os.Stat(filepath.Join(root, "conversations", id+suffix))
		if err != nil {
			continue
		}
		found = true
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest, found
}
