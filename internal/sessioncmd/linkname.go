package sessioncmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/internal/band"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/sessname"
	"github.com/usestring/gate-inbox/internal/store"
)

// LinkNameSuffix names the marker beside a session's status log saying it
// was given LinkNameNote. It is never cleared: the note is given once per
// session, whether or not the agent acted on it.
const LinkNameSuffix = ".link-name"

// LinkNameNote is what a session whose user's prompt is only a link is told.
// Its conversation title can only name the site ("Slack thread"), and the
// agent is the one thing that learns what the link is about.
const LinkNameNote = `Gate Inbox: your user's message is only a link, so this session's name cannot say what it is ` +
	`about yet. Once you have read the link, call the gate-inbox "rename" MCP tool once with a 2-4 word ` +
	`kebab-case name for its subject (what it discusses, not the site or a word such as thread or link). ` +
	`Only if that tool is not available in this session, run this exact shell command once instead: ` +
	`"$GATE_INBOX_BIN" rename "<name>". Then carry on with the task.`

// linkNameNote is LinkNameNote when sessionID's prompt is only links and the
// session should be told it: its name is still one Gate Inbox chose, no agent
// spawned it, the board's naming setting allows it, and it has not been told
// before. The
// prompt is checked first, with nothing read from disk, since this runs on
// every prompt of every session.
func linkNameNote(configDir, sessionID, prompt string) string {
	// Another agent's message and Gate Inbox's own banded text are not the
	// user's request, whatever they link to. The notes a launch puts ahead
	// of the user's first prompt (a working directory, the coordination
	// note) are not the user's words either.
	if strings.Contains(prompt, band.Tag) || strings.Contains(prompt, crossSessionFence) ||
		parentseal.Tag.MatchString(prompt) || !sessname.OnlyLinks(launch.TypedPrompt(prompt)) {
		return ""
	}
	marker := hooks.NewManager(configDir).StatusFile(sessionID) + LinkNameSuffix
	if _, err := os.Stat(marker); err == nil {
		return ""
	}
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil || !cfg.Naming.AsksAfterLink() {
		return ""
	}
	st, err := store.Open(path)
	if err != nil {
		return ""
	}
	sess, err := st.Get(sessionID)
	st.Close()
	// A session another agent spawned started on that agent's prompt, and
	// its spawner names it.
	if err != nil || sess.SpawnedBy != "" || sess.NameSource != store.SourceDerived && sess.NameSource != store.SourceTitle {
		return ""
	}
	// A marker that cannot be written says nothing, rather than saying it
	// on every prompt.
	if os.MkdirAll(filepath.Dir(marker), 0o755) != nil || hooks.WriteWhole(marker, "") != nil {
		return ""
	}
	return LinkNameNote
}

// LinkNameHook is LinkNameNote as a UserPromptSubmit hook's output, for a
// CLI whose prompt hook does not go through PromptSubmitHook (codex).
func LinkNameHook(configDir, sessionID, prompt string) string {
	note := linkNameNote(configDir, sessionID, prompt)
	if note == "" {
		return ""
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "UserPromptSubmit",
		"additionalContext": note,
	}})
	if err != nil {
		return ""
	}
	return string(out)
}
