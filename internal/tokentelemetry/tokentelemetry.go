// Package tokentelemetry records the tokens Gate Inbox puts in front of an
// agent's model, attributed to the feature that did it, and the idle
// sessions its deliveries wake.
//
// Everything stays in the board's own state.db; nothing here opens a
// network connection. Tokens are estimated rather than counted: the only
// exact count is Anthropic's count_tokens endpoint, a network call per
// injection, which a local tool must not make by default. The estimate is
// characters over a per-surface ratio measured with count_tokens on real
// samples (see Ratio), close enough to rank features and track a change.
//
// A record is never worth a delivery or a tool result. Call sites hand
// events to a buffered queue and return; a full queue, a busy database or
// any write error drops the row.
package tokentelemetry

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/promptcache"
	"github.com/usestring/gate-inbox/internal/store"
)

// Env turns the ledger off when set to "off" or "0".
const Env = "GATE_INBOX_TOKEN_TELEMETRY"

// Features. Detail narrows each one: the tool for FeatureMCP, the hook verb
// for FeatureHook, the extension for FeatureExtension.
const (
	FeatureMessage   = "message"   // another session's send_session / send_children
	FeatureNotice    = "notice"    // a board notice: child rests, dialogs, reminders
	FeatureExtension = "extension" // a message an extension queued
	FeatureOperator  = "operator"  // a line the operator or a relay sent from a shell
	FeatureBrief     = "brief"     // a create_session brief, typed as the first prompt
	FeatureMCP       = "mcp"       // a Gate Inbox MCP tool result
	FeatureHook      = "hook"      // hook additionalContext, block reasons and notes
)

// Surface is a kind of text with its own characters-per-token ratio.
type Surface int

const (
	// Framing is envelope headers, tags and seals: ids, nonces and base64,
	// which tokenise badly.
	Framing Surface = iota
	// Body is an agent-written message or brief.
	Body
	// Prose is a hook note or other fixed English text.
	Prose
	// ToolResult is an MCP tool's text result.
	ToolResult
)

// Ratio is characters per token for each surface, from count_tokens
// (claude-opus-5-5) over 2 to 6 real samples per surface taken from a
// week of a busy board's transcripts: framing 2.2, send_session bodies 2.8,
// prose hooks 3.1 to 3.5, tool results 2.0 to 2.6. chars/4, the usual rule
// of thumb, undercounts framing by about 45%.
var Ratio = map[Surface]float64{
	Framing:    2.2,
	Body:       2.8,
	Prose:      3.3,
	ToolResult: 2.3,
}

func Estimate(s Surface, chars int) int {
	if chars <= 0 {
		return 0
	}
	return int(float64(chars)/Ratio[s] + 0.5)
}

// Chars counts what the ratios were measured in: characters, not bytes.
func Chars(text string) int { return utf8.RuneCountInString(text) }

func Event(feature, detail, sender, receiver string, s Surface, text string) store.TokenEvent {
	chars := Chars(text)
	return store.TokenEvent{Feature: feature, Detail: detail, Sender: sender, Receiver: receiver,
		Chars: chars, Tokens: Estimate(s, chars)}
}

func Disabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(Env)))
	return v == "off" || v == "0" || v == "false"
}

// Thresholds for a cache wake: a delivery into a session idle at least
// WakeAfter is recorded. Past an hour even the long-TTL cache is gone.
const (
	WakeAfter = 5 * time.Minute
	// Retention is how long rows are kept.
	Retention = 30 * 24 * time.Hour
	// wakeGiveUp is when a wake whose turn never appeared is settled as
	// lost.
	wakeGiveUp = 6 * time.Hour
	queueSize  = 256
)

// Recorder writes events from one process into one store, off the caller's
// goroutine.
type Recorder struct {
	open func() (*store.Store, error)
	// ownsStore is set when open opens a store of the recorder's own
	// (ForDir), which the writer closes when it stops; With's store is the
	// caller's.
	ownsStore bool
	jobs      chan job

	// mu guards running and closed, and every send on jobs, so a send
	// never races the close of the channel.
	mu      sync.Mutex
	running bool
	closed  bool
	// stopped is closed when the writer goroutine has returned.
	stopped chan struct{}

	// cache reads a session's transcript state; replaced in tests.
	cache func(cwd, agentSessionID string) promptcache.State
	now   func() time.Time
}

type job struct {
	events []store.TokenEvent
	wake   *wakeProbe
	done   chan struct{}
}

type wakeProbe struct {
	at                  time.Time
	receiver, sender    string
	feature             string
	messageID           int64
	cwd, agentSessionID string
}

