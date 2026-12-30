package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// passTapBounce ages the armed choice and reply past the bounce, as a person
// reading "tap again" would before tapping.
func passTapBounce(m *Model) {
	if !m.askArm.until.IsZero() {
		m.askArm.until = m.askArm.until.Add(-tapBounce)
	}
	if !m.replyArm.until.IsZero() {
		m.replyArm.until = m.replyArm.until.Add(-tapBounce)
	}
}

// A second tap inside the bounce, which is how iOS delivers a double tap, is
// dropped: nothing is answered and the choice stays armed, so the tap after
// it still answers.
func TestADoubleTapDoesNotAnswer(t *testing.T) {
	m, _ := askingPhone(t)
	tapText(t, m, "c  No")
	tapText(t, m, "c  tap again")
	if strings.HasPrefix(m.errBar.text, "picked") {
		t.Fatalf("a double tap answered the dialog: %q", m.errBar.text)
	}
	if !strings.Contains(ansi.Strip(m.lastFrame), "c  tap again: No") {
		t.Fatalf("the bounce dropped the arm:\n%s", ansi.Strip(m.lastFrame))
	}
	passTapBounce(m)
	tapText(t, m, "c  tap again")
	if !strings.HasPrefix(m.errBar.text, "picked C. No") {
		t.Fatalf("the tap after the bounce did not answer: %q", m.errBar.text)
	}
}

// The reply row drops a double tap the same way.
func TestADoubleTapDoesNotSendAReply(t *testing.T) {
	m, _ := restingPhone(t)
	tapTextCmd(t, m, "continue")
	tapTextCmd(t, m, "tap again: continue")
	if m.replyArm.key != "t" {
		t.Fatalf("a double tap sent or dropped the reply: armed %q", m.replyArm.key)
	}
}
