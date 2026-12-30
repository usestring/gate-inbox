package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/worklink"
)

// The reference picker: every work reference in a session's recent text, one row each, newest
// first, opened from the keyboard.
//
// A pane's references are links already, but a click cannot reach every one: mosh drops the
// OSC 8 sequence, a short name several owners share is left plain on purpose, and a reference
// the program wrapped mid-word is left plain because either half may be the whole. The picker
// lists them all with their full target and says what became of each: one it cannot place is
// shown and cannot be opened, and one that names several places is offered as a choice between
// them with none picked for the reader.

const (
	// refPickMessages is how many of the newest conversation messages the picker reads.
	refPickMessages = 60
	// refPickLimit is the most distinct references it lists.
	refPickLimit = 60
)

// refPickKind is what a row is.
type refPickKind uint8

const (
	// refPickLinked opens: the reference names one place.
	refPickLinked refPickKind = iota
	// refPickHead heads a choice: the reference as written and why it has no one place.
	refPickHead
	// refPickChoice is one place a headed reference may mean; it opens.
	refPickChoice
	// refPickUnresolved is a reference nothing places; it does not open.
	refPickUnresolved
)

type refPickRow struct {
	kind refPickKind
	// target is what the row names in full, "owner/repo#12" or "ABC-12".
	target string
	url    string
	// note is the title and state the board tracks for it, or why it has no one place.
	note string
}

type refPicker struct {
	name      string
	from      string
	rows      []refPickRow
	cursor    int
	fromFocus bool
	// hint answers enter on a row that does not open.
	hint string
}

// refPickSource is the text the picker reads for sess, the seams a line wrap may have cut a word
// at, and what it read. The conversation the board already holds is whole lines, so it has no
// seams; the pane is read only when there is none.
func (m *Model) refPickSource(sess store.Session) (text string, seams []worklink.Seam, from string, err error) {
	if m.conversationLoaded() && len(m.conversation.messages) > 0 {
		messages := m.conversation.messages
		var b strings.Builder
		for _, msg := range messages[max(0, len(messages)-refPickMessages):] {
			b.WriteString(msg.Text)
			b.WriteString("\n\n")
		}
		// A pending question is newer than anything in the conversation.
		for _, q := range m.askQuestions[sess.ID] {
			b.WriteString(q.Header + "\n" + q.Question + "\n" + q.Description + "\n")
			for _, opt := range q.Options {
				b.WriteString(opt.Label + "\n" + opt.Description + "\n")
			}
		}
		return b.String(), nil, "conversation", nil
	}
	text, err = captureForLastURL(m, sess.ID)
	if err != nil {
		return "", nil, "", err
	}
	text, seams = paneSeams(text)
	return text, seams, "screen", nil
}

// paneSeams is a joined pane capture as lines, with a seam at each line break the program that
// drew it may have made inside a word. The capture already joins what the pane itself wrapped,
// so every break left is the program's own; the same test the pane's links use decides which of
// those may have split a word.
func paneSeams(capture string) (string, []worklink.Seam) {
	lines := strings.Split(strings.TrimRight(capture, "\n"), "\n")
	shapes := make([]rowShape, len(lines))
	for i, line := range lines {
		shapes[i] = shapeOf([]byte(line))
	}
	measureRuns(shapes)
	var seams []worklink.Seam
	at := 0
	for i := range lines {
		if i > 0 && mayBreakWord([]byte(lines[i-1]), []byte(lines[i]), shapes[i-1], shapes[i]) {
			prev := at - len(lines[i-1]) - 1
			seams = append(seams, worklink.Seam{End: prev + shapes[i-1].trail, Start: at + shapes[i].lead})
		}
		at += len(lines[i]) + 1
	}
	return strings.Join(lines, "\n"), seams
}

// refPickRows is one row per distinct reference in text, newest first, with a reference that
// names several places followed by one row for each.
func (m *Model) refPickRows(sessionID, text string, ctx worklink.Context, seams []worklink.Seam) []refPickRow {
	refs := worklink.Resolve(text, ctx, seams)
	var rows []refPickRow
	seen := map[string]bool{}
	for i := len(refs) - 1; i >= 0 && len(seen) < refPickLimit; i-- {
		ref := refs[i]
		key := refPickKey(text, ref)
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, m.refPickRowsFor(sessionID, text, ref, seams)...)
	}
	return rows
}

