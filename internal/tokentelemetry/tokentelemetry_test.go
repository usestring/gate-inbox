package tokentelemetry

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/promptcache"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func openStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := tmuxtest.ScratchDir(t)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, dir
}

func assistantLine(stamp time.Time, cacheRead, cacheCreation int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"claude-opus-5-5","usage":`+
		`{"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d}}}}`,
		stamp.UTC().Format(time.RFC3339Nano), cacheRead, cacheCreation, cacheCreation) + "\n"
}

// testRecorder writes into st and reads the receiver's last turn from
// lastTurn instead of a real transcript directory.
func testRecorder(st *store.Store, transcript string, lastTurn time.Time, now time.Time) *Recorder {
	r := newRecorder(func() (*store.Store, error) { return st, nil })
	r.cache = func(cwd, agentSessionID string) promptcache.State {
		return promptcache.State{Known: true, Transcript: transcript, LastTurnAt: lastTurn}
	}
	r.now = func() time.Time { return now }
	return r
}

func TestEstimateUsesEachSurfacesRatio(t *testing.T) {
	if got := Estimate(Framing, 220); got != 100 {
		t.Fatalf("framing 220 chars = %d tokens, want 100", got)
	}
	if got := Estimate(Prose, 330); got != 100 {
		t.Fatalf("prose 330 chars = %d tokens, want 100", got)
	}
	if got := Estimate(Body, 0); got != 0 {
		t.Fatalf("no text = %d tokens", got)
	}
	if got := Chars("héllo"); got != 5 {
		t.Fatalf("chars count runes, got %d", got)
	}
}

func TestClassifyNamesTheFeatureBehindEachSender(t *testing.T) {
	cases := []struct {
		msg             store.InboxMessage
		feature, detail string
	}{
		{store.InboxMessage{SenderID: "abc12345", Subject: "which-branch"}, FeatureMessage, ""},
		{store.InboxMessage{SenderID: "abc12345", Subject: store.ChildRestSubject("abc12345")}, FeatureNotice, "child-rest"},
		{store.InboxMessage{SenderID: store.SystemSenderID, Subject: "hogs:cpu"}, FeatureNotice, "hogs"},
		{store.InboxMessage{SenderID: store.ExtensionSenderID("autohandoff")}, FeatureExtension, "autohandoff"},
		{store.InboxMessage{SenderID: store.HumanSenderID}, FeatureOperator, ""},
	}
	for _, c := range cases {
		if feature, detail := Classify(c.msg); feature != c.feature || detail != c.detail {
			t.Errorf("Classify(%+v) = %s/%s, want %s/%s", c.msg, feature, detail, c.feature, c.detail)
		}
	}
}

func TestDeliveredSplitsABatchAndRecordsAWakeItsTurnLaterResolves(t *testing.T) {
	st, _ := openStore(t)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	transcript := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(transcript, []byte(assistantLine(at.Add(-2*time.Hour), 200_000, 0)), 0o644); err != nil {
		t.Fatal(err)
	}
	r := testRecorder(st, transcript, at.Add(-2*time.Hour), at.Add(time.Minute))
	sess := store.Session{ID: "recv", Tool: "claude", Cwd: "/work"}
	msgs := []store.InboxMessage{
		{ID: 1, SenderID: "send", Body: strings.Repeat("a", 28)},
		{ID: 2, SenderID: store.SystemSenderID, Subject: "hogs:x", Body: strings.Repeat("b", 28)},
	}
	text := strings.Repeat("f", 45) + msgs[0].Body + msgs[1].Body // 45 framing chars
	r.Delivered(sess, text, msgs, at)
	r.Flush(5 * time.Second)

	days, err := st.TokenDays(at.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]store.TokenDay{}
	for _, d := range days {
		got[d.Feature] = d
	}
	// 45 framing chars split 23/22, the remainder on the head.
	if m := got[FeatureMessage]; m.Chars != 28+23 || m.Tokens != int64(10+Estimate(Framing, 23)) {
		t.Fatalf("message = %+v", m)
	}
	if n := got[FeatureNotice]; n.Detail != "hogs" || n.Chars != 28+22 {
		t.Fatalf("notice = %+v", n)
	}

	wakes, err := st.PendingCacheWakes(at.Add(time.Second), 10)
	if err != nil || len(wakes) != 1 {
		t.Fatalf("wakes = %+v, %v", wakes, err)
	}
	if w := wakes[0]; w.IdleFor != 2*time.Hour || w.Sender != "send" || w.Feature != FeatureMessage || w.MessageID != 1 {
		t.Fatalf("wake = %+v", w)
	}

	// The woken turn is written later; a resolve reads it from the offset.
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(f, `{"type":"user","timestamp":"2026-12-02T10:00:01Z"}`+"\n"+assistantLine(at.Add(4*time.Second), 0, 205_000))
	f.Close()
	r.Resolve(st, 10)
	wakeDays, err := st.WakeDays(at.Add(-time.Hour))
	if err != nil || len(wakeDays) != 1 {
		t.Fatalf("wake days = %+v, %v", wakeDays, err)
	}
	if d := wakeDays[0]; d.Bucket != ">1h" || d.Resolved != 1 || d.CacheCreation != 205_000 || d.CacheRead != 0 {
		t.Fatalf("resolved wake = %+v", d)
	}
}

