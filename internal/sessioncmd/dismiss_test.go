package sessioncmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/store"
)

// dismissConfig is sessionConfig with dismiss keys on the echoer tool every
// test child runs. sessionConfig itself leaves them off, which is the tool
// with no safe dismiss.
var dismissConfig = strings.Replace(sessionConfig, `[tools.echoer]
command = "echo"
`, `[tools.echoer]
command = "echo"
dismiss_keys = ["Escape"]
`, 1)

// cancellingScript paints a dialog and, on Escape, clears it and rests at
// its prompt, the way Claude Code does when a question is cancelled.
const cancellingScript = `cat "$1"
while IFS= read -rsn1 key; do
  if [[ $key == $'\e' ]]; then
    clear
    printf 'Interrupted by user\n\n❯ \n'
    break
  fi
done
sleep 60
`

// tattlingScript paints its pane and prints a marker if it is ever sent
// Escape, so a test can tell that no key reached it.
const tattlingScript = `cat "$1"
while IFS= read -rsn1 key; do
  if [[ $key == $'\e' ]]; then
    printf '\nGOT-ESCAPE\n'
  fi
done
`

func scriptChild(t *testing.T, h *sessionHarness, parentID, id, pane, script string) store.Session {
	t.Helper()
	path := filepath.Join(t.TempDir(), "child.sh")
	if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return childRunning(t, h, parentID, id, "held-"+id, pane, "bash "+path+" %s")
}

func dismissedRows(t *testing.T, h *sessionHarness, id string) []store.DialogAnswer {
	t.Helper()
	rows, err := h.store.AnswersFor(id, "")
	if err != nil {
		t.Fatalf("AnswersFor: %v", err)
	}
	return rows
}

// The case this exists for: a session the caller did not spawn, stuck on a
// question, with a message queued behind it. Dismissal reaches it whoever
// owns it, reads back that the dialog went, records who did it, and the
// message is queued for a session now at rest.
func TestDismissClearsADialogOnAnySessionButTheCallersOwn(t *testing.T) {
	for _, owner := range []struct{ name, parent string }{
		{"nobody's child", ""},
		{"another session's child", "feedface"},
		{"the caller's own child", "self"},
	} {
		t.Run(owner.name, func(t *testing.T) {
			h := newSessionHarnessWithConfig(t, dismissConfig)
			parent := owner.parent
			switch parent {
			case "self":
				parent = h.caller.ID
			case "feedface":
				if err := h.store.CreateSession(store.Session{ID: parent, Name: "other-parent", Tool: "echoer",
					Cwd: t.TempDir(), Group: "backend"}); err != nil {
					t.Fatalf("create other parent: %v", err)
				}
			}
			other := scriptChild(t, h, parent, "other001", answerPane, cancellingScript)
			dismissed, err := h.sessions.Dismiss(h.caller.ID, other.ID, "Carry on with the census across every storefront.", "census")
			if err != nil {
				t.Fatalf("Dismiss: %v", err)
			}
			if !dismissed.Dismissed || !dismissed.Verified || dismissed.Keys != "Escape" {
				t.Fatalf("dismissed %+v, want Escape sent and the dialog read back gone", dismissed)
			}
			if !strings.Contains(dismissed.Prompt, "Which storefront") {
				t.Errorf("prompt = %q, want the dialog's question", dismissed.Prompt)
			}
			if dismissed.Message == nil || dismissed.Message.MessageID == 0 {
				t.Fatalf("message = %+v, want it queued", dismissed.Message)
			}
			if dismissed.Message.Held != "" {
				t.Errorf("message held: %s; the dialog is gone, so nothing should hold it", dismissed.Message.Held)
			}
			rows := dismissedRows(t, h, other.ID)
			if len(rows) != 1 || rows[0].Mode != store.AnswerDismissed || rows[0].BySession != h.caller.ID ||
				rows[0].State != store.AnswerKeyed || rows[0].Answer != "Escape" {
				t.Fatalf("ledger = %+v, want one keyed dismissal by the caller", rows)
			}
			if line := FormatDismissal(dismissed); !strings.Contains(line, "dismissed the") || !strings.Contains(line, "queued message") {
				t.Errorf("FormatDismissal = %q", line)
			}
		})
	}
}

