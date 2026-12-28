package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worklink"
)

// refPickModel is a board with one session whose conversation is already read, so the picker
// reads that rather than a pane.
func refPickModel(t *testing.T, messages ...string) *Model {
	t.Helper()
	m := &Model{
		width: 100, height: 40, collapsed: map[string]bool{},
		sessions: []store.Session{{
			ID: "s1", Name: "work", Tool: "claude", Status: status.Waiting,
			Cwd: "/repo", AgentSessionID: "agent-1", CreatedAt: time.Now().Add(-time.Minute),
		}},
		conversation: &conversationView{},
	}
	m.rebuildRows()
	sess, _ := m.selected()
	m.conversation.key = m.conversationIdentity(sess)
	for _, text := range messages {
		m.conversation.messages = append(m.conversation.messages, search.Message{Role: "assistant", Text: text})
	}
	captureForLastURL = func(*Model, string) (string, error) {
		t.Fatal("the picker read the pane while a conversation was on hand")
		return "", nil
	}
	t.Cleanup(func() {
		captureForLastURL = func(m *Model, id string) (string, error) { return m.tmux.CaptureJoinedHistory(id, lastURLHistory) }
	})
	return m
}

func targets(rows []refPickRow) []string {
	var out []string
	for _, row := range rows {
		prefix := map[refPickKind]string{refPickLinked: "link ", refPickHead: "head ", refPickChoice: "choice ", refPickUnresolved: "plain "}[row.kind]
		out = append(out, prefix+row.target)
	}
	return out
}

func sameRows(t *testing.T, got []refPickRow, want ...string) {
	t.Helper()
	if strings.Join(targets(got), "\n") != strings.Join(want, "\n") {
		t.Fatalf("rows:\n  %s\nwant:\n  %s", strings.Join(targets(got), "\n  "), strings.Join(want, "\n  "))
	}
}

// Every outcome Resolve gives has its row: a linked one opens, a shared name offers each owner as
// a choice under a heading that opens nothing, and one nothing places is listed and stays shut.
// Newest first, and a reference written twice is one row.
func TestRefPickerListsEveryOutcomeNewestFirst(t *testing.T) {
	m := &Model{}
	ctx := worklink.Context{
		Tickets: map[string]string{"ABC": "https://tickets.example/issue/"},
		Known: map[string][]string{
			"gadgets":   {"example-org/gadgets", "other-org/gadgets"},
			"sprockets": {"other-org/sprockets"},
		},
	}
	text := "merged example-org/widgets#43 for ABC-12\n" +
		"then widgets#43 again, and gadgets#7\n" +
		"tools#9 and #5 too\n" +
		"example-org/sprockets#1 then sprockets#2\n" +
		"and example-org/widgets#43 once more"
	rows := m.refPickRows("s1", text, ctx, nil)
	sameRows(t, rows,
		"link example-org/widgets#43",
		"head sprockets#2",
		"choice example-org/sprockets#2",
		"choice other-org/sprockets#2",
		"link example-org/sprockets#1",
		"plain #5",
		"plain tools#9",
		"head gadgets#7",
		"choice example-org/gadgets#7",
		"choice other-org/gadgets#7",
		"link ABC-12",
	)
	for _, row := range rows {
		switch row.kind {
		case refPickHead, refPickUnresolved:
			if row.url != "" {
				t.Errorf("%s %q opens %q; it names no one place", targets([]refPickRow{row})[0], row.target, row.url)
			}
		default:
			if !strings.HasPrefix(row.url, "https://") {
				t.Errorf("%q opens nothing", row.target)
			}
		}
	}
	if rows[1].note != "the screen and the checkout disagree: choose one" || rows[7].note != "2 repositories have this name: choose one" {
		t.Errorf("headings say %q and %q", rows[1].note, rows[7].note)
	}
	if rows[10].url != "https://tickets.example/issue/ABC-12" {
		t.Errorf("ticket opens %q", rows[10].url)
	}
}

