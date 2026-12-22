package tracing

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/logging"
)

// OTLP's JSON encoding is written out by hand here rather than pulled in.
//
// The alternative was the OpenTelemetry SDK, which for this one exporter adds
// forty-three modules including grpc, protobuf and genproto to a program with
// seventeen direct dependencies, and moved an unrelated one's version when
// tried. OTLP/JSON is a stable wire format and Axiom maps it to the same
// fields either way, so the dependency buys nothing this cannot state in a
// hundred lines. What it does buy -- context propagation across goroutines --
// is not wanted: the spans here come from measurements a pass already took.
const (
	axiomEndpoint = "https://api.axiom.co/v1/traces"

	// DatasetEnv names the destination, and has to: Axiom rejects an ingest
	// to a dataset that does not exist, and creating one needs an org admin
	// rather than an ingest token.
	//
	// TokenEnv carries the token itself. Left unset, secret.go reads it
	// from a named Secret Manager secret on the first send, so turning
	// tracing on need not put a token in a profile or a history file.
	TokenEnv   = "AXIOM_TRACE_TOKEN"
	DatasetEnv = "GATE_INBOX_TRACE_DATASET"

	// givingUpAfter is how many consecutive failed sends end the attempt. A
	// board on a network that cannot reach Axiom must not spend the rest of
	// the day posting into it every two seconds, and the operator must not
	// have a log filling with the same line.
	givingUpAfter = 5

	// flushEvery bounds how long a span waits to be shipped. A trace that
	// arrives two seconds late is no less true, and batching is what keeps
	// this off the poll's clock.
	flushEvery = 2 * time.Second

	// queueDepth is how many pass-sized batches may be in flight. Two
	// hundred is minutes of passes: far more than a slow flush needs, and
	// small enough that a destination that has stopped answering costs
	// memory that is bounded rather than memory that is not.
	queueDepth = 200
)

// Tracer owns the export goroutine. One exists per process, or none.
type Tracer struct {
	queue   chan []Span
	done    chan struct{}
	wg      sync.WaitGroup
	dropped atomic.Int64
	// closeOnce guards done: Close is deferred at startup and also reachable
	// from a caller that wants the spans flushed early, and closing a closed
	// channel is a panic rather than a no-op.
	closeOnce sync.Once
	ship      func([]byte) error
	// closeSink releases whatever ship writes through, once the exporter has
	// stopped and the last batch is on disk.
	closeSink func() error
	// where is what a startup line tells the operator, so a run that is
	// recording says where to go and look.
	where string
}

// Start begins exporting, or returns (nil, nil) when spec is empty -- the
// case that must stay free, since it is every run that did not ask for this.
func Start(spec string) (*Tracer, error) {
	sink, target, err := Resolve(spec)
	if err != nil || sink == "" {
		return nil, err
	}
	tracer := &Tracer{queue: make(chan []Span, queueDepth), done: make(chan struct{})}
	switch sink {
	case "file":
		file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, fmt.Errorf("trace file: %w", err)
		}
		var mu sync.Mutex
		tracer.where = target
		tracer.closeSink = file.Close
		tracer.ship = func(body []byte) error {
			mu.Lock()
			defer mu.Unlock()
			_, err := file.Write(append(body, '\n'))
			return err
		}
	case "axiom":
		dataset := strings.TrimSpace(os.Getenv(DatasetEnv))
		if dataset == "" {
			return nil, fmt.Errorf("%s=axiom needs %s: the dataset to send to", Env, DatasetEnv)
		}
		client := &http.Client{Timeout: 30 * time.Second}
		tracer.where = axiomEndpoint + " dataset=" + dataset
		// Resolved on the exporter's goroutine, at the first send rather than
		// at startup: reading the secret shells out to gcloud and costs about
		// a second, which opening the board should not wait on.
		var (
			once     sync.Once
			token    string
			tokenErr error
		)
		tracer.ship = func(body []byte) error {
			once.Do(func() { token, tokenErr = resolveToken() })
			if tokenErr != nil {
				return tokenErr
			}
			return postOTLP(client, token, dataset, body)
		}
	}
	tracer.wg.Add(1)
	go tracer.run()
	live.Store(tracer)
	return tracer, nil
}

// Where names the destination, for the line that tells an operator a run is
// recording and where the spans went.
func (t *Tracer) Where() string {
	if t == nil {
		return ""
	}
	return t.where
}

// Close stops exporting and flushes what is already queued. It is safe on a
// nil Tracer so a caller can defer it without first testing whether tracing
// was ever switched on.
func (t *Tracer) Close() error {
	if t == nil {
		return nil
	}
	live.Store(nil)
	t.closeOnce.Do(func() { close(t.done) })
	t.wg.Wait()
	if t.closeSink != nil {
		return t.closeSink()
	}
	return nil
}

// stop takes this tracer off the recording path without tearing down the
// goroutine that is running inside it. Callers keep enqueueing into a channel
// nobody drains only until the next atomic load, which is the next span.
func (t *Tracer) stop() {
	live.CompareAndSwap(t, nil)
}

