package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// longBrief is an opening the size a spawning agent hands a child session:
// a few kilobytes of headings, bullets, paths and commands.
func longBrief() string {
	var b strings.Builder
	b.WriteString("You are one of five sessions cutting the board's resource use. Read the brief first.\n\n")
	for i := range 12 {
		fmt.Fprintf(&b, "## Step %d\n\n", i+1)
		fmt.Fprintf(&b, "- Read `internal/ui/file_%d.go` and the tests beside it; keep **frame output** byte for byte.\n", i)
		b.WriteString("- Run `go test -short -run 'Rail|Focus' ./internal/ui` and report the medians of six runs.\n")
		b.WriteString("- Open each change as its own pull request, with the benchmark table and the gate numbers.\n\n")
	}
	return b.String()
}

// setLaunchPrompt gives the session on every row that carries it a launch
// prompt, the way a refresh hands rows their sessions.
func setLaunchPrompt(m *Model, id, prompt string) {
	for i := range m.rows {
		if !m.rows[i].isGroup && m.rows[i].sess.ID == id {
			m.rows[i].sess.LaunchPrompt = prompt
		}
	}
}

// BenchmarkPromptLines is the opening block alone, for a session opened with
// a one-line prompt and for one launched with a brief.
func BenchmarkPromptLines(b *testing.B) {
	for _, tc := range []struct{ name, prompt string }{
		{"line", "fix the flaky login test and open a PR"},
		{"brief", longBrief()},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m := fleetModel(b, 30, 200, 60)
			sess, _ := m.selected()
			delete(m.firstPrompts, sess.ID)
			setLaunchPrompt(m, sess.ID, tc.prompt)
			if len(m.promptLines(59)) == 0 {
				b.Fatal("no opening block")
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = m.promptLines(59)
			}
		})
	}
}

// BenchmarkFocusBriefFrame is BenchmarkFocusCaptureFrame on a session
// launched with a long brief, whose opening block the rail draws beside
// every capture.
func BenchmarkFocusBriefFrame(b *testing.B) {
	m, id := focusedFleet(b, fleetSize)
	setLaunchPrompt(m, id, longBrief())
	frames := make([]tea.Msg, 60)
	for i := range frames {
		frames[i] = previewMsg{sessID: id, preview: spinnerPane(i)}
	}
	m.Update(frames[0])
	if !strings.Contains(m.frame(), "You are one of five") {
		b.Fatal("the brief is not on the rail")
	}
	b.ReportAllocs()
	b.ResetTimer()
	cpu, _ := processCPU()
	for i := 0; i < b.N; i++ {
		m.Update(frames[i%len(frames)])
		_ = m.frame()
	}
	reportCPU(b, cpu)
}
