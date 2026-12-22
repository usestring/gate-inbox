package sessioncost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Transcript formats the ledger reads. Any other tool's spend is unknown.
const (
	FormatClaude = "claude"
	FormatCodex  = "codex"
)

// Readable reports whether a transcript format carries usage the ledger
// prices.
func Readable(format string) bool { return format == FormatClaude || format == FormatCodex }

// Tokens counts a session's tokens by kind.
type Tokens struct {
	Input, CacheRead, Write5m, Write1h, Output int64
}

func (t *Tokens) add(u Usage, sign int64) {
	t.Input += sign * u.Input
	t.CacheRead += sign * u.CacheRead
	t.Write5m += sign * u.Write5m
	t.Write1h += sign * u.Write1h
	t.Output += sign * u.Output
}

// ModelSpend is one model's share of a session.
type ModelSpend struct {
	Model    string
	Provider Provider
	// Priced is false for a model the table does not know: its tokens are
	// counted and USD stays 0.
	Priced bool
	Tokens Tokens
	USD    float64
}

// Spend is what a session has spent so far.
type Spend struct {
	// Known is false until a transcript has shown a turn with usage, so a
	// session not yet read, or on a tool the ledger cannot read, is "n/a"
	// rather than $0.
	Known bool
	// Models is sorted by USD, most first.
	Models []ModelSpend
}

// USD is the session's total at list price, priced models only.
func (s Spend) USD() float64 {
	total := 0.0
	for _, m := range s.Models {
		total += m.USD
	}
	return total
}

// Unpriced reports tokens on a model the table does not price, so the total
// is a floor.
func (s Spend) Unpriced() bool {
	for _, m := range s.Models {
		if !m.Priced {
			return true
		}
	}
	return false
}

// SeatWeeks converts the session's Anthropic dollars into seat-weeks, family
// by family. ok is false when nothing it spent fills a Claude seat.
func (s Spend) SeatWeeks(seat SeatWeek) (weeks float64, ok bool) {
	for _, m := range s.Models {
		if !m.Priced || m.Provider != Anthropic {
			continue
		}
		if v := seat[FamilyOf(m.Model)]; v > 0 {
			weeks += m.USD / v
			ok = true
		}
	}
	return weeks, ok
}

// recentTurns is how many message ids the ledger remembers with their usage.
// Claude Code writes one record per content block of a response, each
// repeating the response's usage, and they land one after another; older
// builds wrote a growing output count on the later ones. Remembering the
// last few is enough to take the largest.
const recentTurns = 16

type recentTurn struct {
	id    uint64
	model string
	usage Usage
}

type cursor struct {
	offset int64
}

// Ledger keeps one session's running spend from its transcript, reading only
// what has been appended since the last Read. It is not safe for concurrent
// use.
type Ledger struct {
	format string
	path   string
	files  map[string]*cursor
	models map[string]*ModelSpend
	known  bool
	// seen holds every message id counted, hashed: a forked subagent's
	// transcript opens with a copy of the parent's message that spawned it,
	// which must not be counted twice however far back the original is.
	seen   map[uint64]struct{}
	recent [recentTurns]recentTurn
	next   int
	codex  codexState
}

// NewLedger reads the transcript at path in format.
func NewLedger(format, path string) *Ledger {
	l := &Ledger{format: format, path: path}
	l.reset()
	return l
}

func (l *Ledger) reset() {
	l.files = map[string]*cursor{}
	l.models = map[string]*ModelSpend{}
	l.seen = map[uint64]struct{}{}
	l.recent = [recentTurns]recentTurn{}
	l.next = 0
	l.known = false
	l.codex = codexState{}
}

// Path is the transcript the ledger reads.
func (l *Ledger) Path() string { return l.path }