// With no dialog on the screen, an Escape would stop whatever the session is
// doing. Nothing is sent and nothing recorded; a message still goes in the
// queue, since that is the ordinary send.
func TestDismissSendsNothingWhenNoDialogIsShowing(t *testing.T) {
	h := newSessionHarnessWithConfig(t, dismissConfig)
	other := scriptChild(t, h, "", "other002", "Working on the census\n❯ \n", tattlingScript)
	dismissed, err := h.sessions.Dismiss(h.caller.ID, other.ID, "Also cover Japan.", "")
	if err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	if dismissed.Dismissed || dismissed.Keys != "" || !strings.Contains(dismissed.Note, "no dialog") {
		t.Fatalf("dismissed %+v, want nothing sent and a note saying no dialog showed", dismissed)
	}
	if dismissed.Message == nil || dismissed.Message.MessageID == 0 {
		t.Fatalf("message = %+v, want it queued all the same", dismissed.Message)
	}
	assertNoEscape(t, h, other.ID)
	if rows := dismissedRows(t, h, other.ID); len(rows) != 0 {
		t.Fatalf("ledger = %+v, want nothing recorded", rows)
	}
}

func TestDismissRefusesTheCallersOwnSession(t *testing.T) {
	h := newSessionHarnessWithConfig(t, dismissConfig)
	_, err := h.sessions.Dismiss(h.caller.ID, h.caller.ID, "", "")
	if !errors.Is(err, errDismissRefused) || !strings.Contains(err.Error(), "this session") {
		t.Fatalf("Dismiss err = %v, want self refused", err)
	}
}

// A CLI with no dismiss_keys has no known key that declines without
// answering, so the call is refused before anything is read or queued.
func TestDismissRefusesAToolWithoutDismissKeys(t *testing.T) {
	h := newSessionHarness(t)
	other := scriptChild(t, h, "", "other003", answerPane, tattlingScript)
	_, err := h.sessions.Dismiss(h.caller.ID, other.ID, "Carry on.", "")
	if !errors.Is(err, errDismissRefused) || !strings.Contains(err.Error(), "dismiss_keys") {
		t.Fatalf("Dismiss err = %v, want a refusal naming dismiss_keys", err)
	}
	assertNoEscape(t, h, other.ID)
	if queued, err := h.store.QueuedCount(other.ID); err != nil || queued != 0 {
		t.Fatalf("queued = %d (%v), want the message left unqueued", queued, err)
	}
}

// A workspace-trust dialog advertises Escape, but Escape there exits the CLI
// and the choice is saved, so it is refused by kind.
func TestDismissRefusesATrustDialog(t *testing.T) {
	h := newSessionHarnessWithConfig(t, dismissConfig)
	other := scriptChild(t, h, "", "other004", dialogFixture(t, "claude-2.1.284-w50-workspace-trust.ansi"), tattlingScript)
	_, err := h.sessions.Dismiss(h.caller.ID, other.ID, "", "")
	if !errors.Is(err, errDismissRefused) || !strings.Contains(err.Error(), "trust dialog") {
		t.Fatalf("Dismiss err = %v, want the trust dialog refused", err)
	}
	assertNoEscape(t, h, other.ID)
}

// The readback is a readback: a pane that ignores the key is reported
// unverified, never as dismissed and gone.
func TestDismissReportsADialogThatStayedAsUnverified(t *testing.T) {
	h := newSessionHarnessWithConfig(t, dismissConfig)
	fastSettle(t)
	other := scriptChild(t, h, "", "other005", answerPane, tattlingScript)
	dismissed, err := h.sessions.Dismiss(h.caller.ID, other.ID, "", "")
	if err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	if !dismissed.Dismissed || dismissed.Verified || !strings.Contains(dismissed.Note, "still on the screen") {
		t.Fatalf("dismissed %+v, want keys sent but not verified", dismissed)
	}
}

func assertNoEscape(t *testing.T, h *sessionHarness, id string) {
	t.Helper()
	time.Sleep(200 * time.Millisecond)
	pane, err := h.driver.CapturePane(id)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if strings.Contains(ansi.Strip(pane), "GOT-ESCAPE") {
		t.Fatalf("an Escape reached the pane:\n%s", pane)
	}
}