// With no catalog behind it, a short name nobody names is unresolved rather than guessed.
func TestRefPickerWorksWithoutACatalog(t *testing.T) {
	rows := (&Model{}).refPickRows("s1", "see gadgets#7 and #8", worklink.Context{}, nil)
	sameRows(t, rows, "plain #8", "plain gadgets#7")
	if !strings.Contains(rows[0].note, "no repository of its own") || !strings.Contains(rows[1].note, "no repository is known") {
		t.Errorf("notes %q, %q", rows[0].note, rows[1].note)
	}
}

// A reference the program wrapped mid-word is never opened as written. When its pieces, put
// back together, are a full owner/repo#N, that is offered as a choice under it; anything else
// stays a plain row.
func TestRefPickerOffersAWrappedReferenceWholeOnlyAsAChoice(t *testing.T) {
	capture := "  ● The fix is in example-org/wid\n" +
		"  gets#43 and it is ready to go\n" +
		"  and that is all of it for now ok"
	text, seams := paneSeams(capture)
	if len(seams) != 1 {
		t.Fatalf("seams = %v, want the one break inside the reference", seams)
	}
	rows := (&Model{}).refPickRows("s1", text, worklink.Context{Repo: "example-org/widgets"}, seams)
	sameRows(t, rows, "head gets#43", "choice example-org/widgets#43")
	if rows[1].url != "https://github.com/example-org/widgets/issues/43" {
		t.Errorf("choice opens %q", rows[1].url)
	}

	// The cut word names an owner for widgets, so the screen cannot vouch for another widgets#N:
	// its one place is offered as a choice and said to be uncertain, not as a count of one.
	text, seams = paneSeams("  ● Merged widgets#41 earlier.\n\n" + capture)
	ctx := worklink.Context{Repo: "example-org/widgets", Names: map[string]string{"widgets": "example-org/widgets"}}
	rows = (&Model{}).refPickRows("s1", text, ctx, seams)
	sameRows(t, rows, "head gets#43", "choice example-org/widgets#43", "head widgets#41", "choice example-org/widgets#41")
	if rows[2].note != "not certainly this one: check before opening" {
		t.Errorf("one-candidate heading says %q", rows[2].note)
	}

	// A break that leaves no full reference either side is listed and stays shut.
	text, seams = paneSeams("  ● see the change in widgets\n  #4312 when it lands\n  and that is all of it")
	rows = (&Model{}).refPickRows("s1", text, worklink.Context{Repo: "example-org/widgets"}, seams)
	for _, row := range rows {
		if row.url != "" {
			t.Errorf("%q opens %q from a broken reference", row.target, row.url)
		}
	}
}

// The board's tracked title and state ride on the row; the picker asks nothing of the network.
func TestRefPickerShowsTheTrackedTitleAndState(t *testing.T) {
	m := trackedModel(t,
		fakePRs{prs: map[string]forge.PR{
			"pr:example-org/sample-repo#838": {Repo: "example-org/sample-repo", Number: 838, Title: "Fork the sample", State: forge.PROpen},
		}, health: forge.Health{OK: true}},
		fakeTickets{health: forge.Health{OK: true}},
	)
	ctx := *m.work.LinkContext("s1")
	rows := m.refPickRows("s1", "the PR is #838", ctx, nil)
	sameRows(t, rows, "link example-org/sample-repo#838")
	if rows[0].note != "Fork the sample · open" {
		t.Errorf("note = %q", rows[0].note)
	}
}

// The conversation is read whole and with the pending question after it, which is newest.
func TestRefPickerReadsTheConversationAndThePendingQuestion(t *testing.T) {
	m := refPickModel(t, "opened example-org/widgets#1")
	m.askQuestions = map[string][]convo.AskQuestion{"s1": {{Question: "merge example-org/widgets#2?", Options: []convo.AskOption{{Label: "yes", Description: "and example-org/widgets#3"}}}}}
	sess, _ := m.selected()
	m.openRefPicker(sess)
	if m.mode != modeRefPicker || m.refPicker.from != "conversation" {
		t.Fatalf("mode %v from %q", m.mode, m.refPicker.from)
	}
	sameRows(t, m.refPicker.rows, "link example-org/widgets#3", "link example-org/widgets#2", "link example-org/widgets#1")
}