var (
	registry    sync.Map // *store.Store or config dir -> *Recorder
	nopRecorder = &Recorder{}
)

// With is the process's recorder for an open store.
func With(st *store.Store) *Recorder {
	if st == nil || Disabled() {
		return nopRecorder
	}
	if r, ok := registry.Load(st); ok {
		return r.(*Recorder)
	}
	r, _ := registry.LoadOrStore(st, newRecorder(func() (*store.Store, error) { return st, nil }))
	return r.(*Recorder)
}

// ForDir is the process's recorder for the store in configDir, opened on
// first write by the recorder's own goroutine.
func ForDir(configDir string) *Recorder {
	if configDir == "" || Disabled() {
		return nopRecorder
	}
	if r, ok := registry.Load(configDir); ok {
		return r.(*Recorder)
	}
	path := filepath.Join(configDir, "state.db")
	fresh := newRecorder(func() (*store.Store, error) {
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
		return store.Open(path)
	})
	fresh.ownsStore = true
	r, _ := registry.LoadOrStore(configDir, fresh)
	return r.(*Recorder)
}

// CloseDir stops the recorder ForDir holds for configDir: it waits up to
// timeout for what is queued to be written, then closes the store the
// recorder opened. A process that recorded into configDir calls it before
// it exits, or the last calls' rows are written after it has shut down, or
// not at all. A later ForDir starts a new recorder.
func CloseDir(configDir string, timeout time.Duration) {
	if r, ok := registry.LoadAndDelete(configDir); ok {
		r.(*Recorder).close(timeout)
	}
}

func newRecorder(open func() (*store.Store, error)) *Recorder {
	reader := promptcache.NewReader(promptcache.DefaultRoot())
	return &Recorder{
		open:    open,
		jobs:    make(chan job, queueSize),
		stopped: make(chan struct{}),
		cache:   reader.Lookup,
		now:     time.Now,
	}
}

// close stops taking jobs and waits up to timeout for the writer to finish
// the ones queued.
func (r *Recorder) close(timeout time.Duration) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	running := r.running
	close(r.jobs)
	r.mu.Unlock()
	if !running {
		return
	}
	select {
	case <-r.stopped:
	case <-time.After(timeout):
		logging.Debug("token ledger: writer still busy at close", "timeout", timeout)
	}
}

// Record queues events. It never blocks: a full queue drops them.
func (r *Recorder) Record(events ...store.TokenEvent) {
	if r == nil || r.jobs == nil || len(events) == 0 {
		return
	}
	at := r.now()
	for i := range events {
		if events[i].At.IsZero() {
			events[i].At = at
		}
	}
	r.enqueue(job{events: events})
}

func (r *Recorder) enqueue(j job) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if !r.running {
		r.running = true
		go r.run()
	}
	select {
	case r.jobs <- j:
		return true
	default:
		return false
	}
}

