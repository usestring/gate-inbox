package sessioncost

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func claudeTurn(id, model string, in, out, read, write, write1h int64) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"model":%q,"content":[{"type":"text","text":"ok"}],`+
		`"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,`+
		`"cache_creation":{"ephemeral_1h_input_tokens":%d,"ephemeral_5m_input_tokens":%d},"speed":"standard","inference_geo":"global"}}}`,
		id, model, in, out, read, write, write1h, write-write1h)
}

func write(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendLines(t *testing.T, path string, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, l *Ledger) Spend {
	t.Helper()
	for range 100 {
		if _, _, done, err := l.Read(1 << 20); err != nil {
			t.Fatal(err)
		} else if done {
			return l.Spend()
		}
	}
	t.Fatal("ledger never caught up")
	return Spend{}
}

// Claude Code writes one record per content block of a response, each with
// the response's usage. Counting every record would bill a tool-using turn
// two or three times over.
func TestClaudeTranscriptCountsEachResponseOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	turn := claudeTurn("msg_1", "claude-opus-5-5", 2, 1000, 100_000, 4000, 4000)
	write(t, path,
		`{"type":"user","message":{"role":"user","content":"hello, what is the usage of this?"}}`,
		turn, turn, turn,
		claudeTurn("msg_2", "claude-opus-5-5", 1, 500, 104_000, 0, 0),
		// Not spend: a synthetic record and a failed request.
		claudeTurn("msg_3", "<synthetic>", 0, 0, 0, 0, 0),
		strings.Replace(claudeTurn("msg_4", "claude-opus-5-5", 9e6, 0, 0, 0, 0), `"type":"assistant",`, `"type":"assistant","isApiErrorMessage":true,`, 1),
	)
	s := readAll(t, NewLedger(FormatClaude, path))
	if len(s.Models) != 1 {
		t.Fatalf("models = %+v, want opus alone", s.Models)
	}
	m := s.Models[0]
	want := Tokens{Input: 3, Output: 1500, CacheRead: 204_000, Write1h: 4000}
	if m.Tokens != want {
		t.Fatalf("tokens = %+v, want %+v", m.Tokens, want)
	}
	usd := (3*4.0 + 1500*20.0 + 204_000*0.20 + 4000*8.0) / 1e6
	if !near(m.USD, usd) {
		t.Fatalf("USD = %v, want %v", m.USD, usd)
	}
}

// An older Claude Code wrote a response's records with a growing output
// count; the last and largest is the response's usage.
func TestClaudeRepeatedResponseTakesItsLargestUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write(t, path,
		claudeTurn("msg_1", "claude-sonnet-5-5", 10, 1, 0, 0, 0),
		claudeTurn("msg_1", "claude-sonnet-5-5", 10, 400, 0, 0, 0),
		claudeTurn("msg_1", "claude-sonnet-5-5", 10, 2, 0, 0, 0),
	)
	s := readAll(t, NewLedger(FormatClaude, path))
	if got := s.Models[0].Tokens; got != (Tokens{Input: 10, Output: 400}) {
		t.Fatalf("tokens = %+v, want the largest record's", got)
	}
}

// Subagents spend the session's money in transcripts of their own beside
// it, and a forked one opens with a copy of the parent's message.
func TestClaudeSubagentTranscriptsCountOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "abc.jsonl")
	parent := claudeTurn("msg_parent", "claude-opus-5-5", 0, 1_000_000, 0, 0, 0)
	write(t, path, parent)
	write(t, filepath.Join(dir, "abc", "subagents", "agent-1.jsonl"),
		`{"type":"fork-context-ref","agentId":"1"}`,
		parent,
		claudeTurn("msg_child", "claude-haiku-4-5", 0, 1_000_000, 0, 0, 0),
	)
	s := readAll(t, NewLedger(FormatClaude, path))
	if !near(s.USD(), 20+5) {
		t.Fatalf("USD = %v, want 25: the parent's $20 once and the subagent's $5", s.USD())
	}
	if s.Models[0].Model != "claude-opus-5-5" {
		t.Fatalf("models not sorted by spend: %+v", s.Models)
	}
}

