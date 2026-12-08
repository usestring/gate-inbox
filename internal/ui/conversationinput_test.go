package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func conversationInputModel(t *testing.T, tool, pane string, cursor paneCursor) *Model {
	t.Helper()
	sess := store.Session{ID: "composer", Tool: tool}
	m := &Model{
		engine: liveEngine(t), mode: modeFocus, focusView: focusViewConversation, cursorOn: true,
		rows: []treeRow{{sess: sess}}, preview: pane,
		conversation: &conversationView{key: conversationKey(sess.ID, ""), dirty: true,
			messages: []search.Message{{Role: "assistant", Text: "A shortened reply stays above your input."}}},
	}
	m.pane.forID, m.pane.cursor = sess.ID, cursor
	return m
}

func conversationInputText(lines []contentLine) string {
	rows := make([]string, len(lines))
	for i, line := range lines {
		rows[i] = line.text
	}
	return ansi.Strip(strings.Join(rows, "\n"))
}

func TestConversationFocusHoverUsesVisibleTranscriptAboveComposer(t *testing.T) {
	m := conversationInputModel(t, "codex", "output\n\n› draft\n  model\n", paneCursor{x: 7, y: 2, ok: true})
	c := m.conversation
	c.compact, c.hovered = true, -1
	c.messages = []search.Message{
		{Role: "assistant", Text: strings.Repeat("older line\n", 12)},
		{Role: "user", Text: strings.Repeat("middle line\n", 12)},
		{Role: "assistant", Text: "newest reply"},
	}
	lines := m.previewLines(50, 18, "")
	middleRow := -1
	for row, line := range lines {
		if strings.Contains(ansi.Strip(line.text), "middle line") {
			middleRow = row
			break
		}
	}
	if middleRow < 0 {
		t.Fatal("middle turn is not visible")
	}
	if !m.updateConversationHover(m.pane.box.x+2, m.pane.box.y+middleRow) || c.hovered != 1 {
		t.Fatalf("hovered group = %d, want the visible middle turn", c.hovered)
	}
	m.previewLines(50, 18, "")
	if !m.updateConversationHover(m.pane.box.x+2, m.pane.box.y+c.liveTop) || c.hovered != -1 {
		t.Fatalf("composer hover expanded transcript group %d", c.hovered)
	}
}

func TestConversationFocusPinsEachHarnessComposerAndCaret(t *testing.T) {
	cases := []struct {
		tool, pane string
		cursor     paneCursor
	}{
		{"claude", "tool output\n────────────────────\n❯ draft reply\n  second line\n────────────────────\n  esc to interrupt\n", paneCursor{x: 6, y: 3, ok: true}},
		{"codex", "tool output\n\n› draft reply\n  second line\n\n  gpt-6\n", paneCursor{x: 6, y: 3, ok: true}},
		{"opencode", "tool output\n\n  ┃ draft reply\n  ┃ second line\n  ┃ Build auto\n  ╹▀▀▀▀▀▀▀▀\n  ctrl+p commands\n", paneCursor{x: 8, y: 3, ok: true}},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			m := conversationInputModel(t, tc.tool, tc.pane, tc.cursor)
			m.conversation.offset = 100
			lines := m.previewLines(50, 15, "")
			got := conversationInputText(lines)
			for _, want := range []string{"draft reply", "second line", "shortened reply"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "tool output") {
				t.Fatalf("transcript noise was not compressed:\n%s", got)
			}
			row, col, ok := m.cursorCell(m.pane.box.height)
			if !ok || col != tc.cursor.x || !strings.Contains(ansi.Strip(lines[row].text), "second line") {
				t.Fatalf("caret does not map onto the visible input: row=%d col=%d ok=%v", row, col, ok)
			}
			lit := lines[row].text
			m.cursorOn = false
			dark := m.previewLines(50, 15, "")[row].text
			if lit == dark {
				t.Fatal("input caret does not blink")
			}
			for _, line := range lines {
				if ansi.StringWidth(line.text) > 50 {
					t.Fatalf("row exceeds panel width: %q", line.text)
				}
			}
		})
	}
}