// Read catches the ledger up, reading at most about budget bytes; a single
// line longer than that is still read whole. done is false when the budget
// ran out with bytes left. changed says the spend moved.
func (l *Ledger) Read(budget int64) (read int64, changed, done bool, err error) {
	paths := []string{l.path}
	if l.format == FormatClaude {
		paths = append(paths, subagentTranscripts(l.path)...)
	}
	done = true
	for i, path := range paths {
		if budget-read <= 0 {
			return read, changed, false, nil
		}
		n, moved, finished, shrank, err := l.readFile(path, budget-read)
		if shrank {
			// The transcript was replaced or rewritten: everything counted
			// from it may be gone, so the session is counted again.
			l.reset()
			return read, true, false, nil
		}
		if err != nil {
			if i == 0 {
				return read, changed, true, err
			}
			continue
		}
		read += n
		changed = changed || moved
		done = done && finished
	}
	return read, changed, done, nil
}

// subagentTranscripts are the transcripts Claude Code keeps beside a
// session's own for the subagents it ran, whose tokens the session spent.
func subagentTranscripts(main string) []string {
	dir := filepath.Join(strings.TrimSuffix(main, ".jsonl"), "subagents")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func (l *Ledger) readFile(path string, budget int64) (read int64, changed, done, shrank bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, true, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, false, true, false, err
	}
	c := l.files[path]
	if c == nil {
		c = &cursor{}
		l.files[path] = c
	}
	size := info.Size()
	if size < c.offset {
		return 0, false, false, true, nil
	}
	if size == c.offset {
		return 0, false, true, false, nil
	}
	r := bufio.NewReaderSize(io.NewSectionReader(f, c.offset, size-c.offset), 256<<10)
	for read < budget {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A line with no newline yet is still being written; it is read
			// whole on a later pass.
			return read, changed, true, false, nil
		}
		read += int64(len(line))
		c.offset += int64(len(line))
		if l.line(line) {
			changed = true
		}
	}
	return read, changed, c.offset >= size, false, nil
}

// line counts one transcript line, reporting whether the spend moved.
func (l *Ledger) line(line []byte) bool {
	switch l.format {
	case FormatClaude:
		return l.claudeLine(line)
	case FormatCodex:
		return l.codexLine(line)
	}
	return false
}

var (
	assistantMarker = []byte(`"assistant"`)
	usageMarker     = []byte(`"usage"`)
)

type claudeRecord struct {
	Type       string `json:"type"`
	IsAPIError bool   `json:"isApiErrorMessage"`
	Message    struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			Split         *struct {
				Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			Speed string `json:"speed"`
			Geo   string `json:"inference_geo"`
		} `json:"usage"`
	} `json:"message"`
}

func (l *Ledger) claudeLine(line []byte) bool {
	// Most of a transcript is prompts and tool output; only an assistant
	// record with usage is worth decoding.
	if !bytes.Contains(line, assistantMarker) || !bytes.Contains(line, usageMarker) {
		return false
	}
	var rec claudeRecord
	if json.Unmarshal(line, &rec) != nil || rec.Type != "assistant" || rec.IsAPIError {
		return false
	}
	u := rec.Message.Usage
	model := rec.Message.Model
	if u == nil || model == "" || model == "<synthetic>" {
		return false
	}
	usage := Usage{
		Input:     max(u.Input, 0),
		CacheRead: max(u.CacheRead, 0),
		Output:    max(u.Output, 0),
		Fast:      strings.EqualFold(u.Speed, "fast"),
		US:        strings.EqualFold(u.Geo, "us"),
	}
	write := max(u.CacheCreation, 0)
	hour := int64(0)
	if u.Split != nil {
		hour = min(max(u.Split.Ephemeral1h, 0), write)
	}
	usage.Write5m, usage.Write1h = write-hour, hour
	return l.turn(rec.Message.ID, model, usage)
}

// turn counts one response, once per message id: a repeat is ignored unless
// it is one of the last few and carries more tokens than were counted.
func (l *Ledger) turn(id, model string, u Usage) bool {
	l.known = true
	if id == "" {
		l.add(model, u, 1)
		return true
	}
	h := hashID(id)
	if _, ok := l.seen[h]; ok {
		for i := range l.recent {
			r := &l.recent[i]
			if r.id != h || r.model != model {
				continue
			}
			if total(u) <= total(r.usage) {
				return false
			}
			l.add(model, r.usage, -1)
			l.add(model, u, 1)
			r.usage = u
			return true
		}
		return false
	}
	l.seen[h] = struct{}{}
	l.recent[l.next] = recentTurn{id: h, model: model, usage: u}
	l.next = (l.next + 1) % recentTurns
	l.add(model, u, 1)
	return true
}