// Flush waits up to timeout for what is queued to be written, for a
// short-lived process about to exit.
func (r *Recorder) Flush(timeout time.Duration) {
	if r == nil || r.jobs == nil {
		return
	}
	done := make(chan struct{})
	if !r.enqueue(job{done: done}) {
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (r *Recorder) run() {
	defer close(r.stopped)
	var st *store.Store
	defer func() {
		if st != nil && r.ownsStore {
			_ = st.Close()
		}
	}()
	// Pruned once a day rather than once a process: the board runs for
	// weeks between restarts.
	var prunedAt time.Time
	for j := range r.jobs {
		if st == nil {
			opened, err := r.open()
			if err != nil {
				logging.Debug("token ledger: store not open", logging.Err(err))
			} else {
				st = opened
			}
		}
		if st != nil {
			if now := r.now(); now.Sub(prunedAt) > 24*time.Hour {
				prunedAt = now
				_ = st.PruneTokenLedger(now.Add(-Retention))
			}
			r.write(st, j)
		}
		if j.done != nil {
			close(j.done)
		}
	}
}

func (r *Recorder) write(st *store.Store, j job) {
	if err := st.RecordTokenEvents(j.events); err != nil {
		logging.Debug("token ledger: dropped events", "events", len(j.events), logging.Err(err))
	}
	if j.wake == nil {
		return
	}
	r.probeWake(st, *j.wake)
	r.Resolve(st, 20)
}

// probeWake records a wake when the receiver's last turn, read from its
// transcript, is WakeAfter or more before the delivery.
func (r *Recorder) probeWake(st *store.Store, p wakeProbe) {
	if p.cwd == "" {
		return
	}
	state := r.cache(p.cwd, p.agentSessionID)
	// A turn stamped after the delivery is the delivery's own: the probe ran
	// late, and the gap before it can no longer be read.
	if !state.Known || state.Transcript == "" || state.LastTurnAt.IsZero() || !state.LastTurnAt.Before(p.at) {
		return
	}
	idle := p.at.Sub(state.LastTurnAt)
	if idle < WakeAfter {
		return
	}
	info, err := os.Stat(state.Transcript)
	if err != nil {
		return
	}
	if err := st.RecordCacheWake(store.CacheWake{
		At: p.at, Receiver: p.receiver, Sender: p.sender, Feature: p.feature, MessageID: p.messageID,
		IdleFor: idle, Transcript: state.Transcript, Offset: info.Size(),
	}); err != nil {
		logging.Debug("token ledger: dropped a cache wake", logging.Err(err))
	}
}

// Resolve settles up to limit pending wakes from their transcripts: the
// first assistant turn after the delivery carries the cache_creation and
// cache_read the wake cost.
func (r *Recorder) Resolve(st *store.Store, limit int) {
	now := time.Now()
	if r != nil && r.now != nil {
		now = r.now()
	}
	pending, err := st.PendingCacheWakes(now, limit)
	if err != nil {
		return
	}
	for _, w := range pending {
		usage, _, ok := promptcache.FirstUsageAfter(w.Transcript, w.Offset, w.At)
		switch {
		case ok:
			_ = st.SettleCacheWake(w.ID, store.WakeResolved, usage.CacheCreationInputTokens, usage.CacheReadInputTokens)
		case now.Sub(w.At) > wakeGiveUp:
			_ = st.SettleCacheWake(w.ID, store.WakeLost, 0, 0)
		}
	}
}

// Delivered records messages typed into sess as text, one event per
// message, and probes for a cache wake. The framing -- everything in text
// that is not a body -- is shared out evenly across the batch.
func (r *Recorder) Delivered(sess store.Session, text string, msgs []store.InboxMessage, at time.Time) {
	if r == nil || r.jobs == nil || len(msgs) == 0 {
		return
	}
	bodies := 0
	for _, m := range msgs {
		bodies += Chars(m.Body)
	}
	framing := max(Chars(text)-bodies, 0)
	share := framing / len(msgs)
	events := make([]store.TokenEvent, 0, len(msgs))
	for i, m := range msgs {
		frame := share
		if i == 0 {
			frame += framing - share*len(msgs)
		}
		body := Chars(m.Body)
		feature, detail := Classify(m)
		events = append(events, store.TokenEvent{
			At: at, Feature: feature, Detail: detail, Sender: m.SenderID, Receiver: sess.ID, MessageID: m.ID,
			Chars: body + frame, Tokens: Estimate(Body, body) + Estimate(Framing, frame),
		})
	}
	head := events[0]
	r.enqueue(job{events: events, wake: r.probe(sess, at, head.Sender, head.Feature, head.MessageID)})
}

// Brief records a create_session brief typed in as sess's first prompt.
func (r *Recorder) Brief(sess store.Session, text string, at time.Time) {
	if r == nil || r.jobs == nil || text == "" {
		return
	}
	ev := Event(FeatureBrief, "", store.SpawnerOf(sess), sess.ID, Body, text)
	ev.At = at
	r.enqueue(job{events: []store.TokenEvent{ev}})
}

func (r *Recorder) probe(sess store.Session, at time.Time, sender, feature string, messageID int64) *wakeProbe {
	if sess.Tool != "claude" {
		return nil
	}
	return &wakeProbe{at: at, receiver: sess.ID, sender: sender, feature: feature, messageID: messageID,
		cwd: sess.Cwd, agentSessionID: sess.AgentSessionID}
}

// Classify names the feature a queued message belongs to.
func Classify(m store.InboxMessage) (feature, detail string) {
	if store.SpeaksAsOperator(m.SenderID) {
		return FeatureOperator, ""
	}
	if id, ok := store.ExtensionSender(m.SenderID); ok {
		return FeatureExtension, id
	}
	// A child-rest notice is queued under the child's own id, so the
	// subject is what tells it from that child's message.
	if store.FromSystem(m.SenderID) || strings.HasPrefix(m.Subject, "child-rest") {
		return FeatureNotice, subjectKind(m.Subject)
	}
	// An agent's subject is its own free text, so it is not kept.
	return FeatureMessage, ""
}

// subjectKind keeps a subject's leading word, which names the kind of
// notice; the rest is usually a session or message id.
func subjectKind(subject string) string {
	end := strings.IndexAny(subject, ":/ ")
	if end >= 0 {
		subject = subject[:end]
	}
	if len(subject) > 32 {
		subject = subject[:32]
	}
	return subject
}
