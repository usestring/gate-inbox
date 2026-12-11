package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptPlainFlattensAndDropsPictures(t *testing.T) {
	paste := filepath.Join(os.TempDir(), "gate-inbox-pastes", "paste-268.png")
	elsewhere := "/elsewhere/gate-inbox-pastes/paste-1.png"
	for _, tc := range []struct{ prompt, want string }{
		{"", ""},
		{" \n\t ", ""},
		{"fix the rail", "fix the rail"},
		{"  fix\tthe\n\nrail  ", "fix the rail"},
		{"fix the　rail", "fix the rail"},
		{paste + " why is this session working?", "why is this session working?"},
		{"see " + paste + "\n" + paste, "see"},
		{paste, ""},
		{"not a paste: " + elsewhere, "not a paste: " + elsewhere},
	} {
		if got := promptPlain(tc.prompt); got != tc.want {
			t.Errorf("promptPlain(%q) = %q, want %q", tc.prompt, got, tc.want)
		}
	}
}

// BenchmarkPromptPlain is the opening prompt the focus view and the session
// summary flatten on every paint: a few paragraphs, with and without a pasted
// picture in them.
func BenchmarkPromptPlain(b *testing.B) {
	brief := strings.Repeat("Find what makes the board slow when a busy agent is focused,\n"+
		"measure it against main, and open one PR per change.\n\n", 4)
	paste := filepath.Join(os.TempDir(), "gate-inbox-pastes", "paste-268.png")
	for _, bc := range []struct{ name, prompt string }{
		{"words", brief},
		{"picture", paste + "\n" + brief},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				promptPlain(bc.prompt)
			}
		})
	}
}