// Which dialogs may be sent Escape, read off the real panes in the dialog
// fixtures.
func TestReadDismissableAllowsOnlyDialogsWhoseEscapeDeclines(t *testing.T) {
	for _, tc := range []struct {
		tool, fixture string
		allowed       bool
	}{
		{"claude", "claude-2.1.286-w40-permission-bash.ansi", true},
		{"claude", "claude-2.1.284-w50-prose-single.ansi", true},
		{"claude", "claude-2.1.284-w50-stepper4-first.ansi", true},
		{"claude", "claude-2.1.284-w50-workspace-trust.ansi", false},
		{"claude", "claude-2.1.284-w50-mcp-trust.ansi", false},
		{"codex", "codex/codex-0.157.0-exec-approval-w100.txt", true},
		{"codex", "codex/codex-0.157.0-patch-approval-w100.txt", true},
		{"codex", "codex/codex-0.157.0-mcp-tool-approval-w100.txt", true},
		{"codex", "codex/codex-0.157.0-ask1-w100.txt", true},
		{"codex", "codex/codex-0.157.0-elicit-f1-w100.txt", true},
		{"codex", "codex/codex-0.157.0-trust-w100.txt", false},
		{"codex", "codex/codex-0.157.0-update-prompt-w60.txt", false},
		{"codex", "codex/codex-0.162.1-hook-review.txt", false},
		{"opencode", "opencode/opencode-2.0.3-q1-w100.txt", true},
		{"opencode", "opencode/opencode-2.0.3-perm-bash-w100.txt", false},
		// agy's Escape on a permission dialog is "No, cancel"; on folder
		// trust it is not something this may press.
		{"antigravity", "antigravity/antigravity-1.5.24-permission.txt", true},
		{"antigravity", "antigravity/antigravity-1.5.24-allow-creation.txt", true},
		{"antigravity", "antigravity/antigravity-1.5.24-trust-prompt.txt", false},
		// The board's pi extension draws the gate's permission dialog and
		// AskUserQuestion with "Esc to cancel"; its Escape cancels the call.
		{"pi", "pi-1.5.1-w60-permission-touch.txt", true},
		{"pi", "pi-1.5.1-w160-permission-touch.txt", true},
		{"pi", "pi-ext-w50-permission-sandbox-unavailable.txt", true},
		{"pi", "pi-1.5.1-w80-ask-approval.ansi", true},
		{"pi", "pi-1.5.1-w137-ask-tabs-first.ansi", true},
	} {
		held, ok := readDismissable(tc.tool, dialogFixture(t, tc.fixture))
		if !ok {
			t.Errorf("%s: no dialog read", tc.fixture)
			continue
		}
		if allowed := held.refusal == ""; allowed != tc.allowed {
			t.Errorf("%s: read as %q, allowed=%v (refusal %q), want allowed=%v", tc.fixture, held.kind, allowed, held.refusal, tc.allowed)
		}
	}
	// pi's own select dialogs, its folder-trust prompt and /trust among them, draw
	// "escape/ctrl+c cancel"; this has no reading of what Escape settles
	// there, so it must never send one.
	for _, fixture := range []string{"pi-1.5.1-w100-trust.ansi", "pi-1.5.1-w100-trust-command.ansi"} {
		if held, ok := readDismissable("pi", dialogFixture(t, fixture)); ok && held.refusal == "" {
			t.Errorf("%s: read as a %q that Escape may dismiss", fixture, held.kind)
		}
	}
	// Codex redraws its question's countdown every second; that is still
	// the same dialog, or the check before the keys never matches.
	ticking := dialogFixture(t, "codex/codex-0.157.0-ask1-countdown-w100.txt")
	now, _ := readDismissable("codex", ticking)
	later, _ := readDismissable("codex", strings.Replace(ticking, "in 30s", "in 29s", 1))
	if now.identity != later.identity {
		t.Error("a ticking Codex countdown made the same question read as a new dialog")
	}
	if held, _ := readDismissable("claude", dialogFixture(t, "claude-2.1.284-w50-prose-single.ansi")); held.prompt != "Which rollout path should I take?" {
		t.Errorf("question prompt read as %q, want the question alone", held.prompt)
	}
	if _, ok := readDismissable("claude", "Working on it\n❯ \n"); ok {
		t.Error("a resting prompt read as a dialog")
	}
}
