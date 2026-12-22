package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
)

const wakePlaceholder = "waking sleeper on its conversation"

// checkHeld lands one check of the held pane through Update, with the screen
// it read and whether it found the pane settled.
func (m *Model) checkHeld(t testing.TB, screen string, settled bool) tea.Cmd {
	t.Helper()
	updated, cmd := m.Update(wakeHoldCheckMsg{id: m.wakeHold.id, gen: m.wakeHold.gen, screen: screen, at: time.Now(), settled: settled})
	*m = *updated.(*Model)
	return cmd
}

func (m *Model) viewText() string {
	return ansi.Strip(m.View().Content)
}

// Focus on a woken row goes in at once, onto a placeholder: the pane is
// reprinting its conversation, and none of that reaches the screen. The
// focused tick takes no capture of it, and a frame from any other path is
// dropped. The settled screen is what the operator sees first.
func TestFocusOnAWokenRowHoldsItsPaneUntilItSettles(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")

	_, cmd := m.focusSelected()
	m.landRelaunchCmd(t, cmd)

	if m.mode != modeFocus || !m.heldForWake(sess.ID) {
		t.Fatalf("mode %v, held %v: want focus on a held pane", m.mode, m.heldForWake(sess.ID))
	}
	if view := m.viewText(); !strings.Contains(view, wakePlaceholder) {
		t.Fatalf("the held pane shows no placeholder:\n%s", view)
	}
	m.Update(previewTickMsg{})
	if m.focusCapturing {
		t.Fatal("the focused tick captured a pane held while it wakes")
	}
	m.View() // the frame the runtime draws after the tick
	m.setPreviewAt("transcript line 1 of the resumed conversation", time.Now())
	if strings.Contains(m.preview, "transcript") {
		t.Fatal("a reprint frame reached the preview during the hold")
	}

	m.checkHeld(t, "❯ ready for you", true)

	if m.heldForWake(sess.ID) {
		t.Fatal("a settled check left the pane held")
	}
	view := m.viewText()
	if strings.Contains(view, wakePlaceholder) || !strings.Contains(view, "ready for you") {
		t.Fatalf("the release did not put the settled screen up:\n%s", view)
	}
}

// A check that finds the pane still changing holds on and looks again, with
// the screen it read as the one the next must match.
func TestAWakeHoldLooksAgainUntilThePaneSettles(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	_, cmd := m.focusSelected()
	m.landRelaunchCmd(t, cmd)

	if next := m.checkHeld(t, "transcript line 900", false); next == nil {
		t.Fatal("an unsettled check scheduled no next look")
	}
	if !m.heldForWake(sess.ID) || m.wakeHold.last != "transcript line 900" {
		t.Fatalf("held %v, last %q after an unsettled check", m.heldForWake(sess.ID), m.wakeHold.last)
	}

	// The check itself reads the real pane. The test tool is cat, which
	// draws nothing, so the pane never settles.
	msg, ok := m.wakeHoldCheck()().(wakeHoldCheckMsg)
	if !ok || msg.id != sess.ID || msg.gone || msg.settled {
		t.Fatalf("check on a blank pane = %+v", msg)
	}
}

// The hold is bounded: an agent that never settles is shown as it is once
// wakeHoldLimit runs out.
func TestAWakeHoldEndsAtItsLimit(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	_, cmd := m.focusSelected()
	m.landRelaunchCmd(t, cmd)
	m.wakeHold.until = time.Now().Add(-time.Millisecond)

	m.checkHeld(t, "✻ Working for 3s", false)

	if m.heldForWake(sess.ID) || !strings.Contains(m.preview, "Working for 3s") {
		t.Fatalf("held %v, preview %q past the limit", m.heldForWake(sess.ID), m.preview)
	}
}

// Typing into the held pane ends the hold: what the operator typed is theirs
// to see.
func TestTypingIntoAHeldPaneEndsTheHold(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	_, cmd := m.focusSelected()
	m.landRelaunchCmd(t, cmd)

	m.notePaneInput(extension.PaneInput{SessionID: sess.ID, Text: "y", At: time.Now()})

	if m.heldForWake(sess.ID) {
		t.Fatal("input into the held pane left it held")
	}
	// A check already out for the hold lands on nothing.
	if next := m.checkHeld(t, "screen", false); next != nil {
		t.Fatal("a check for an ended hold scheduled another")
	}
}

// An attach on a woken row waits for the pane to settle, then goes in.
func TestAttachingAWokenRowWaitsForItsPaneToSettle(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")

	_, wake := m.attachSelected()
	m.landRelaunchCmd(t, wake)

	if m.attachedID != "" || !m.heldForWake(sess.ID) || !m.wakeHold.attach {
		t.Fatalf("attached %q, held %v: want the attach waiting on the hold", m.attachedID, m.heldForWake(sess.ID))
	}
	// The attach key again while it waits joins the same attach.
	if _, again := m.attachSelected(); again != nil || m.attachedID != "" {
		t.Fatal("a second attach went in mid-reprint")
	}

	if attach := m.checkHeld(t, "❯ ", true); attach == nil || m.attachedID != sess.ID {
		t.Fatalf("the settled pane was not attached (attached %q)", m.attachedID)
	}
}

// An operator who moved off the row while it settled is left where they
// went; the attach does not follow them.
func TestAWaitingAttachDoesNotFollowAnOperatorWhoMovedOn(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	createSession(t, m, "elsewhere", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "sleeper")

	_, wake := m.attachSelected()
	m.landRelaunchCmd(t, wake)
	m.selectSessionRow(t, "elsewhere")
	m.checkHeld(t, "❯ ", true)

	if m.attachedID != "" || m.heldForWake(sess.ID) {
		t.Fatalf("attached %q, held %v after the operator moved on", m.attachedID, m.heldForWake(sess.ID))
	}
}

// A pane that went away mid-hold ends it without an attach into nothing.
func TestAWakeHoldOnAPaneThatWentAwayEndsWithoutAttaching(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	_, wake := m.attachSelected()
	m.landRelaunchCmd(t, wake)

	updated, cmd := m.Update(wakeHoldCheckMsg{id: sess.ID, gen: m.wakeHold.gen, gone: true})
	*m = *updated.(*Model)

	if cmd != nil || m.attachedID != "" || m.heldForWake(sess.ID) {
		t.Fatalf("cmd %v, attached %q, held %v for a gone pane", cmd != nil, m.attachedID, m.heldForWake(sess.ID))
	}
}

// Settled is the relaunch queue's at-its-prompt, on a screen that stopped
// changing: a reprint passing a prompt-shaped line mid-stream is not it.
func TestWakeSettled(t *testing.T) {
	m := buildModel(t)
	const prompt = "> earlier question\nanswer\n\n❯ \n"
	cases := []struct {
		name       string
		tool       string
		last, now  string
		wantSettle bool
	}{
		{"blank pane", "claude", "", "", false},
		{"still changing", "claude", "transcript line 1", "transcript line 2", false},
		{"stable, no composer configured", "claude", "done\n", "done\n", true},
		{"stable without its composer", "claude-hooked", "transcript\n", "transcript\n", false},
		{"composer drawn but still changing", "claude-hooked", "transcript\n", prompt, false},
		{"at its prompt", "claude-hooked", prompt, prompt, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			composer := m.cfg.Tools[c.tool].ActivityCutoff != ""
			if got := wakeSettled(m.engine, c.tool, composer, c.last, c.now); got != c.wantSettle {
				t.Fatalf("wakeSettled = %v, want %v", got, c.wantSettle)
			}
		})
	}
}
