package launch

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// namingAsks are fragments of every note a launch can carry to ask an agent
// for a name, or to tell it the rename command exists. Each survives the
// shell quoting a command-line prompt goes through.
var namingAsks = []string{
	"kebab-case name for the broad feature", // RenameDirective, DeferredRenameDirective
	"This session is already named",         // RenameAvailableNote
}

// assembleEveryWay launches each of the default config's CLIs every way a
// spawn can ask for: with a plain prompt, a slash command and none, auto-named
// or given a name, in the directory it asked for or diverted. It returns every
// text the launch would put in front of the agent, keyed by the case.
func assembleEveryWay(t *testing.T, naming config.Naming) map[string][]string {
	t.Helper()
	cfg, err := config.LoadDir(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	texts := map[string][]string{}
	for name, tool := range cfg.Tools {
		if tool.Shell || tool.Command == "" {
			continue
		}
		for _, prompt := range []string{"do things", "/compact", ""} {
			for _, autoNamed := range []bool{true, false} {
				for _, workdir := range []string{"", "/elsewhere"} {
					plan, err := Assemble(name, naming.LaunchTool(tool), prompt, workdir, autoNamed, "", "")
					if err != nil {
						t.Fatalf("Assemble(%s, %q): %v", name, prompt, err)
					}
					key := name + " prompt=" + prompt
					if autoNamed {
						key += " auto-named"
					}
					if workdir != "" {
						key += " diverted"
					}
					texts[key] = append([]string{plan.Command, plan.LaunchPrompt}, plan.PendingInputs...)
				}
			}
		}
	}
	return texts
}

// With [naming] ask off, the default, no launch of any CLI the default config
// carries asks the agent for a name: not on its command line, not in the
// prompt kept for later, and not in an input queued to type once it starts.
// A deferred rename directive in particular is never queued.
func TestNamingOffLaunchesAskNoCLIForAName(t *testing.T) {
	no := false
	for _, naming := range []config.Naming{{}, {Ask: &no}} {
		texts := assembleEveryWay(t, naming)
		if len(texts) == 0 {
			t.Fatal("the default config launches no CLI")
		}
		for key, launched := range texts {
			for _, text := range launched {
				if text == DeferredRenameDirective {
					t.Errorf("%s queues the deferred rename directive", key)
				}
				for _, ask := range namingAsks {
					if strings.Contains(text, ask) {
						t.Errorf("%s carries naming text %q with ask off:\n%s", key, ask, text)
					}
				}
			}
		}
	}
}

// The test above only means something if a launch with ask on does carry
// the notes it looks for, on the same CLIs.
func TestNamingOnLaunchesCarryTheNotesTheOffTestLooksFor(t *testing.T) {
	yes := true
	found := map[string]bool{}
	deferred := false
	for _, launched := range assembleEveryWay(t, config.Naming{Ask: &yes}) {
		for _, text := range launched {
			deferred = deferred || text == DeferredRenameDirective
			for _, ask := range namingAsks {
				found[ask] = found[ask] || strings.Contains(text, ask)
			}
		}
	}
	for _, ask := range namingAsks {
		if !found[ask] {
			t.Errorf("no launch with ask on carries %q, so the off test proves nothing about it", ask)
		}
	}
	if !deferred {
		t.Error("no launch with ask on queues the deferred rename directive")
	}
}

// A row launched while ask was on can still hold its first prompt, rename
// note and all, until the agent is ready to take it. Once ask is off the
// poller types it through WithoutRenameNote, which must leave exactly what
// a launch with ask off would have queued.
func TestWithoutRenameNoteLeavesWhatALaunchWithAskOffQueues(t *testing.T) {
	const task = "do things"
	for _, note := range []string{"", CoordinationNote} {
		for _, autoNamed := range []bool{true, false} {
			for _, workdir := range []string{"", "/elsewhere"} {
				queued := Prompt(note, task, autoNamed, false)
				want := Prompt(note, task, autoNamed, true)
				if workdir != "" {
					queued = WorkdirDirective(workdir) + "\n\n" + queued
					want = WorkdirDirective(workdir) + "\n\n" + want
				}
				if got := WithoutRenameNote(queued); got != want {
					t.Errorf("note=%t auto-named=%t workdir=%q:\n got %q\nwant %q", note != "", autoNamed, workdir, got, want)
				}
			}
		}
	}
	if got := WithoutRenameNote(task); got != task {
		t.Errorf("WithoutRenameNote(%q) = %q, want it untouched", task, got)
	}
}