// The ledger follows a live session: it reads only what was appended, waits
// for a half-written line, and starts over on a transcript that shrank.
func TestLedgerReadsAppendsAndStartsOverOnARewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write(t, path, claudeTurn("msg_1", "claude-opus-5-5", 1_000_000, 0, 0, 0, 0))
	l := NewLedger(FormatClaude, path)
	if s := readAll(t, l); !near(s.USD(), 4) {
		t.Fatalf("USD = %v, want 4", s.USD())
	}
	if _, changed, _, _ := l.Read(1 << 20); changed {
		t.Fatal("an unchanged transcript changed the spend")
	}
	next := claudeTurn("msg_2", "claude-opus-5-5", 1_000_000, 0, 0, 0, 0)
	appendLines(t, path, next[:40])
	if s := readAll(t, l); !near(s.USD(), 4) {
		t.Fatalf("a half-written line was counted: USD = %v", s.USD())
	}
	appendLines(t, path, next[40:]+"\n")
	if s := readAll(t, l); !near(s.USD(), 8) {
		t.Fatalf("USD = %v after the line completed, want 8", s.USD())
	}
	write(t, path, claudeTurn("msg_9", "claude-haiku-4-5", 1_000_000, 0, 0, 0, 0))
	if s := readAll(t, l); !near(s.USD(), 1) || len(s.Models) != 1 {
		t.Fatalf("after a rewrite USD = %v over %+v, want the new transcript's $1 alone", s.USD(), s.Models)
	}
}

func TestLedgerWithNoUsageIsUnknownNotFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write(t, path, `{"type":"user","message":{"role":"user","content":"hi"}}`)
	if s := readAll(t, NewLedger(FormatClaude, path)); s.Known {
		t.Fatalf("a transcript with no turns reads as known: %+v", s)
	}
}

func codexTokenCount(in, cached, out int64, lastIn int64) string {
	return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":0,"total_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":0,"total_tokens":0},"model_context_window":258400}}}`,
		in, cached, out, in+out, lastIn)
}

// A Codex rollout reports the session's running total on every token_count,
// often twice in a row; the ledger prices the difference on the model of the
// turn that produced it.
func TestCodexRolloutPricesTheRunningTotalsDifferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	write(t, path,
		`{"type":"session_meta","payload":{"id":"x"}}`,
		`{"type":"turn_context","payload":{"model":"gpt-5.6-luna","service_tier":"default"}}`,
		codexTokenCount(1_000_000, 0, 0, 50_000),
		codexTokenCount(1_000_000, 0, 0, 50_000),
		`{"type":"turn_context","payload":{"model":"gpt-6.1-sol","service_tier":"default"}}`,
		codexTokenCount(3_000_000, 1_000_000, 1_000_000, 50_000),
		// One request over 272K is priced at the long rate.
		`{"type":"turn_context","payload":{"model":"gpt-6.2-astra"}}`,
		codexTokenCount(3_300_000, 1_000_000, 1_000_000, 300_000),
	)
	s := readAll(t, NewLedger(FormatCodex, path))
	byModel := map[string]ModelSpend{}
	for _, m := range s.Models {
		byModel[m.Model] = m
	}
	if luna := byModel["gpt-5.6-luna"]; luna.Tokens != (Tokens{Input: 1_000_000}) || !near(luna.USD, 0.20) {
		t.Fatalf("luna = %+v, want 1M uncached input at $0.20", luna)
	}
	// 2M more input of which 1M cached, and 1M output.
	if sol := byModel["gpt-6.1-sol"]; sol.Tokens != (Tokens{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}) || !near(sol.USD, 2+0.10+10) {
		t.Fatalf("sol = %+v, want $12.10", sol)
	}
	if astra := byModel["gpt-6.2-astra"]; astra.Tokens != (Tokens{Input: 300_000}) || !near(astra.USD, 300_000*16/1e6) {
		t.Fatalf("astra = %+v, want 300K input at the long rate", astra)
	}
	if _, ok := s.SeatWeeks(DefaultSeatWeek); ok {
		t.Fatal("a Codex session reads as filling a Claude seat")
	}
}

func TestBookFollowsTheBoardsTargets(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	write(t, a, claudeTurn("m", "claude-opus-5-5", 1_000_000, 0, 0, 0, 0))
	write(t, b, claudeTurn("m", "claude-haiku-4-5", 1_000_000, 0, 0, 0, 0))
	book := NewBook()
	targets := []Target{{Key: "a", Format: FormatClaude, Path: a}, {Key: "b", Format: FormatClaude, Path: b}, {Key: "pi", Format: "pi", Path: a}}
	// A budget of one byte still reads a line per transcript per pass.
	for range 10 {
		if _, done := book.Refresh(targets, 1); done {
			break
		}
	}
	spends := book.Spends()
	if len(spends) != 2 || !near(spends["a"].USD(), 4) || !near(spends["b"].USD(), 1) {
		t.Fatalf("spends = %+v, want a $4 and b $1 and nothing for the pi row", spends)
	}
	// A row that moved to a new transcript is counted from it alone, and a
	// row that left the board leaves the book.
	if changed, _ := book.Refresh([]Target{{Key: "a", Format: FormatClaude, Path: b}}, 1<<20); !changed {
		t.Fatal("moving a row changed nothing")
	}
	spends = book.Spends()
	if len(spends) != 1 || !near(spends["a"].USD(), 1) {
		t.Fatalf("spends = %+v, want a at b's $1 alone", spends)
	}
}