func (t *Tracer) enqueue(spans []Span) {
	select {
	case t.queue <- spans:
	default:
		t.dropped.Add(1)
	}
}

func (t *Tracer) run() {
	defer t.wg.Done()
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	var batch []Span
	failures := 0
	flush := func() {
		if len(batch) == 0 {
			return
		}
		body, err := encode(batch)
		batch = nil
		if err != nil {
			return
		}
		// A destination that refuses the batch loses it. Retrying would
		// grow the queue behind a board that is already struggling, which
		// is the one thing this must not do to the program it measures.
		if err := t.ship(body); err != nil {
			failures++
			if failures == givingUpAfter {
				logging.Warn("tracing gave up; nothing further will be sent",
					"to", t.where, "err", err)
				t.stop()
			}
			return
		}
		failures = 0
	}
	for {
		select {
		case spans := <-t.queue:
			batch = append(batch, spans...)
			if len(batch) >= 512 {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-t.done:
			// Drain what is already queued before going: the spans from the
			// run that just ended are the ones somebody is about to read.
			for {
				select {
				case spans := <-t.queue:
					batch = append(batch, spans...)
					continue
				default:
				}
				break
			}
			flush()
			return
		}
	}
}

func postOTLP(client *http.Client, token, dataset string, body []byte) error {
	req, err := http.NewRequest(http.MethodPost, axiomEndpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Axiom-Dataset", dataset)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("axiom traces: %s", resp.Status)
	}
	return nil
}

// encode renders spans as one OTLP/JSON ExportTraceServiceRequest.
//
// It writes the JSON directly instead of building a map beside every span,
// attribute and value for encoding/json to walk. The maps were the larger
// half of a batch's allocations, spent on a goroutine whose only job is
// measurement, so the payload a trace costs was mostly its own packaging.
// The bytes are the ones that packaging produced: keys are written in the
// alphabetical order a map marshals in, strings take encoding/json's
// escaping (HTML escapes included), integers that OTLP carries as strings
// stay strings, and a NaN or infinite double still loses the batch to an
// error rather than leaving the board as a number no parser accepts.
func encode(spans []Span) ([]byte, error) {
	buf := make([]byte, 0, 512+len(spans)*256)
	buf = append(buf, `{"resourceSpans":[{"resource":{"attributes":`...)
	buf, err := appendAttrs(buf, resource())
	if err != nil {
		return nil, err
	}
	buf = append(buf, `},"scopeSpans":[{"scope":{"name":`...)
	buf = appendJSONString(buf, ServiceName)
	buf = append(buf, `},"spans":[`...)
	for i, span := range spans {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, `{"attributes":`...)
		buf, err = appendAttrs(buf, span.Attrs)
		if err != nil {
			return nil, err
		}
		buf = append(buf, `,"endTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, span.End.UnixNano(), 10)
		buf = append(buf, `","kind":1`...)
		// No links is no links field at all, as it was when the field was
		// only added once a span had some. A span that has links but none
		// worth sending keeps its empty array, which is what the map
		// encoder emitted for it.
		if len(span.links) > 0 {
			buf = append(buf, `,"links":[`...)
			first := true
			for _, l := range span.links {
				// A link is two ids and nothing else; one that is not hex
				// could be carrying anything, and is left off.
				if !hexID.MatchString(l.TraceID) || !hexID.MatchString(l.SpanID) {
					continue
				}
				if !first {
					buf = append(buf, ',')
				}
				first = false
				buf = append(buf, `{"spanId":`...)
				buf = appendJSONString(buf, l.SpanID)
				buf = append(buf, `,"traceId":`...)
				buf = appendJSONString(buf, l.TraceID)
				buf = append(buf, '}')
			}
			buf = append(buf, ']')
		}
		buf = append(buf, `,"name":`...)
		buf = appendJSONString(buf, HidePaths(span.Name))
		buf = append(buf, `,"parentSpanId":`...)
		buf = appendJSONString(buf, span.parentID)
		buf = append(buf, `,"spanId":`...)
		buf = appendJSONString(buf, span.spanID)
		buf = append(buf, `,"startTimeUnixNano":"`...)
		buf = strconv.AppendInt(buf, span.Start.UnixNano(), 10)
		buf = append(buf, `","status":{"code":`...)
		if span.Err != nil {
			buf = append(buf, `2,"message":`...)
			buf = appendJSONString(buf, scrubMessage(span.Err.Error()))
		} else {
			buf = append(buf, '1')
		}
		buf = append(buf, `},"traceId":`...)
		buf = appendJSONString(buf, span.traceID)
		buf = append(buf, '}')
	}
	buf = append(buf, `]}]}]}`...)
	return buf, nil
}

var hexID = regexp.MustCompile(`^[0-9a-f]{16,32}$`)

// appendAttrs writes attrs as they may leave the machine -- privatized in
// privateAttr, one attribute at a time -- as a JSON array.
func appendAttrs(buf []byte, attrs []Attr) ([]byte, error) {
	buf = append(buf, '[')
	first := true
	for _, attr := range attrs {
		attr, ok := privateAttr(attr)
		if !ok {
			continue
		}
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = append(buf, `{"key":`...)
		buf = appendJSONString(buf, attr.Key)
		buf = append(buf, `,"value":`...)
		var err error
		buf, err = appendValue(buf, attr.Value)
		if err != nil {
			return nil, err
		}
		buf = append(buf, '}')
	}
	return append(buf, ']'), nil
}

// appendValue writes one attribute's OTLP value. OTLP/JSON carries 64-bit
// integers as strings, which is the detail a hand-written encoder gets
// wrong and then reports as a field Axiom cannot aggregate.
func appendValue(buf []byte, value any) ([]byte, error) {
	switch typed := value.(type) {
	case string:
		buf = append(buf, `{"stringValue":`...)
		buf = appendJSONString(buf, typed)
	case bool:
		buf = strconv.AppendBool(append(buf, `{"boolValue":`...), typed)
	case int:
		buf = append(buf, `{"intValue":"`...)
		buf = strconv.AppendInt(buf, int64(typed), 10)
		buf = append(buf, `"}`...)
		return buf, nil
	case int64:
		buf = append(buf, `{"intValue":"`...)
		buf = strconv.AppendInt(buf, typed, 10)
		buf = append(buf, `"}`...)
		return buf, nil
	case float64:
		buf = append(buf, `{"doubleValue":`...)
		var err error
		buf, err = appendJSONFloat(buf, typed)
		if err != nil {
			return nil, err
		}
	case time.Duration:
		// Milliseconds, because every question asked of these spans is asked
		// in milliseconds and a nanosecond count reads as noise.
		buf = append(buf, `{"doubleValue":`...)
		var err error
		buf, err = appendJSONFloat(buf, float64(typed)/float64(time.Millisecond))
		if err != nil {
			return nil, err
		}
	default:
		buf = append(buf, `{"stringValue":`...)
		buf = appendJSONString(buf, fmt.Sprintf("%v", typed))
	}
	return append(buf, '}'), nil
}

// appendJSONString writes s as a JSON string with encoding/json's
// escaping, HTML escapes included, so the payload is byte for byte what
// marshaling the maps gave. Bytes that are not valid UTF-8 become the
// replacement character, as they did there.
func appendJSONString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	buf = append(buf, '"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			buf = append(buf, s[start:i]...)
			switch b {
			case '"', '\\':
				buf = append(buf, '\\', b)
			case '\n':
				buf = append(buf, `\n`...)
			case '\r':
				buf = append(buf, `\r`...)
			case '\t':
				buf = append(buf, `\t`...)
			default:
				buf = append(buf, `\u00`...)
				buf = append(buf, hex[b>>4], hex[b&0xf])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			buf = append(buf, s[start:i]...)
			buf = append(buf, "\uFFFD"...)
			i++
			start = i
			continue
		}
		if c == '\u2028' || c == '\u2029' {
			buf = append(buf, s[start:i]...)
			buf = append(buf, `\u202`...)
			buf = append(buf, hex[c&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	buf = append(buf, s[start:]...)
	return append(buf, '"')
}

// appendJSONFloat writes f as encoding/json writes a float64: the
// shortest decimal that reads back, in plain notation unless the exponent
// makes that unwieldy, and never a NaN or an infinity, which JSON has no
// spelling for.
func appendJSONFloat(buf []byte, f float64) ([]byte, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("tracing: unsupported float value %v", f)
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	buf = strconv.AppendFloat(buf, f, format, -1, 64)
	if format == 'e' {
		// The standard library writes e-09 where e-9 will do; drop the
		// zero it pads a one-digit exponent with.
		if n := len(buf); n >= 4 && buf[n-4] == 'e' && (buf[n-3] == '-' || buf[n-3] == '+') && buf[n-2] == '0' {
			buf = append(buf[:n-2], buf[n-1])
		}
	}
	return buf, nil
}

// encodeValue renders one attribute. OTLP/JSON carries 64-bit integers as
// strings, which is the detail a hand-written encoder gets wrong and then
// reports as a field Axiom cannot aggregate.
func encodeValue(value any) map[string]any {
	switch typed := value.(type) {
	case string:
		return map[string]any{"stringValue": typed}
	case bool:
		return map[string]any{"boolValue": typed}
	case int:
		return map[string]any{"intValue": strconv.Itoa(typed)}
	case int64:
		return map[string]any{"intValue": strconv.FormatInt(typed, 10)}
	case float64:
		return map[string]any{"doubleValue": typed}
	case time.Duration:
		// Milliseconds, because every question asked of these spans is asked
		// in milliseconds and a nanosecond count reads as noise.
		return map[string]any{"doubleValue": float64(typed) / float64(time.Millisecond)}
	default:
		return map[string]any{"stringValue": fmt.Sprintf("%v", typed)}
	}
}