func TestNoWakeForAWarmSessionOrALateProbe(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for name, lastTurn := range map[string]time.Time{
		"warm":       at.Add(-4 * time.Minute),
		"late probe": at.Add(3 * time.Second),
	} {
		t.Run(name, func(t *testing.T) {
			st, _ := openStore(t)
			transcript := filepath.Join(t.TempDir(), "s.jsonl")
			if err := os.WriteFile(transcript, []byte(assistantLine(lastTurn, 1, 0)), 0o644); err != nil {
				t.Fatal(err)
			}
			r := testRecorder(st, transcript, lastTurn, at)
			r.Delivered(store.Session{ID: "recv", Tool: "claude", Cwd: "/w"}, "x", []store.InboxMessage{{ID: 1, SenderID: "s", Body: "x"}}, at)
			r.Flush(5 * time.Second)
			if wakes, _ := st.PendingCacheWakes(at.Add(time.Hour), 10); len(wakes) != 0 {
				t.Fatalf("wakes = %+v", wakes)
			}
		})
	}
}

func TestAWakeWhoseTurnNeverCameIsSettledLost(t *testing.T) {
	st, _ := openStore(t)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := st.RecordCacheWake(store.CacheWake{At: at, Receiver: "r", Feature: FeatureNotice, IdleFor: time.Hour,
		Transcript: filepath.Join(t.TempDir(), "gone.jsonl")}); err != nil {
		t.Fatal(err)
	}
	r := testRecorder(st, "", time.Time{}, at.Add(time.Hour))
	r.Resolve(st, 10)
	if pending, _ := st.PendingCacheWakes(at.Add(time.Second), 10); len(pending) != 1 {
		t.Fatal("an hour on, the wake should still be waiting for its turn")
	}
	r.now = func() time.Time { return at.Add(7 * time.Hour) }
	r.Resolve(st, 10)
	if pending, _ := st.PendingCacheWakes(at.Add(time.Second), 10); len(pending) != 0 {
		t.Fatalf("past the give-up time the wake is settled, still pending: %+v", pending)
	}
}

func TestRecordNeverBlocksOnAStuckStore(t *testing.T) {
	release := make(chan struct{})
	r := newRecorder(func() (*store.Store, error) { <-release; return nil, os.ErrNotExist })
	defer close(release)
	done := make(chan struct{})
	go func() {
		for range queueSize * 4 {
			r.Record(store.TokenEvent{Feature: FeatureHook, Chars: 1, Tokens: 1})
		}
		r.Flush(10 * time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Record blocked on a store that never opened")
	}
}

func TestDisabledRecordsNothing(t *testing.T) {
	t.Setenv(Env, "off")
	st, dir := openStore(t)
	if r := With(st); r.jobs != nil {
		t.Fatal("With returned a live recorder with the ledger off")
	}
	if r := ForDir(dir); r.jobs != nil {
		t.Fatal("ForDir returned a live recorder with the ledger off")
	}
	With(st).Record(store.TokenEvent{Feature: FeatureHook})
	With(st).Flush(time.Millisecond)
}

func TestHookOutputPassesThroughAndCountsInjectedText(t *testing.T) {
	st, dir := openStore(t)
	var out bytes.Buffer
	h := CountHook(&out, dir, "recv", []string{"prompt-submit"})
	note := `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"` + strings.Repeat("n", 33) + `"}}` + "\n"
	fmt.Fprint(h, note)
	fmt.Fprint(h, `{"decision":"block","reason":"`+strings.Repeat("r", 33)+`"}`+"\n")
	fmt.Fprint(h, `{"hookSpecificOutput":{"permissionDecision":"allow"}}`+"\n")
	h.Done()
	if !strings.HasPrefix(out.String(), note) || strings.Count(out.String(), "\n") != 3 {
		t.Fatalf("output altered: %q", out.String())
	}
	days, err := st.TokenDays(time.Now().Add(-time.Hour))
	if err != nil || len(days) != 1 {
		t.Fatalf("days = %+v, %v", days, err)
	}
	if d := days[0]; d.Feature != FeatureHook || d.Detail != "prompt-submit" || d.Events != 2 || d.Chars != 66 || d.Tokens != 20 {
		t.Fatalf("hook day = %+v", d)
	}
}

func TestHookOutputWithNothingInjectedOpensNoStore(t *testing.T) {
	dir := t.TempDir()
	h := CountHook(&bytes.Buffer{}, dir, "recv", []string{"session-start"})
	fmt.Fprintln(h, `{"hookSpecificOutput":{"permissionDecision":"allow"}}`)
	h.Done()
	if _, err := os.Stat(filepath.Join(dir, "state.db")); !os.IsNotExist(err) {
		t.Fatalf("a hook that injected nothing touched the store: %v", err)
	}
}

// CloseDir returns only once the queued rows are written and the recorder's
// store is closed, so the config dir can be removed right after it: the MCP
// server's last tool results are recorded before it exits, and a test's
// TempDir cleanup finds nothing still writing. A recorder kept past the
// close drops what it is given rather than panicking on the closed queue.
func TestCloseDirWritesWhatIsQueuedAndStops(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	r := ForDir(dir)
	r.Record(Event(FeatureMCP, "report_status", "", "session-1", ToolResult, strings.Repeat("x", 33)))
	CloseDir(dir, 10*time.Second)
	r.Record(Event(FeatureMCP, "report_status", "", "session-1", ToolResult, "after close"))
	r.Flush(time.Millisecond)
	if ForDir(dir) == r {
		t.Fatal("ForDir returned the closed recorder")
	}
	CloseDir(dir, time.Second)

	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	days, err := st.TokenDays(time.Now().Add(-time.Hour))
	if err != nil || len(days) != 1 || days[0].Events != 1 {
		t.Fatalf("days = %+v, %v; want the one row queued before the close", days, err)
	}
}
