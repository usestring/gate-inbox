package ui

// The sections a pull request description is written in: Why, Summary,
// Risks, Tradeoffs and Test plan. The Review tab shows all five from the
// description itself, so a reviewer reads the author's risks and test plan
// before any agent has briefed the change.

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/usestring/gate-inbox/extension/textfmt"
)

type prSection int

const (
	sectionWhy prSection = iota
	sectionSummary
	sectionRisks
	sectionTradeoffs
	sectionTestPlan
	prSectionCount
)

var prSectionLabels = [prSectionCount]string{"Why", "Summary", "Risks", "Tradeoffs", "Test plan"}

// prSectionNames is what authors title each section, normalized by
// prSectionName.
var prSectionNames = map[string]prSection{
	"why": sectionWhy, "motivation": sectionWhy, "context": sectionWhy, "background": sectionWhy,
	"summary": sectionSummary, "what changed": sectionSummary, "what": sectionSummary,
	"changes": sectionSummary, "overview": sectionSummary, "description": sectionSummary,
	"risk": sectionRisks, "risks": sectionRisks,
	"tradeoff": sectionTradeoffs, "tradeoffs": sectionTradeoffs, "trade off": sectionTradeoffs, "trade offs": sectionTradeoffs,
	"test plan": sectionTestPlan, "testing": sectionTestPlan, "tests": sectionTestPlan, "tested": sectionTestPlan,
	"how tested": sectionTestPlan, "how it was tested": sectionTestPlan, "how to test": sectionTestPlan,
	"verification": sectionTestPlan, "validation": sectionTestPlan,
}

// prSectionName is the section a heading's title names, if any. Case,
// trailing punctuation and hyphens do not matter: "Trade-offs:" is
// "tradeoffs".
func prSectionName(title string) (prSection, bool) {
	title = strings.ToLower(strings.Trim(title, "*_` "))
	title = strings.TrimRightFunc(title, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
	title = strings.Join(strings.Fields(strings.ReplaceAll(title, "-", " ")), " ")
	if section, ok := prSectionNames[title]; ok {
		return section, true
	}
	section, ok := prSectionNames[strings.ReplaceAll(title, " ", "")]
	return section, ok
}

// prBoldLabelRe is a line opening on a bold label, "**Risks:** none" or a
// line that is only "**Risks**", which many descriptions use for headings.
var prBoldLabelRe = regexp.MustCompile(`^\s*(?:\*\*|__)([^*_]+?)(?:\*\*|__)\s*(:?)\s*(.*)$`)

// prBoldSection is the section a bold label opens and the text after it.
// The label needs a colon or a line to itself, so a sentence that merely
// starts in bold, "**What** it does…", stays text.
func prBoldSection(line string) (section prSection, rest string, ok bool) {
	label := prBoldLabelRe.FindStringSubmatch(line)
	if label == nil {
		return 0, "", false
	}
	rest = strings.TrimSpace(label[3])
	if rest != "" && label[2] == "" && !strings.HasSuffix(strings.TrimSpace(label[1]), ":") {
		return 0, "", false
	}
	section, ok = prSectionName(label[1])
	return section, rest, ok
}

// boldHeadingLevel ranks a bold label below every markdown heading, so a
// real heading always ends the section it opens.
const boldHeadingLevel = 7

// prSections is the text of each of a description's five sections, "" for
// one it lacks. A section runs to the next heading as high as its own or the
// next one naming a section; headings inside it are dropped, and HTML
// comments are not text.
func prSections(body string) [prSectionCount]string {
	var parts [prSectionCount][]string
	current, level := prSection(-1), 0
	fence, comment := "", false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		// A comment is read before the fence, so a fence inside one is not
		// code; a comment inside a real block is.
		trimmed := strings.TrimSpace(line)
		if fence == "" && (comment || strings.HasPrefix(trimmed, "<!--")) {
			comment = !strings.Contains(trimmed, "-->")
			continue
		}
		var code bool
		fence, code = markdownFence(line, fence)
		if !code {
			if heading := mdHeadingRe.FindStringSubmatch(line); heading != nil {
				headingLevel := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
				if section, ok := prSectionName(heading[1]); ok {
					current, level = section, headingLevel
				} else if current >= 0 && headingLevel <= level {
					current = -1
				}
				continue
			}
			if section, rest, ok := prBoldSection(line); ok {
				current, level = section, boldHeadingLevel
				if rest != "" {
					parts[current] = append(parts[current], rest)
				}
				continue
			}
		}
		if current >= 0 {
			parts[current] = append(parts[current], line)
		}
	}
	var out [prSectionCount]string
	for i, lines := range parts {
		out[i] = strings.TrimSpace(strings.Join(lines, "\n"))
	}
	return out
}