// refPickKey is what makes two references the same row: the place a linked one opens, else the
// reference as written with what became of it.
func refPickKey(text string, ref worklink.Reference) string {
	if ref.Outcome == worklink.Linked {
		return ref.URL
	}
	return ref.Outcome.String() + "\x00" + strings.ToLower(text[ref.Start:ref.End])
}

func (m *Model) refPickRowsFor(sessionID, text string, ref worklink.Reference, seams []worklink.Seam) []refPickRow {
	written := text[ref.Start:ref.End]
	switch ref.Outcome {
	case worklink.Linked:
		target := ref.Ticket
		if target == "" {
			target = ref.Repo + "#" + ref.Number
		}
		return []refPickRow{{kind: refPickLinked, target: target, url: ref.URL, note: m.trackedNote(sessionID, ref.Repo, ref.Number, ref.Ticket)}}
	case worklink.Ambiguous, worklink.Contradicted:
		why := fmt.Sprintf("%d repositories have this name: choose one", len(ref.Candidates))
		switch {
		case ref.Outcome == worklink.Contradicted:
			why = "the screen and the checkout disagree: choose one"
		case len(ref.Candidates) == 1:
			// One place is named, but the evidence does not settle it, as when a cut word hides an owner.
			why = "not certainly this one: check before opening"
		}
		rows := []refPickRow{{kind: refPickHead, target: written, note: why}}
		for _, repo := range ref.Candidates {
			rows = append(rows, refPickRow{
				kind:   refPickChoice,
				target: repo + "#" + ref.Number,
				url:    "https://github.com/" + repo + "/issues/" + ref.Number,
				note:   m.trackedNote(sessionID, repo, ref.Number, ""),
			})
		}
		return rows
	case worklink.Broken:
		row := refPickRow{kind: refPickUnresolved, target: written, note: "cut by a line break, may be part of a longer reference"}
		if whole, repo, number, url := joinedReference(text, ref, seams); url != "" {
			row.kind = refPickHead
			row.note = "cut by a line break: read as one word, it is"
			return []refPickRow{row, {kind: refPickChoice, target: whole, url: url, note: m.trackedNote(sessionID, repo, number, "")}}
		}
		return []refPickRow{row}
	default:
		note := "unresolved: no repository is known by that name"
		if ref.Repo == "" {
			note = "unresolved: this session has no repository of its own"
		}
		return []refPickRow{{kind: refPickUnresolved, target: written, note: note}}
	}
}

// joinedReference reads a broken reference's word with its pieces either side of the seams it
// touches put back together, and gives the target, repository, number and address only when that
// word is a full "owner/repo#12" on its own. Nothing else is trusted to place it: whether the
// break really fell inside a word is the reader's call, so this is only ever offered as a choice.
func joinedReference(text string, ref worklink.Reference, seams []worklink.Seam) (target, repo, number, url string) {
	start := refPickWordStart(text, ref.Start)
	for hops := 0; hops < len(seams); hops++ {
		i := slices.IndexFunc(seams, func(s worklink.Seam) bool { return s.Start == start && s.End < s.Start })
		if i < 0 {
			break
		}
		start = refPickWordStart(text, seams[i].End)
	}
	var b strings.Builder
	for hops := 0; ; hops++ {
		end := start
		for end < len(text) && !refPickSpace(text[end]) {
			end++
		}
		b.WriteString(text[start:end])
		i := slices.IndexFunc(seams, func(s worklink.Seam) bool { return s.End == end && s.Start > end })
		if i < 0 || hops >= len(seams) {
			break
		}
		start = seams[i].Start
	}
	word := strings.TrimRight(strings.TrimLeft(b.String(), "(["), ".,;:!?)]")
	refs := worklink.Resolve(word, worklink.Context{}, nil)
	if len(refs) != 1 || refs[0].Outcome != worklink.Linked || refs[0].Source != worklink.SourceWritten ||
		refs[0].Start != 0 || refs[0].End != len(word) {
		return "", "", "", ""
	}
	return refs[0].Repo + "#" + refs[0].Number, refs[0].Repo, refs[0].Number, refs[0].URL
}

func refPickWordStart(text string, i int) int {
	for i > 0 && !refPickSpace(text[i-1]) {
		i--
	}
	return i
}

func refPickSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// trackedNote is the title and state the board already holds for a pull request or ticket, or
// "" when it tracks none for this session. It never asks the network.
func (m *Model) trackedNote(sessionID, repo, number, ticket string) string {
	if m.work == nil || (repo == "" && ticket == "") {
		return ""
	}
	work := m.work.For(sessionID)
	if ticket != "" {
		for _, t := range work.Tickets {
			if strings.EqualFold(t.Identifier, ticket) {
				return joinNote(t.Title, t.State)
			}
		}
		return ""
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return ""
	}
	for _, pr := range work.PRs {
		if pr.Number == n && strings.EqualFold(pr.Repo, repo) {
			return joinNote(pr.Title, string(pr.State))
		}
	}
	return ""
}

func joinNote(title, state string) string {
	switch {
	case title == "":
		return state
	case state == "":
		return title
	}
	return title + " · " + state
}

// refPickText is text from an agent, a title or a word it wrote, made safe to draw: one line,
// and every control character, or character that reorders the line around it, shown as its
// escape rather than obeyed.
func refPickText(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			b.WriteByte(' ')
		case r == utf8.RuneError, r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0,
			r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0xfeff:
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m *Model) openSelectedRefPicker() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok {
		return m, nil
	}
	return m, m.openRefPicker(sess)
}

// openRefPicker reads sess's references and opens the picker over the screen the key came from.
func (m *Model) openRefPicker(sess store.Session) tea.Cmd {
	text, seams, from, err := m.refPickSource(sess)
	if err != nil {
		m.errBar.text = "could not read " + m.displayName(sess) + ": " + err.Error()
		return nil
	}
	var ctx worklink.Context
	if m.work != nil {
		if c := m.work.LinkContext(sess.ID); c != nil {
			ctx = *c
		}
	}
	m.refPicker = refPicker{
		name:      m.displayName(sess),
		from:      from,
		rows:      m.refPickRows(sess.ID, text, ctx, seams),
		fromFocus: m.mode == modeFocus,
	}
	m.errBar.text = ""
	m.mode = modeRefPicker
	return nil
}

func (m *Model) closeRefPicker() tea.Cmd {
	if m.refPicker.fromFocus {
		m.mode = modeFocus
		return tea.ClearScreen
	}
	m.mode = modeList
	return nil
}

func (m *Model) handleRefPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := &m.refPicker
	switch msg.String() {
	case "esc", "q":
		return m, m.closeRefPicker()
	case "ctrl+c":
		return m, tea.Quit
	case "up", "k", "ctrl+p", "shift+tab":
		if len(p.rows) > 0 {
			p.cursor = (p.cursor - 1 + len(p.rows)) % len(p.rows)
		}
		p.hint = ""
	case "down", "j", "ctrl+n", "tab":
		if len(p.rows) > 0 {
			p.cursor = (p.cursor + 1) % len(p.rows)
		}
		p.hint = ""
	case "enter":
		if len(p.rows) == 0 {
			return m, m.closeRefPicker()
		}
		row := p.rows[min(p.cursor, len(p.rows)-1)]
		switch row.kind {
		case refPickHead:
			p.hint = "choose one of the places under it"
			return m, nil
		case refPickUnresolved:
			p.hint = "nothing places " + refPickText(row.target) + ", so there is nothing to open"
			return m, nil
		}
		close := m.closeRefPicker()
		m.reportDone("opening " + row.url)
		return m, tea.Batch(close, openLink(row.url))
	}
	return m, nil
}

// viewRefPicker draws the card with as many rows as the screen leaves room for once the card's
// own lines are drawn: the address enter opens wraps to as many lines as the width needs, so
// what is left for rows is measured rather than guessed.
func (m *Model) viewRefPicker() string {
	budget := max(3, min(14, m.height-14))
	card := m.refPickerCard(budget)
	for m.height > 0 && budget > 1 && strings.Count(card, "\n")+1 > m.height {
		budget--
		card = m.refPickerCard(budget)
	}
	return card
}