func total(u Usage) int64 { return u.Input + u.CacheRead + u.Write5m + u.Write1h + u.Output }

func hashID(id string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(id))
	return h.Sum64()
}

func (l *Ledger) add(model string, u Usage, sign int64) {
	m := l.models[model]
	if m == nil {
		m = &ModelSpend{Model: model}
		l.models[model] = m
	}
	m.Tokens.add(u, sign)
	if usd, provider, ok := Cost(model, u); ok {
		m.Priced, m.Provider = true, provider
		m.USD += float64(sign) * usd
	}
}

// codexState follows a Codex rollout: the model of the turn under way, and
// the running totals the last token_count reported, since each event
// repeats the session's whole total rather than the turn's.
type codexState struct {
	model string
	fast  bool
	last  codexTotals
}

type codexTotals struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

func (t codexTotals) minus(o codexTotals) (codexTotals, bool) {
	d := codexTotals{t.Input - o.Input, t.Cached - o.Cached, t.CacheWrite - o.CacheWrite, t.Output - o.Output}
	return d, d.Input >= 0 && d.Cached >= 0 && d.CacheWrite >= 0 && d.Output >= 0
}

type codexRecord struct {
	Type    string `json:"type"`
	Payload struct {
		Type        string `json:"type"`
		Model       string `json:"model"`
		ServiceTier string `json:"service_tier"`
		Info        *struct {
			Total *codexTotals `json:"total_token_usage"`
			Last  *codexTotals `json:"last_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

var (
	turnContextMarker = []byte(`"turn_context"`)
	tokenCountMarker  = []byte(`"token_count"`)
)

func (l *Ledger) codexLine(line []byte) bool {
	if !bytes.Contains(line, turnContextMarker) && !bytes.Contains(line, tokenCountMarker) {
		return false
	}
	var rec codexRecord
	if json.Unmarshal(line, &rec) != nil {
		return false
	}
	switch {
	case rec.Type == "turn_context":
		if rec.Payload.Model != "" {
			l.codex.model = rec.Payload.Model
		}
		l.codex.fast = strings.EqualFold(rec.Payload.ServiceTier, "fast")
		return false
	case rec.Type == "event_msg" && rec.Payload.Type == "token_count":
	default:
		return false
	}
	info := rec.Payload.Info
	if info == nil || info.Total == nil || l.codex.model == "" {
		return false
	}
	delta, ok := info.Total.minus(l.codex.last)
	if !ok {
		// A total that went down started over; what it says now is all new.
		delta = *info.Total
	}
	l.codex.last = *info.Total
	if delta == (codexTotals{}) {
		return false
	}
	// OpenAI counts cached and cache-written tokens inside input_tokens, and
	// reasoning inside output_tokens.
	cached, write := max(delta.Cached, 0), max(delta.CacheWrite, 0)
	u := Usage{
		Input:     max(delta.Input-cached-write, 0),
		CacheRead: cached,
		Write5m:   write,
		Output:    max(delta.Output, 0),
		Fast:      l.codex.fast,
	}
	// The long-context price is per request: when one event covers several
	// requests, the last one's prompt decides it rather than their sum.
	if last := info.Last; last != nil && last.Input > 0 {
		u.Request = last.Input
	}
	l.known = true
	l.add(l.codex.model, u, 1)
	return true
}

// Spend is the ledger's total so far.
func (l *Ledger) Spend() Spend {
	s := Spend{Known: l.known}
	for _, m := range l.models {
		s.Models = append(s.Models, *m)
	}
	sort.Slice(s.Models, func(i, j int) bool {
		if s.Models[i].USD != s.Models[j].USD {
			return s.Models[i].USD > s.Models[j].USD
		}
		return s.Models[i].Model < s.Models[j].Model
	})
	return s
}