func TestConversationFocusMirrorsCapturedDialogs(t *testing.T) {
	cases := []struct{ tool, file, want string }{
		{"claude", "../dialog/testdata/claude-2.1.284-w40-free-text-typed.ansi", "Enter to select"},
		{"claude", "../dialog/testdata/claude-2.1.286-w40-multiselect.ansi", "Submit"},
		{"claude", "../dialog/testdata/claude-2.1.283-tabs-w44-submit-wrapped.ansi", "Submit"},
		{"claude", "../dialog/testdata/claude-2.1.286-w40-permission-bash.ansi", "Esc to cancel"},
		{"claude", "../status/testdata/claude-trust-prompt.txt", "trust"},
		{"opencode", "testdata/opencode-question-dialog.txt", "enter submit"},
		{"opencode", "../status/testdata/opencode-permission-bash.txt", "Permission required"},
	}
	for _, tc := range cases {
		t.Run(filepath.Base(tc.file), func(t *testing.T) {
			raw, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			m := conversationInputModel(t, tc.tool, string(raw), paneCursor{})
			got := conversationInputText(m.previewLines(200, 80, ""))
			if !strings.Contains(got, tc.want) {
				t.Fatalf("live dialog control %q missing:\n%s", tc.want, got)
			}
			if strings.Contains(got, "shortened reply") {
				t.Fatalf("transcript crowds the live dialog:\n%s", got)
			}
			want := strings.TrimRight(ansi.Strip(string(raw)), "\n")
			for _, row := range strings.Split(want, "\n") {
				if !strings.Contains(got, strings.TrimRight(ansi.Strip(previewLine(row, 200)), " ")) {
					t.Fatalf("captured dialog row disappeared: %q", row)
				}
			}
		})
	}
}

func TestConversationFocusMirrorsCodexQuestionsApprovalsAndUnknownMenus(t *testing.T) {
	for _, pane := range []string{
		"Choose a color.\n\n› 1. Blue\n  2. Red\n\n  tab to add notes | enter to submit answer | esc to interrupt\n",
		"$ echo hello\n\n› 1. Yes, proceed (y)\n  2. No (esc)\n\n  Press enter to confirm or esc to cancel\n",
		"Select a command\n  /model\n  /settings\n  enter to select\n",
	} {
		m := conversationInputModel(t, "codex", pane, paneCursor{x: 2, y: 2, ok: true})
		got := conversationInputText(m.previewLines(80, 20, ""))
		for _, row := range strings.Split(strings.TrimRight(pane, "\n"), "\n") {
			if !strings.Contains(got, row) {
				t.Fatalf("dialog/menu row disappeared: %q\n%s", row, got)
			}
		}
	}
}

// A session stopped on a permission prompt is still read in the shortened
// conversation, with the dialog it must answer drawn under it: answering is
// not a reason to lose the turns above.
func TestConversationFocusKeepsTheConversationAboveAWaitingDialog(t *testing.T) {
	raw, err := os.ReadFile("../dialog/testdata/claude-2.1.286-w40-permission-bash.ansi")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	caret := optionRow(t, ansi.Strip(pane), "1. Yes")
	m := conversationInputModel(t, "claude", pane, paneCursor{x: 6, y: caret, ok: true})
	c := m.conversation
	c.compact, c.hovered = true, -1
	c.messages = []search.Message{
		{Role: "user", Text: strings.Repeat("an older instruction\n", 12)},
		{Role: "assistant", Text: "Shall I run it?"},
	}
	lines := m.previewLines(80, 40, "")
	got := conversationInputText(lines)
	for _, want := range []string{"an older instruction", "more lines", "Bash command", "touch perm-probe.txt", "Do you want to proceed?", "1. Yes", "Esc to cancel"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q is missing from the waiting conversation:\n%s", want, got)
		}
	}
	// The rows above the dialog's own top edge belong to the conversation
	// above, and are not drawn a second time under it.
	for _, noise := range []string{"Use the Bash tool to run exactly", "Creating an empty file named"} {
		if strings.Contains(got, noise) {
			t.Fatalf("live output repeated the turn above the dialog (%q):\n%s", noise, got)
		}
	}
	// The rule the dialog opens on is its top edge, drawn with it rather than
	// left behind with the conversation.
	if c.liveTop >= len(lines) {
		t.Fatalf("the live region starts off the %d rows drawn", len(lines))
	}
	if edge := ansi.Strip(lines[c.liveTop].text); strings.Trim(edge, " ─━╭╮┌┐") != "" {
		t.Fatalf("the dialog is drawn from inside its own top edge: %q", edge)
	}
}

