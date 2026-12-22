package search

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeBenchTranscript writes a Pi transcript of the shape that makes reads
// expensive on a real machine: a turn, then twenty tool results, repeating.
func writeBenchTranscript(tb testing.TB, path string, turns int) {
	tb.Helper()
	var b strings.Builder
	for i := 0; i < turns; i++ {
		b.WriteString(piLine("user", "turn "+strconv.Itoa(i)) + "\n")
		for j := 0; j < 20; j++ {
			b.WriteString(piToolResult(strings.Repeat("tool output line\n", 200)) + "\n")
		}
		b.WriteString(piLine("assistant", "answer "+strconv.Itoa(i)) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		tb.Fatal(err)
	}
}

// The board's steady state: the same unchanged file asked for over and over.
func BenchmarkTranscriptReadUnchanged(b *testing.B) {
	path := filepath.Join(b.TempDir(), "pi.jsonl")
	writeBenchTranscript(b, path, 40)
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}
	if _, err := reader.Read(target, ""); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := reader.Read(target, ""); err != nil {
			b.Fatal(err)
		}
	}
}

// A live session: one turn appended, then read.
func BenchmarkTranscriptReadAppendedTurn(b *testing.B) {
	path := filepath.Join(b.TempDir(), "pi.jsonl")
	writeBenchTranscript(b, path, 40)
	reader := NewTranscriptReader()
	target := Target{Tool: ToolPi, Path: path}
	if _, err := reader.Read(target, ""); err != nil {
		b.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		b.Fatal(err)
	}
	defer file.Close()
	turn := piLine("assistant", "the next answer") + "\n"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := file.WriteString(turn); err != nil {
			b.Fatal(err)
		}
		if _, err := reader.Read(target, ""); err != nil {
			b.Fatal(err)
		}
	}
}