// prOpening is a description's opening paragraph, read before its first
// section: headings, code, HTML comments and task lists are not one.
func prOpening(body string) string {
	fence, comment := "", false
	var opening []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence == "" && (comment || strings.HasPrefix(trimmed, "<!--")) {
			comment = !strings.Contains(trimmed, "-->")
			continue
		}
		var code bool
		fence, code = markdownFence(line, fence)
		if !code {
			if heading := mdHeadingRe.FindStringSubmatch(line); heading != nil {
				if _, ok := prSectionName(heading[1]); ok || len(opening) > 0 {
					break
				}
				continue
			}
			if _, _, ok := prBoldSection(line); ok {
				break
			}
		}
		switch {
		case code || strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") || trimmed == "":
			if len(opening) > 0 {
				return strings.Join(opening, " ")
			}
		case mdTaskRe.MatchString(strings.TrimLeft(trimmed, "-*+ ")):
		default:
			opening = append(opening, trimmed)
		}
	}
	return strings.Join(opening, " ")
}

// prSectionCaps is how many lines each section below the Why box shows, 0
// for all of them. Risks and tradeoffs are what a reviewer decides on, so
// they are never cut; a summary and a test plan can run long, so they stop
// short of pushing the diff off the first screens.
var prSectionCaps = [prSectionCount]int{sectionSummary: 8, sectionTestPlan: 5}

// prSectionLabelWidth is the column the sections' text starts in.
const prSectionLabelWidth = len("Test plan") + 2

// sectionItem is one line of a section as the page draws it: a paragraph,
// a bullet or a task, and whether it is a task still unchecked.
type sectionItem struct {
	text      string
	unchecked bool
}

// sectionItems is a section's markdown as plain items: list markers become
// bullets, tasks become boxes, and a paragraph's lines join into one.
func sectionItems(text string) []sectionItem {
	var items []sectionItem
	paragraph := false
	fence, fenceIndent := "", 0
	// task says the open list item is an unchecked task, and fenceTask that
	// the open fence is indented under it, so its code is that task's too.
	task, fenceTask := false, false
	for _, line := range strings.Split(text, "\n") {
		opened := fence == ""
		var code bool
		fence, code = markdownFence(line, fence)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || (!code && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~"))) {
			paragraph = false
			continue
		}
		if code {
			// Code keeps its indentation past the fence's own, so a nested
			// block still reads as one.
			line = strings.TrimRight(strings.ReplaceAll(line, "\t", "    "), " ")
			indent := len(line) - len(strings.TrimLeft(line, " "))
			if opened {
				fenceIndent = indent
				fenceTask = task && indent > 0
			}
			items = append(items, sectionItem{text: line[min(indent, fenceIndent):], unchecked: fenceTask})
			paragraph = false
			continue
		}
		if list := mdListRe.FindStringSubmatch(trimmed); list != nil {
			item := sectionItem{text: "• " + mdPlain(list[3])}
			if task := mdTaskRe.FindStringSubmatch(list[3]); task != nil {
				item = sectionItem{text: "[ ] " + mdPlain(task[2]), unchecked: task[1] == " "}
				if !item.unchecked {
					item.text = "✓ " + mdPlain(task[2])
				}
			}
			// The item's next lines continue it, as markdown reads them, so
			// an unchecked task keeps its instruction.
			items = append(items, item)
			paragraph, task = true, item.unchecked
			continue
		}
		plain := mdPlain(trimmed)
		if paragraph {
			items[len(items)-1].text += " " + plain
			continue
		}
		if strings.TrimLeft(line, " \t") == line {
			task = false // a flush paragraph ends the list
		}
		items = append(items, sectionItem{text: plain})
		paragraph = true
	}
	return items
}

// mdPlain is a line's text with its inline markdown dropped, parsed as the
// markdown view parses it, so a code span keeps its "__" and "**".
func mdPlain(line string) string {
	var b strings.Builder
	for _, piece := range mdInlinePieces(line) {
		b.WriteString(piece.text)
	}
	return b.String()
}

// sectionRows is one labelled section drawn width wide: its first limit
// lines (all of them for 0), then every unchecked task the cap passed over,
// so a test plan never hides what is left to do. The line before each gap
// ends in "…", and cut says whether there was one.
func sectionRows(label, text string, width, limit int) (rows [][]Span, cut bool) {
	column := max(width-prSectionLabelWidth, 10)
	if limit > 0 {
		column-- // room for the "…" a cut line ends in
	}
	shown, skipping := 0, false
	row := func(part string, tone Tone) {
		head := Span{Text: spaces(prSectionLabelWidth)}
		if len(rows) == 0 {
			head = Span{Text: label + spaces(prSectionLabelWidth-len(label)), Bold: true}
		}
		rows = append(rows, []Span{head, {Text: part, Tone: tone}})
	}
	for _, item := range sectionItems(text) {
		parts := textfmt.Wrap(cleanText(item.text), column)
		tone := ToneMuted
		if item.unchecked {
			tone = ToneWarn
		}
		for _, part := range parts {
			if limit > 0 && shown >= limit && !item.unchecked {
				if !skipping && len(rows) > 0 {
					rows[len(rows)-1][1].Text += "…"
				}
				cut, skipping = true, true
				break
			}
			row(part, tone)
			shown++
			skipping = false
		}
	}
	return rows, cut
}

// sectionAbsent is a section's row when there is no text to show: why, in
// words, so no section goes missing silently.
func sectionAbsent(label, why string) []Span {
	return []Span{{Text: label + spaces(prSectionLabelWidth-len(label)), Bold: true}, {Text: why, Tone: toneDim}}
}

const sectionMissing = "not in this PR's description"