// A dialog too tall to leave the conversation a row to be read in takes the
// pane: whoever is answering it has to see all of it.
func TestConversationFocusYieldsToADialogTallerThanTheConversationAllows(t *testing.T) {
	raw, err := os.ReadFile("../dialog/testdata/claude-2.1.286-w40-permission-bash.ansi")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	caret := optionRow(t, ansi.Strip(pane), "1. Yes")
	m := conversationInputModel(t, "claude", pane, paneCursor{x: 6, y: caret, ok: true})
	c := m.conversation
	c.compact, c.hovered = true, -1
	c.messages = []search.Message{
		{Role: "user", Text: strings.Repeat("an older instruction\n", 12)},
		{Role: "assistant", Text: "Shall I run it?"},
	}
	got := conversationInputText(m.previewLines(80, conversationFloor+8, ""))
	for _, want := range []string{"Bash command", "Do you want to proceed?", "Esc to cancel"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q is missing from the dialog that took the pane:\n%s", want, got)
		}
	}
	if strings.Contains(got, "an older instruction") {
		t.Fatalf("the conversation squeezed the dialog:\n%s", got)
	}
}

// The pane's own dialog is not read into a card as well: a multi-question
// session would otherwise say its question twice.
func TestConversationFocusSkipsTheQuestionCardUnderItsOwnDialog(t *testing.T) {
	raw, err := os.ReadFile("../dialog/testdata/claude-2.1.284-w40-free-text-typed.ansi")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	m := conversationInputModel(t, "claude", pane, paneCursor{x: 6, y: optionRow(t, ansi.Strip(pane), "4. Ship"), ok: true})
	m.askQuestions = map[string][]convo.AskQuestion{"composer": {
		{Question: "Which rollout path should I take?"},
		{Question: "And then?"},
	}}
	m.mode = modeList
	card := m.withQuestionCard([]string{"row"}, 80, 40)
	if len(card) == 1 {
		t.Skip("this pane no longer reads as a question card; the check below needs one")
	}
	m.mode = modeFocus
	if !m.dialogUnderTranscript() {
		t.Fatal("the mirrored dialog was not recognised")
	}
	if over := m.withQuestionCard([]string{"row"}, 80, 40); len(over) != 1 {
		t.Fatalf("a question card was drawn over the dialog itself: %q", over)
	}
}

func optionRow(t *testing.T, pane, option string) int {
	t.Helper()
	for i, row := range strings.Split(pane, "\n") {
		if strings.Contains(row, option) {
			return i
		}
	}
	t.Fatalf("no %q row on the pane:\n%s", option, pane)
	return 0
}

func TestConversationListPreviewDoesNotExposeLiveDraft(t *testing.T) {
	m := conversationInputModel(t, "claude", "❯ unsent draft\n", paneCursor{x: 5, y: 0, ok: true})
	m.mode = modeList
	if got := conversationInputText(m.previewLines(50, 15, "")); strings.Contains(got, "unsent draft") {
		t.Fatalf("list preview exposed unsent input:\n%s", got)
	}
}

func TestConversationFocusRendersCaretOnPromptMarker(t *testing.T) {
	m := conversationInputModel(t, "claude", "❯\n", paneCursor{x: 0, y: 0, ok: true})
	got := conversationInputText(m.previewLines(50, 15, ""))
	if !strings.Contains(got, "❯") || !strings.Contains(got, "shortened reply") {
		t.Fatalf("missing live prompt or conversation:\n%s", got)
	}
}

func TestConversationFocusMouseTargetsOnlyTheLiveComposer(t *testing.T) {
	m := conversationInputModel(t, "opencode", "tool output\n\n  ┃ draft reply\n  ╹▀▀▀▀\n", paneCursor{x: 10, y: 2, ok: true})
	m.previewLines(50, 15, "")
	m.pane.mouse = true
	c := m.conversation
	row := c.liveTop + m.pane.cursor.y - c.liveStart
	if row+m.paneRowOffset(15) != m.pane.cursor.y {
		t.Fatal("mouse row does not map to the live composer")
	}
	box := m.pane.box
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: box.x + 10, Y: box.y + row})
	if !m.pending.active {
		t.Fatal("a composer click was not forwarded to its harness")
	}
	m.pending = pendingClick{}
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: box.x + 10, Y: box.y})
	if m.pending.active || !m.sel.active {
		t.Fatal("a transcript click was sent to the harness instead of selecting text")
	}
}

