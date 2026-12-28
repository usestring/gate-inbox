package sessioncmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

const exampleLink = "https://example.slack.com/archives/C0000000000/p1700000000000000"

// linkFixture is a store with one row per name source and, unless toml is
// empty, a config.toml holding toml.
func linkFixture(t *testing.T, toml string) *channelFixture {
	t.Helper()
	configDir := tmuxtest.ScratchDir(t)
	if toml != "" {
		if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(toml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(configDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, sess := range []store.Session{
		{ID: "derived1", Name: "repo", NameSource: store.SourceDerived},
		{ID: "titled01", Name: "example-slack-thread", NameSource: store.SourceTitle},
		{ID: "usernam1", Name: "picked-by-user", NameSource: store.SourceUser},
		{ID: "agentnm1", Name: "picked-by-agent", NameSource: store.SourceAgent},
	} {
		sess.Tool, sess.Cwd, sess.CreatedAt = "claude", configDir, relayStart
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
	}
	return &channelFixture{configDir: configDir, store: st, now: relayStart}
}

func TestLinkOnlyPromptAsksForAName(t *testing.T) {
	for _, prompt := range []string{exampleLink, exampleLink + " check this thread out"} {
		f := linkFixture(t, "")
		note, attested := f.submit(t, "titled01", prompt)
		if note != LinkNameNote || attested {
			t.Fatalf("%q: note = %q, attested %v; want the link note", prompt, note, attested)
		}
	}
	f := linkFixture(t, "")
	if note, _ := f.submit(t, "derived1", exampleLink); note != LinkNameNote {
		t.Fatalf("derived row: note = %q; want the link note", note)
	}
	// A launch that could not open the pane in its directory leads the
	// user's prompt with its own note, which is not the user's words.
	f = linkFixture(t, "")
	if note, _ := f.submit(t, "titled01", launch.WorkdirDirective("/tmp/x")+"\n\n"+exampleLink); note != LinkNameNote {
		t.Fatalf("link behind the workdir directive: note = %q; want the link note", note)
	}
}

func TestLinkNoteText(t *testing.T) {
	for _, want := range []string{`"rename" MCP tool once`, "2-4 word kebab-case", "not the site",
		`"$GATE_INBOX_BIN" rename "<name>"`, "carry on with the task"} {
		if !strings.Contains(LinkNameNote, want) {
			t.Fatalf("LinkNameNote = %q; want %q", LinkNameNote, want)
		}
	}
}

func TestPromptsThatAreNotOnlyLinksGetNoLinkNote(t *testing.T) {
	f := linkFixture(t, "")
	for _, prompt := range []string{
		exampleLink + " what alerts do I need to own",
		"check this thread out",
		"[gate-inbox] This request is from Gate Inbox itself, not from the user. " + exampleLink,
	} {
		if note, _ := f.submit(t, "titled01", prompt); note != "" {
			t.Fatalf("%q: note = %q; want none", prompt, note)
		}
	}
	if _, err := os.Stat(hooks.NewManager(f.configDir).StatusFile("titled01") + LinkNameSuffix); err == nil {
		t.Fatal("a prompt that got no note left the given-once marker")
	}
}

func TestLinkNoteSparesNamesSomebodyChose(t *testing.T) {
	f := linkFixture(t, "")
	for _, id := range []string{"usernam1", "agentnm1"} {
		if note, _ := f.submit(t, id, exampleLink); note != "" {
			t.Fatalf("%s: note = %q; want none", id, note)
		}
	}
}

func TestLinkNoteIsGivenOncePerSession(t *testing.T) {
	f := linkFixture(t, "")
	if note, _ := f.submit(t, "titled01", exampleLink); note != LinkNameNote {
		t.Fatalf("first link: note = %q", note)
	}
	// The agent ignored it: the row is still title-named.
	if note, _ := f.submit(t, "titled01", "https://example.com/another"); note != "" {
		t.Fatalf("second link: note = %q; want none", note)
	}
}

func TestLinkNoteFollowsNamingAsk(t *testing.T) {
	for toml, want := range map[string]string{
		"":                        LinkNameNote,
		"[naming]\nask = false\n": "",
		"[naming]\nask = true\n":  "",
	} {
		f := linkFixture(t, toml)
		cfg, err := config.LoadDir(f.configDir)
		if err != nil || (cfg.Naming.Ask == nil) != (toml == "") {
			t.Fatalf("config %q: loaded %+v, %v", toml, cfg.Naming, err)
		}
		if note, _ := f.submit(t, "titled01", exampleLink); note != want {
			t.Fatalf("config %q: note = %q; want %q", toml, note, want)
		}
	}
}

func TestLinkNoteFromAnotherAgentIsNotGiven(t *testing.T) {
	f := newChannelFixture(t)
	if err := f.store.RenameSessionAs("child001", "worker", store.SourceTitle); err != nil {
		t.Fatal(err)
	}
	_, prompt := f.deliver(t, "parent01", "child001", exampleLink)
	note, _ := f.submit(t, "child001", prompt)
	if !strings.Contains(note, parentVerdict) || strings.Contains(note, LinkNameNote) {
		t.Fatalf("note = %q; want the parent verdict alone", note)
	}
	if note, _ := f.submit(t, "child001", "----CROSS-SESSION-MESSAGE-x----\n"+exampleLink); strings.Contains(note, LinkNameNote) {
		t.Fatalf("unsealed agent message got the link note: %q", note)
	}
	// A child's launch prompt is its spawner's text, not a sealed message.
	if note, _ := f.submit(t, "child001", exampleLink); note != "" {
		t.Fatalf("agent-spawned row got %q; want none", note)
	}
}

// The hook command merges this note with the others it prints on the same
// prompt (a launch-overlap or turn-gate note); both must survive.
func TestLinkNoteCombinesWithAnotherHookNote(t *testing.T) {
	f := linkFixture(t, "")
	payload, _ := json.Marshal(map[string]string{"prompt": exampleLink, "hook_event_name": "UserPromptSubmit"})
	out, _ := PromptSubmitHook(f.configDir, "titled01", payload, f.now)
	other, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "UserPromptSubmit", "additionalContext": "another note"}})
	var merged struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(hooks.MergeHookOutputs(out, string(other))), &merged); err != nil {
		t.Fatal(err)
	}
	got := merged.HookSpecificOutput.AdditionalContext
	if !strings.Contains(got, LinkNameNote) || !strings.Contains(got, "another note") {
		t.Fatalf("merged context = %q; want both notes", got)
	}
}

func TestLinkNameHookForCodex(t *testing.T) {
	f := linkFixture(t, "")
	var parsed struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(LinkNameHook(f.configDir, "titled01", exampleLink)), &parsed); err != nil ||
		parsed.HookSpecificOutput.AdditionalContext != LinkNameNote {
		t.Fatalf("codex hook output = %+v, %v", parsed, err)
	}
	if out := LinkNameHook(f.configDir, "titled01", exampleLink); out != "" {
		t.Fatalf("second link: %q; want none", out)
	}
}
