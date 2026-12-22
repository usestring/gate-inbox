package ui

import (
	"slices"
	"strings"
	"testing"
)

// paintPrompt paints the opening block through the memo and again from an
// empty one, fails the test if the two differ, and reports whether the memo
// answered the first paint.
func paintPrompt(t *testing.T, m *Model, step string, width int) (lines []string, hit bool) {
	t.Helper()
	before := m.promptWrap.wrapped
	got := m.promptLines(width)
	after := m.promptWrap.wrapped
	hit = len(before) > 0 && len(after) > 0 && &before[0] == &after[0]
	kept := m.promptWrap
	m.promptWrap = promptWrap{}
	want := m.promptLines(width)
	m.promptWrap = kept
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the memo painted\n%s\nwant\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(got) == 0 {
		t.Fatalf("%s: no opening block", step)
	}
	return got, hit
}

// The opening block wrapped from the memo is what wrapping it afresh would
// draw, through each thing the block reads changing on its own: the prompt,
// the rail's width, the theme, and a prompt slice written in place.
func TestPromptWrapPaintsWhatAFreshWrapWould(t *testing.T) {
	t.Cleanup(func() { applyTheme(themes[0]) })
	m := fleetModel(t, 30, 200, 60)
	sess, _ := m.selected()
	delete(m.firstPrompts, sess.ID)
	setLaunchPrompt(m, sess.ID, longBrief())

	brief, hit := paintPrompt(t, m, "a brief", 59)
	if hit || len(brief) != 1+promptBlockRows {
		t.Fatalf("a brief: hit %v, %d lines, want a fresh wrap cut to %d rows", hit, len(brief), promptBlockRows)
	}
	if _, hit := paintPrompt(t, m, "the brief again", 59); !hit {
		t.Fatal("the brief again was wrapped afresh, not answered from the memo")
	}
	if _, hit := paintPrompt(t, m, "a narrower rail", 45); hit {
		t.Fatal("a narrower rail was answered from the wrap for a wider one")
	}
	paintPrompt(t, m, "the width back", 59)

	applyTheme(themes[themeIndex("solarized dark")])
	themed, hit := paintPrompt(t, m, "another theme", 59)
	if !hit {
		t.Fatal("a theme switch wrapped the prompt again, though only the styles changed")
	}
	if slices.Equal(themed, brief) {
		t.Fatal("the theme switch did not restyle the block, so the step proves nothing")
	}

	m.firstPrompts[sess.ID] = []string{"fix the build", "then run it", "and open a PR"}
	if _, hit := paintPrompt(t, m, "the transcript's opening", 59); hit {
		t.Fatal("the transcript's opening was answered from the brief's wrap")
	}
	m.firstPrompts[sess.ID][1] = "then ship it"
	if _, hit := paintPrompt(t, m, "a prompt written in place", 59); hit {
		t.Fatal("a prompt written in place was answered from the memo")
	}

	for range m.rows {
		m.moveCursor(1)
		if next, ok := m.selected(); ok && next.ID != sess.ID {
			setLaunchPrompt(m, next.ID, "fix the build")
			break
		}
	}
	if _, hit := paintPrompt(t, m, "another session", 59); hit {
		t.Fatal("another session was answered from the last one's wrap")
	}
}