func TestConversationFocusKeepsWorkingSpinnerWhileReadingOlderTurns(t *testing.T) {
	m := conversationInputModel(t, "codex", "output\n\n› draft\n  model\n", paneCursor{x: 7, y: 2, ok: true})
	m.rows[m.cursor].sess.Status = status.Working
	c := m.conversation
	c.compact, c.hovered, c.offset = true, -1, 30
	c.messages = []search.Message{
		{Role: "assistant", Text: strings.Repeat("older line\n", 12)},
		{Role: "user", Text: strings.Repeat("middle line\n", 12)},
		{Role: "assistant", Text: strings.Repeat("newest line\n", 20)},
	}
	lines := m.previewLines(50, 15, "")
	spinnerRow := -1
	for row, line := range lines {
		if strings.HasPrefix(ansi.Strip(line.text), startupFrames[0]+" working") {
			spinnerRow = row
			break
		}
	}
	if spinnerRow < 0 {
		t.Fatalf("working spinner missing from scrolled focused conversation:\n%s", conversationInputText(lines))
	}
	if m.updateConversationHover(m.pane.box.x+2, m.pane.box.y+spinnerRow) || c.hovered != -1 {
		t.Fatal("hovering the pinned spinner expands a transcript group")
	}
	if got := conversationInputText(lines); !strings.Contains(got, "› draft") {
		t.Fatalf("spinner displaced the composer:\n%s", got)
	}
	if !m.updateConversationHover(m.pane.box.x+2, m.pane.box.y+1) || c.hovered != 0 {
		t.Fatalf("hover no longer maps to the visible older turn: group %d", c.hovered)
	}
	m.Update(startupTickMsg{})
	if got := conversationInputText(m.previewLines(50, 15, "")); !strings.Contains(got, startupFrames[1]+" working") {
		t.Fatalf("focused working spinner did not animate:\n%s", got)
	}
	m.rows[m.cursor].sess.Status = status.Idle
	if got := conversationInputText(m.previewLines(50, 15, "")); strings.Contains(got, " working") || m.needsLoaderTick() {
		t.Fatalf("idle focused conversation retains a spinner:\n%s", got)
	}
}

func TestConversationStreamsBeforeTranscriptIsSaved(t *testing.T) {
	for _, tool := range []string{"claude", "codex", "opencode"} {
		t.Run(tool, func(t *testing.T) {
			prompt := map[string]string{"claude": "❯", "codex": "›", "opencode": "  ┃"}[tool]
			m := conversationInputModel(t, tool, "First streamed words\n\n"+prompt+" unsent draft\n  model\n", paneCursor{x: 6, y: 2, ok: true})
			m.rows[m.cursor].sess.Status = status.Working
			for _, mode := range []mode{modeList, modeFocus} {
				m.mode = mode
				got := conversationInputText(m.previewLines(60, 24, ""))
				for _, want := range []string{"shortened reply", "Live output", "First streamed words"} {
					if !strings.Contains(got, want) {
						t.Fatalf("mode %v missing %q before history is saved:\n%s", mode, want, got)
					}
				}
				if mode == modeList && strings.Contains(got, "unsent draft") {
					t.Fatalf("stream exposes the unsent input:\n%s", got)
				}
			}
			m.preview = strings.Replace(m.preview, "First streamed words", "First streamed words keep arriving", 1)
			got := conversationInputText(m.previewLines(60, 24, ""))
			if !strings.Contains(got, "keep arriving") {
				t.Fatalf("pane refresh did not update the stream:\n%s", got)
			}
			m.rows[m.cursor].sess.Status = status.Idle
			got = conversationInputText(m.previewLines(60, 24, ""))
			if strings.Contains(got, "Live output") || strings.Contains(got, "First streamed words") {
				t.Fatalf("idle conversation retains terminal output:\n%s", got)
			}
		})
	}
}

func TestConversationStreamBoundsAndIdentity(t *testing.T) {
	m := conversationInputModel(t, "codex", strings.Repeat("old output\n", 50)+"latest output\n\n› draft\n", paneCursor{x: 3, y: 52, ok: true})
	m.rows[m.cursor].sess.Status = status.Working
	m.pane.box = paneBox{height: 24, ok: true}
	stream := m.conversationStream(20)
	if len(stream) != 8 || !strings.Contains(strings.Join(stream, "\n"), "latest output") {
		t.Fatalf("stream is not a bounded live tail: %q", stream)
	}
	m.preview = "❯ earlier submitted prompt\nFirst streamed words\nlatest output\n"
	m.pane.cursor.ok = false
	if got := strings.Join(m.conversationStream(40), "\n"); !strings.Contains(got, "latest output") {
		t.Fatalf("an earlier submitted prompt cut off the active stream: %q", got)
	}
	m.pane.forID = "previous-row"
	if got := m.conversationStream(20); len(got) != 0 {
		t.Fatalf("stream contains a previous session's output: %q", got)
	}
}