func (m *Model) refPickerCard(budget int) string {
	p := &m.refPicker
	// Narrower than the other pickers go: a reference is read here at any width, and each
	// target wraps rather than being cut.
	width := max(16, min(88, m.cardMaxWidth()))
	inner := max(8, cardInnerWidth(width))
	if p.cursor >= len(p.rows) {
		p.cursor = max(0, len(p.rows)-1)
	}
	var b strings.Builder
	b.WriteString(mutedStyle.Render(textfmt.TruncateWidth(refPickText(p.name)+" · from its "+p.from, inner, "…")) + "\n\n")
	if len(p.rows) == 0 {
		b.WriteString(mutedStyle.Render("no references in its "+p.from) + "\n")
	}
	lines := make([]string, len(p.rows))
	for i, row := range p.rows {
		lines[i] = refPickLine(row, i == p.cursor, inner)
	}
	start, end := refPickWindow(lines, p.cursor, budget)
	for _, line := range lines[start:end] {
		b.WriteString(line + "\n")
	}
	if hidden := len(p.rows) - end; hidden > 0 {
		b.WriteString(subtleStyle.Render(fmt.Sprintf("  … %d more", hidden)) + "\n")
	}
	open := "open"
	if remoteTerminal() {
		open = "copy"
	}
	if len(p.rows) > 0 {
		b.WriteString("\n")
		row := p.rows[p.cursor]
		// The whole address, wrapped rather than cut, so what enter opens is read before it is.
		target := "↵ opens nothing"
		switch {
		case row.url != "" && open == "copy":
			target = "↵ copies " + row.url
		case row.url != "":
			target = "↵ opens " + row.url
		}
		if p.hint != "" {
			target = p.hint
		}
		for _, line := range refPickWrap(refPickText(target), inner) {
			b.WriteString(subtleStyle.Render(line) + "\n")
		}
	}
	return m.cardSized(width, "▸ References", strings.TrimRight(b.String(), "\n"),
		[][2]string{{"↑↓", "pick"}, {"↵", open}, {"esc", "close"}})
}

// refPickLine draws one row: a marker for what it is, its full target, and as much of its note
// as fits. The target is never cut; a target wider than the card wraps onto the next line.
func refPickLine(row refPickRow, selected bool, inner int) string {
	marker := "  "
	if selected {
		marker = keyStyle.Render("❯ ")
	}
	var tag string
	switch row.kind {
	case refPickHead:
		tag = "? "
	case refPickChoice:
		tag = "  choice "
	case refPickUnresolved:
		tag = "· "
	}
	style := mutedStyle
	if selected {
		style = valueStyle
	}
	room := max(1, inner-2-textfmt.Width(tag))
	lines := refPickWrap(refPickText(row.target), room)
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	if note := refPickText(row.note); note != "" {
		last := lines[len(lines)-1]
		if left := room - textfmt.Width(last) - 2; left >= 12 {
			lines[len(lines)-1] = last + "  " + subtleStyle.Render(textfmt.TruncateWidth(note, left, "…"))
		} else {
			lines = append(lines, subtleStyle.Render(textfmt.TruncateWidth(note, room, "…")))
		}
	}
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\n" + spaces(2+textfmt.Width(tag)))
		} else {
			b.WriteString(marker + subtleStyle.Render(tag))
		}
		b.WriteString(line)
	}
	return b.String()
}

// refPickWrap wraps text to width at its word breaks, and cuts any piece still wider, so that no
// line runs past the card for the card to truncate: a target is never shown cut short.
func refPickWrap(text string, width int) []string {
	var out []string
	for _, line := range textfmt.Wrap(text, width) {
		out = append(out, strings.Split(ansi.Hardwrap(line, max(1, width), true), "\n")...)
	}
	return out
}

// refPickWindow is the rows to draw, start to end, so that the cursor's row is among them and
// they fill at most budget screen lines. A row a narrow card wraps takes several, and counting
// rows instead would push the address enter opens off the bottom of a short screen.
func refPickWindow(lines []string, cursor, budget int) (start, end int) {
	if len(lines) == 0 {
		return 0, 0
	}
	height := func(i int) int { return strings.Count(lines[i], "\n") + 1 }
	used := 0
	for i := 0; i <= cursor; i++ {
		used += height(i)
	}
	start = 0
	if used > budget {
		start, used = cursor, height(cursor)
		for start > 0 && used+height(start-1) <= budget {
			start--
			used += height(start)
		}
	}
	end = cursor + 1
	for end < len(lines) && used+height(end) <= budget {
		used += height(end)
		end++
	}
	return start, end
}
