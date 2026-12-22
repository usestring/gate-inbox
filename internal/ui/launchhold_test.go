package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// withPromptTaker adds a tool that stands in for Claude between drawing its
// composer and starting the turn its command-line prompt asks for: it draws
// the composer at once, and takes the prompt up only on Enter, drawing its
// opening lines into the output above a fresh composer. The prompt rides
// the command line as $0, after the script.
func withPromptTaker(t *testing.T, m *Model) {
	t.Helper()
	m.cfg.Tools["prompt-taker"] = config.Tool{
		Command: `sh -c 'printf "❯ "; read go; printf "\033[2J\033[H"; printf "%s\n" "$0" | head -n 3; printf "\n❯ "; exec cat` +
			soleWriter + `'`,
		DefaultStatus:  status.Idle,
		ActivityCutoff: "(?m)^❯",
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	m.poller.tools = m.cfg.Tools
}

// spawnTaker launches a prompt-taker session with prompt and clears its
// launch inputs, so the pass types nothing into the stand-in's read.
func spawnTaker(t *testing.T, m *Model, prompt string) string {
	t.Helper()
	return spawnTool(t, m, "prompt-taker", prompt)
}

// spawnTool is spawnTaker for any stand-in tool.
func spawnTool(t *testing.T, m *Model, tool, prompt string) string {
	t.Helper()
	id, err := m.spawnSessionAs(tool, "", "worker", t.TempDir(), "", prompt, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range sessionPendingInputs(t, m, id) {
		if claimed, err := m.store.ClaimPendingInput(id, input); err != nil || !claimed {
			t.Fatalf("claim fixture launch input: %v", err)
		}
		if consumed, err := m.store.ConsumeClaimedPendingInput(id, input); err != nil || !consumed {
			t.Fatalf("consume fixture launch input: %v", err)
		}
	}
	return id
}

// statusAfterPass runs one capturing pass and reads the row it stored.
func statusAfterPass(t *testing.T, m *Model, id string) string {
	t.Helper()
	var stats passStat
	if _, ok := m.poller.refreshPass(&stats, true).(refreshMsg); !ok {
		t.Fatal("pass failed")
	}
	sess, err := m.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return sess.Status
}

// A parent waits on a child it has just created. Between painting its
// composer and starting the turn its prompt asks for, the child's pane reads
// at rest; the row stays starting until the prompt reaches the pane's
// output, so the wait does not return before the child has begun its task.
func TestAFirstLaunchReadsStartingUntilItTakesUpItsPrompt(t *testing.T) {
	m := buildModel(t)
	withPromptTaker(t, m)
	id := spawnTaker(t, m, "survey the flaky tests and report")
	sess, err := m.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	opening := tmux.MessageOpening(sess.LaunchPrompt)
	if opening == "" {
		t.Fatal("the spawn carried no prompt on its command line")
	}

	settledPane(t, m, id, "❯")
	if got := statusAfterPass(t, m, id); got != status.Starting {
		t.Fatalf("a child with its composer drawn but its prompt not taken up read %q, want %q", got, status.Starting)
	}

	if err := m.tmux.SendKeys(id, "Enter"); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, id, opening)
	if got := statusAfterPass(t, m, id); got == status.Starting {
		t.Fatalf("a child whose prompt reached its output still read %q", got)
	}
}

// A session launched with no prompt has no task to take up: once its pane
// paints, it is at rest.
func TestAPromptlessLaunchReadsIdleOnceItPaints(t *testing.T) {
	m := buildModel(t)
	withPromptTaker(t, m)
	id := spawnTaker(t, m, "")

	settledPane(t, m, id, "❯")
	if got := statusAfterPass(t, m, id); got != status.Idle {
		t.Fatalf("a promptless launch read %q once painted, want %q", got, status.Idle)
	}
}

func TestAwaitsLaunchPromptHoldsOnlyAFirstLaunchAtRest(t *testing.T) {
	m := buildModel(t)
	withPromptTaker(t, m)
	m.cfg.Tools["no-cutoff"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}
	m.poller.tools = m.cfg.Tools

	const prompt = "survey the flaky tests and report"
	composer := "❯ "
	taken := "❯ " + prompt + "\n\n❯ "
	fresh := store.Session{Tool: "prompt-taker", LaunchPrompt: prompt, CreatedAt: time.Now()}
	for _, tc := range []struct {
		name  string
		sess  func(store.Session) store.Session
		pane  string
		state string
		want  bool
	}{
		{"idle before take-up", nil, composer, status.Idle, true},
		{"a turn that finished took its prompt", nil, composer, status.Finished, false},
		{"no composer drawn yet", nil, "Welcome", status.Idle, true},
		{"prompt taken up", nil, taken, status.Idle, false},
		{"a dialog is for the parent", nil, composer, status.Waiting, false},
		{"an error is for the parent", nil, composer, status.Errored, false},
		{"already working", nil, composer, status.Working, false},
		{"no prompt", func(s store.Session) store.Session { s.LaunchPrompt = ""; return s }, composer, status.Idle, false},
		{"typed prompt still owed", func(s store.Session) store.Session {
			s.LaunchPrompt, s.PendingInputs = "", []string{prompt}
			return s
		}, composer, status.Idle, true},
		{"a relaunch resumes", func(s store.Session) store.Session { s.AgentLaunchedAt = time.Now(); return s }, composer, status.Idle, false},
		{"past the grace", func(s store.Session) store.Session {
			s.CreatedAt = time.Now().Add(-launchPromptGrace - time.Second)
			return s
		}, composer, status.Idle, false},
		{"a tool with no composer to read", func(s store.Session) store.Session { s.Tool = "no-cutoff"; return s }, composer, status.Idle, false},
	} {
		sess := fresh
		if tc.sess != nil {
			sess = tc.sess(sess)
		}
		if got := m.poller.awaitsLaunchPrompt(sess, tc.pane, tc.state); got != tc.want {
			t.Errorf("%s: awaitsLaunchPrompt = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Claude paints its launch prompt the moment it takes it up, then runs its
// UserPromptSubmit hooks under a bare spinner ("✢ Clauding…") that no working
// rule reads. Until the hook reports that turn, the newest line in its log is
// the idle SessionStart wrote, so the pane and the hook both read at rest. A
// parent's first wait on a child created on this machine returned reached
// and idle on exactly that frame, before the child had done anything.
func TestAFirstLaunchStaysStartingUntilItsHookReportsTheTurn(t *testing.T) {
	m := buildModel(t)
	withHookedTaker(t, m)
	const prompt = "survey the flaky tests and report"
	id := spawnTool(t, m, "hooked-taker", prompt)
	appendHookLog(t, m, id, status.Idle+" SessionStart\n")

	settledPane(t, m, id, "❯")
	if got := statusAfterPass(t, m, id); got != status.Starting {
		t.Fatalf("a child with its prompt not yet taken up read %q, want %q", got, status.Starting)
	}

	if err := m.tmux.SendKeys(id, "Enter"); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, id, "Clauding")
	if got := statusAfterPass(t, m, id); got != status.Starting {
		t.Fatalf("a child whose prompt was painted but whose hook has reported no turn read %q, want %q", got, status.Starting)
	}

	appendHookLog(t, m, id, status.Working+" UserPromptSubmit\n")
	if got := statusAfterPass(t, m, id); got != status.Working {
		t.Fatalf("a child whose hook reported its turn read %q, want %q", got, status.Working)
	}
}

// Launched through the board, with its plugin hooks, Claude paints its
// launch prompt about half a second before its SessionStart hook writes the
// log's first line, so for a pass or two there is no log at all. The pane
// reads at rest with the prompt taken, and a hold that waited only on an
// idle SessionStart line let the row go idle there; once idle, the hold no
// longer applied, and a parent's first wait on a child created on this
// machine returned reached and idle before the child had done anything.
func TestAFirstLaunchStaysStartingBeforeItsHookLogExists(t *testing.T) {
	m := buildModel(t)
	withHookedTaker(t, m)
	id := spawnTool(t, m, "hooked-taker", "survey the flaky tests and report")

	settledPane(t, m, id, "❯")
	if err := m.tmux.SendKeys(id, "Enter"); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, id, "Clauding")
	if got := statusAfterPass(t, m, id); got != status.Starting {
		t.Fatalf("a child whose prompt was painted before its hook log existed read %q, want %q", got, status.Starting)
	}

	appendHookLog(t, m, id, status.Idle+" SessionStart\n")
	if got := statusAfterPass(t, m, id); got != status.Starting {
		t.Fatalf("a child whose hook log holds only its SessionStart read %q, want %q", got, status.Starting)
	}

	appendHookLog(t, m, id, status.Working+" UserPromptSubmit\n")
	if got := statusAfterPass(t, m, id); got != status.Working {
		t.Fatalf("a child whose hook reported its turn read %q, want %q", got, status.Working)
	}
}

// withHookedTaker adds a prompt-taker whose status comes from Claude's
// hooks: on Enter it paints the prompt under a bare spinner no working rule
// reads, the way Claude does while its UserPromptSubmit hooks run.
func withHookedTaker(t *testing.T, m *Model) {
	t.Helper()
	m.cfg.Tools["hooked-taker"] = config.Tool{
		// No exec: the shell keeps the hook settings on its command line,
		// which is how the board knows the log is still being written.
		Command: `sh -c 'printf "❯ "; read go; printf "\033[2J\033[H"; printf "❯ %s\n\n✢ Clauding…\n\n❯ " "$0"; cat` +
			soleWriter + `'`,
		StatusSource:   hooks.StatusSourceClaude,
		DefaultStatus:  status.Idle,
		ActivityCutoff: "(?m)^❯",
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine, m.poller.engine = engine, engine
	m.poller.tools = m.cfg.Tools
	m.poller.statusSources["hooked-taker"] = hooks.StatusSourceClaude
}
