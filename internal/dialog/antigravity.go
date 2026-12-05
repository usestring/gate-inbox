package dialog

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Google's Antigravity CLI (agy) 1.5.24 closes every dialog on a legend
// led by "↑/↓ Navigate · ": its permission dialog ("· tab Amend · ctrl+g
// edit/expand command"), its folder-trust dialog ("· enter Confirm") and its
// sign-in picker ("· enter Select"). None of them carries an Escape of its
// own; the footer row under a permission dialog does ("esc to cancel"), and
// Escape there is "No, cancel". The selected choice wears the composer's own
// "> " marker, numbered or not.

func init() {
	RegisterTool("antigravity", ToolReader{Screen: ReadAntigravityScreen})
}

var (
	agyLegend = regexp.MustCompile(`^[ \x{A0}]*(↑/↓ Navigate · .*?)[ \x{A0}]*$`)
	agyRule   = regexp.MustCompile(`^─{20,}[ \x{A0}]*$`)
	agyChoice = regexp.MustCompile(`^(>| ) (?:(\d+)\. )?(\S.*?)[ \x{A0}]*$`)
	// agyFooter is the footer row's left end; the model agy runs on is drawn
	// far to its right.
	agyFooter = regexp.MustCompile(`^(esc to cancel)\b`)
)

// agyPermissionQuestion is the question row over the choices of a dialog
// asking leave to act: "Run this command?" under "Requesting permission
// for:", and "Allow creation of this file?" for a write outside the
// workspace.
var agyPermissionQuestion = regexp.MustCompile(`^(?:Allow|Run) [^?]+\?$`)

// agyLegendReach is how many non-blank rows may follow the legend: the
// footer, so a legend further up is a past dialog's, quoted in the transcript.
const agyLegendReach = 2

// ReadAntigravityScreen reads the dialog agy is holding: its rows from the
// rule over it (or the top of the pane, for the folder-trust dialog, which
// is drawn before any transcript) to its legend.
func ReadAntigravityScreen(pane string) (Screen, bool) {
	rows := strings.Split(strings.ReplaceAll(ansi.Strip(pane), "\r", ""), "\n")
	end := len(rows) - 1
	for end >= 0 && strings.TrimSpace(rows[end]) == "" {
		end--
	}
	legendAt := -1
	for i, after := end, 0; i >= 0 && after <= agyLegendReach; i-- {
		if strings.TrimSpace(rows[i]) == "" {
			continue
		}
		if agyLegend.MatchString(rows[i]) {
			legendAt = i
			break
		}
		after++
	}
	if legendAt < 0 {
		return Screen{}, false
	}
	legend := agyLegend.FindStringSubmatch(rows[legendAt])[1]
	for _, row := range rows[legendAt+1 : end+1] {
		if m := agyFooter.FindStringSubmatch(row); m != nil {
			legend += " · " + m[1]
		}
	}
	top := 0
	for i := legendAt - 1; i >= 0; i-- {
		if agyRule.MatchString(rows[i]) {
			top = i + 1
			break
		}
	}
	screen := Screen{Kind: ScreenOther, Legend: legend, choiceLines: map[int]bool{}}
	for _, row := range rows[top:legendAt] {
		row = strings.TrimRight(row, " \t ")
		if row == "" {
			if len(screen.Lines) > 0 && screen.Lines[len(screen.Lines)-1] != "" {
				screen.Lines = append(screen.Lines, "")
			}
			continue
		}
		if m := agyChoice.FindStringSubmatch(row); m != nil && (m[1] == ">" || len(screen.Choices) > 0) {
			number, _ := strconv.Atoi(m[2])
			screen.choiceLines[len(screen.Lines)] = true
			screen.Choices = append(screen.Choices, ScreenChoice{Number: number, Label: m[3], Cursor: m[1] == ">"})
		}
		screen.Lines = append(screen.Lines, row)
	}
	for len(screen.Lines) > 0 && screen.Lines[len(screen.Lines)-1] == "" {
		screen.Lines = screen.Lines[:len(screen.Lines)-1]
	}
	if len(screen.Choices) == 0 {
		return Screen{}, false
	}
	text := screen.Text()
	switch {
	case strings.Contains(text, "Requesting permission for:") || agyAsksPermission(screen):
		screen.Kind = ScreenPermission
	case strings.Contains(text, "Do you trust the contents of this project?"):
		screen.Kind = ScreenWorkspaceTrust
	}
	return screen, true
}

// agyAsksPermission reports whether the row just above the dialog's first
// choice asks leave to act.
func agyAsksPermission(screen Screen) bool {
	for i := range screen.Lines {
		if !screen.choiceLines[i] {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if text := strings.TrimSpace(screen.Lines[j]); text != "" {
				return agyPermissionQuestion.MatchString(text)
			}
		}
		return false
	}
	return false
}