// Without a conversation the picker reads the pane, seams and all.
func TestRefPickerFallsBackToThePane(t *testing.T) {
	m := refPickModel(t)
	m.conversation.key = ""
	captureForLastURL = func(*Model, string) (string, error) { return "done: example-org/widgets#9\n", nil }
	sess, _ := m.selected()
	m.openRefPicker(sess)
	if m.refPicker.from != "screen" {
		t.Fatalf("read from %q", m.refPicker.from)
	}
	sameRows(t, m.refPicker.rows, "link example-org/widgets#9")
}

// No references says so, and enter on it just closes.
func TestRefPickerWithNoReferences(t *testing.T) {
	m := refPickModel(t, "nothing to see")
	sess, _ := m.selected()
	m.openRefPicker(sess)
	if view := ansi.Strip(m.viewRefPicker()); !strings.Contains(view, "no references in its conversation") {
		t.Fatalf("view:\n%s", view)
	}
	m.handleRefPickerKey(key("enter"))
	if m.mode != modeList {
		t.Fatalf("enter left mode %v", m.mode)
	}
}

// Enter on a heading or an unplaced row opens nothing and says why; on a choice it opens that.
// Over SSH the address is copied, and the card says copy before it is pressed.
func TestRefPickerEnterOpensOnlyAPlaceAndCopiesWhenRemote(t *testing.T) {
	m := refPickModel(t, "gadgets#7 and tools#9")
	m.work = nil
	overSSH(t)
	copied := stubLinkCopy(t, nil)
	openBrowser = func(string) error { t.Fatal("opened a browser on the remote host"); return nil }
	t.Cleanup(func() { openBrowser = defaultOpenBrowser })
	sess, _ := m.selected()
	m.openRefPicker(sess)
	m.refPicker.rows = (&Model{}).refPickRows("s1", "gadgets#7 and tools#9",
		worklink.Context{Known: map[string][]string{"gadgets": {"example-org/gadgets", "other-org/gadgets"}}}, nil)
	sameRows(t, m.refPicker.rows, "plain tools#9", "head gadgets#7", "choice example-org/gadgets#7", "choice other-org/gadgets#7")

	for i, want := range []string{"nothing places tools#9", "choose one of the places"} {
		if _, cmd := m.handleRefPickerKey(key("enter")); cmd != nil || m.mode != modeRefPicker {
			t.Fatalf("enter on row %d ran a command or closed (mode %v)", i, m.mode)
		}
		if !strings.Contains(ansi.Strip(m.viewRefPicker()), want) {
			t.Fatalf("row %d: view lacks %q:\n%s", i, want, ansi.Strip(m.viewRefPicker()))
		}
		m.handleRefPickerKey(key("down"))
	}
	m.handleRefPickerKey(key("down"))
	view := ansi.Strip(m.viewRefPicker())
	if !strings.Contains(view, "copies https://github.com/other-org/gadgets/issues/7") {
		t.Fatalf("the card does not say what enter copies:\n%s", view)
	}
	_, cmd := m.handleRefPickerKey(key("enter"))
	if m.mode != modeList {
		t.Fatalf("mode after open = %v", m.mode)
	}
	for _, msg := range runBatch(cmd) {
		m.Update(msg)
	}
	if *copied != "https://github.com/other-org/gadgets/issues/7" {
		t.Fatalf("copied %q", *copied)
	}
}

func runBatch(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, runBatch(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

// At any width the card stays inside the screen, and the target and the address enter opens
// are shown whole, wrapped rather than cut.
func TestRefPickerKeepsTheWholeTargetAtNarrowWidths(t *testing.T) {
	long := "example-organisation-with-a-long-name/an-equally-long-repository-name#123456"
	url := "https://github.com/example-organisation-with-a-long-name/an-equally-long-repository-name/issues/123456"
	for _, width := range []int{20, 24, 32, 48, 80, 140} {
		m := refPickModel(t, "see "+long+" now")
		m.width = width
		sess, _ := m.selected()
		m.openRefPicker(sess)
		view := ansi.Strip(m.viewRefPicker())
		var flat strings.Builder
		for _, line := range strings.Split(view, "\n") {
			if w := textfmt.Width(line); w > width {
				t.Errorf("width %d: line %q is %d wide", width, line, w)
			}
			flat.WriteString(strings.NewReplacer("│", "", " ", "", "❯", "").Replace(line))
		}
		for _, want := range []string{long, "↵opens" + url} {
			if !strings.Contains(flat.String(), want) {
				t.Errorf("width %d: %q is not shown whole:\n%s", width, want, view)
			}
		}
	}
}

// Agent text and titles reach the card as text: an escape, a bell or a character that reorders the line is shown
// as its escape rather than sent to the terminal.
func TestRefPickerEscapesHostileText(t *testing.T) {
	row := refPickRow{kind: refPickLinked, target: "example-org/widgets#1", url: "https://github.com/example-org/widgets/issues/1",
		note: "Fix \x1b]8;;https://evil.example\x1b\\this\x1b]8;;\x1b\\ \a\u202edesrever\u2066 \x9b31m"}
	line := refPickLine(row, true, 200)
	for _, bad := range []string{"\x1b]", "\a", "\u202e", "\u2066", "\x9b"} {
		if strings.Contains(line, bad) {
			t.Errorf("line carries %q: %q", bad, line)
		}
	}
	if got := refPickText("a\x1bb\u202ec\nd"); got != `a\x1bb\u202ec d` {
		t.Errorf("refPickText = %q", got)
	}
	// A whole picker over hostile conversation text: nothing but the card's own styling escapes.
	m := refPickModel(t, "\x1b[2J\x1b]8;;https://evil.example\x07example-org/widgets#5\x1b]8;;\x07 \u202egadgets#1")
	sess, _ := m.selected()
	m.openRefPicker(sess)
	if view := m.viewRefPicker(); strings.Contains(view, "\x1b]8") || strings.Contains(view, "\x1b[2J") || strings.Contains(view, "\u202e") {
		t.Errorf("view passes agent escapes through: %q", view)
	}
}

// alt+# opens the picker from the list and from a focused session, both spellings a terminal
// sends it in, and nothing else in any context claims it.
func TestRefPickerKeyIsFreeEverywhere(t *testing.T) {
	km := defaultKeys()
	for _, ctx := range keymap.Contexts {
		action, bound := km.Action(ctx, "alt+#")
		switch ctx {
		case keymap.ContextList, keymap.ContextFocus:
			if !bound || action != keymap.PickReference {
				t.Errorf("%s: alt+# is %q, want %q", ctx, action, keymap.PickReference)
			}
		default:
			if bound {
				t.Errorf("%s also binds alt+# to %q", ctx, action)
			}
		}
	}
	m := refPickModel(t, "example-org/widgets#1")
	for _, press := range []tea.KeyPressMsg{
		{Code: '#', Mod: tea.ModAlt},
		{Code: '3', ShiftedCode: '#', Mod: tea.ModAlt | tea.ModShift},
	} {
		for _, ctx := range []keymap.Context{keymap.ContextList, keymap.ContextFocus} {
			if action, ok := m.action(ctx, press); !ok || action != keymap.PickReference {
				t.Errorf("%s: %v reads as %q", ctx, press, action)
			}
		}
	}
	// The fold that reads option+shift+3 as option+# reads the JEV run key's option+" too.
	if action, _ := m.action(keymap.ContextList, tea.KeyPressMsg{Code: '\'', ShiftedCode: '"', Mod: tea.ModAlt | tea.ModShift}); action != keymap.RunJev {
		t.Errorf("option+shift+' reads as %q, want %q", action, keymap.RunJev)
	}
	// A letter keeps its shift: option+shift+a is not option+A's action by accident.
	if action, ok := m.action(keymap.ContextList, tea.KeyPressMsg{Code: 'a', ShiftedCode: 'A', Mod: tea.ModAlt | tea.ModShift}); ok && action == keymap.SwitchAccount {
		t.Errorf("option+shift+a read as option+a's %q", action)
	}
	m.handleKey(tea.KeyPressMsg{Code: '#', Mod: tea.ModAlt})
	if m.mode != modeRefPicker {
		t.Fatalf("alt+# on the list left mode %v (%s)", m.mode, m.errBar.text)
	}
	m.handleRefPickerKey(key("esc"))
	if m.mode != modeList {
		t.Fatalf("esc left mode %v", m.mode)
	}

	// From a focused session it comes back to the focused session.
	m.mode = modeFocus
	sess, _ := m.selected()
	m.openRefPicker(sess)
	if !m.refPicker.fromFocus {
		t.Fatal("opened from focus but does not know it")
	}
	if _, cmd := m.handleRefPickerKey(key("esc")); m.mode != modeFocus || cmd == nil {
		t.Fatalf("esc from a focused picker left mode %v", m.mode)
	}
}

// A short name the catalog holds for several owners, a fork's parent among them, lists every one
// of them as a choice, sorted, all on screen, and the cursor starts on the heading: no owner is
// shown as the answer.
func TestRefPickerListsEveryCatalogCandidate(t *testing.T) {
	m := refPickModel(t, "the fix is in widgets#43")
	ctx := worklink.Context{Known: map[string][]string{
		"widgets": {"example-org/widgets", "fork-owner/widgets", "other-org/widgets"},
	}}
	m.refPicker = refPicker{name: "work", from: "conversation", rows: m.refPickRows("s1", "the fix is in widgets#43", ctx, nil)}
	m.mode = modeRefPicker
	sameRows(t, m.refPicker.rows, "head widgets#43",
		"choice example-org/widgets#43", "choice fork-owner/widgets#43", "choice other-org/widgets#43")
	if m.refPicker.cursor != 0 || m.refPicker.rows[0].url != "" {
		t.Fatalf("the picker starts on %+v, want the heading that opens nothing", m.refPicker.rows[m.refPicker.cursor])
	}
	view := ansi.Strip(m.viewRefPicker())
	for _, want := range []string{"3 repositories have this name: choose one", "↵ opens nothing",
		"choice example-org/widgets#43", "choice fork-owner/widgets#43", "choice other-org/widgets#43"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

// The window counts the lines rows wrap to, not rows, and always holds the cursor's row.
func TestRefPickWindowCountsWrappedLines(t *testing.T) {
	lines := []string{"a", "b\nb", "c\nc\nc", "d", "e"}
	for _, tc := range []struct{ cursor, budget, start, end int }{
		{0, 3, 0, 2},
		{2, 3, 2, 3},
		{2, 4, 2, 4},
		{4, 3, 3, 5},
		{2, 1, 2, 3}, // a row taller than the budget is still drawn
	} {
		if start, end := refPickWindow(lines, tc.cursor, tc.budget); start != tc.start || end != tc.end {
			t.Errorf("cursor %d budget %d: %d..%d, want %d..%d", tc.cursor, tc.budget, start, end, tc.start, tc.end)
		}
	}
}

// A short, narrow screen full of long references still fits the card, address line included.
func TestRefPickerFitsAShortNarrowScreen(t *testing.T) {
	var text []string
	for i := range 12 {
		text = append(text, fmt.Sprintf("example-organisation-with-a-long-name/repository-%02d#%d", i, 100+i))
	}
	m := refPickModel(t, strings.Join(text, " "))
	m.width, m.height = 32, 24
	sess, _ := m.selected()
	m.openRefPicker(sess)
	for range 5 {
		m.handleRefPickerKey(key("down"))
	}
	view := ansi.Strip(m.viewRefPicker())
	if rows := strings.Count(view, "\n") + 1; rows > m.height {
		t.Fatalf("card is %d rows on a %d-row screen:\n%s", rows, m.height, view)
	}
	flat := strings.NewReplacer("│", "", " ", "", "\n", "").Replace(view)
	if want := "↵opens" + m.refPicker.rows[m.refPicker.cursor].url; !strings.Contains(flat, want) {
		t.Fatalf("the address enter opens is not on screen:\n%s", view)
	}
}
