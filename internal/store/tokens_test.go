package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func openLedger(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(tmuxtest.ScratchDir(t), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestTokenDaysTotalEachFeatureByUTCDay(t *testing.T) {
	st := openLedger(t)
	day1 := time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC)
	day2 := day1.Add(2 * time.Hour)
	if err := st.RecordTokenEvents([]TokenEvent{
		{At: day1, Feature: "mcp", Detail: "read_session", Receiver: "a", Chars: 230, Tokens: 100},
		{At: day1, Feature: "mcp", Detail: "read_session", Receiver: "b", Chars: 23, Tokens: 10},
		{At: day2, Feature: "message", Sender: "a", Receiver: "b", MessageID: 7, Chars: 28, Tokens: 10},
	}); err != nil {
		t.Fatal(err)
	}
	days, err := st.TokenDays(day1.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []TokenDay{
		{Day: "2026-12-01", Feature: "mcp", Detail: "read_session", Events: 2, Chars: 253, Tokens: 110},
		{Day: "2026-12-02", Feature: "message", Events: 1, Chars: 28, Tokens: 10},
	}
	if len(days) != len(want) {
		t.Fatalf("days = %+v", days)
	}
	for i := range want {
		if days[i] != want[i] {
			t.Fatalf("day %d = %+v, want %+v", i, days[i], want[i])
		}
	}
	if later, _ := st.TokenDays(day2.Add(time.Hour)); len(later) != 0 {
		t.Fatalf("since filter kept %+v", later)
	}
}

func TestCacheWakesSettleOnceAndBucketByIdle(t *testing.T) {
	st := openLedger(t)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, idle := range []time.Duration{10 * time.Minute, 2 * time.Hour} {
		if err := st.RecordCacheWake(CacheWake{At: at, Receiver: "b", Sender: "a", Feature: "message",
			IdleFor: idle, Transcript: "/t.jsonl", Offset: 42}); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := st.PendingCacheWakes(at.Add(time.Second), 10)
	if err != nil || len(pending) != 2 || pending[0].Offset != 42 || pending[1].IdleFor != 2*time.Hour {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if none, _ := st.PendingCacheWakes(at, 10); len(none) != 0 {
		t.Fatalf("a wake at the cutoff is not before it: %+v", none)
	}
	if err := st.SettleCacheWake(pending[1].ID, WakeResolved, 300_000, 0); err != nil {
		t.Fatal(err)
	}
	// Settled once: a second settle of the same wake changes nothing.
	if err := st.SettleCacheWake(pending[1].ID, WakeLost, 0, 0); err != nil {
		t.Fatal(err)
	}
	days, err := st.WakeDays(at.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 {
		t.Fatalf("wake days = %+v", days)
	}
	if d := days[0]; d.Bucket != ">1h" || d.Wakes != 1 || d.Resolved != 1 || d.CacheCreation != 300_000 {
		t.Fatalf(">1h bucket = %+v", d)
	}
	if d := days[1]; d.Bucket != ">5m" || d.Wakes != 1 || d.Resolved != 0 {
		t.Fatalf(">5m bucket = %+v", d)
	}
}

func TestPruneTokenLedgerDropsOnlyOldRows(t *testing.T) {
	st := openLedger(t)
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	old, fresh := now.AddDate(0, 0, -31), now.AddDate(0, 0, -1)
	if err := st.RecordTokenEvents([]TokenEvent{
		{At: old, Feature: "hook", Chars: 1, Tokens: 1},
		{At: fresh, Feature: "hook", Chars: 1, Tokens: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCacheWake(CacheWake{At: old, Receiver: "b", Feature: "notice", IdleFor: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneTokenLedger(now.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	size, err := st.TokenLedgerSize()
	if err != nil {
		t.Fatal(err)
	}
	if size.Events != 1 || size.Wakes != 0 || !size.OldestEvent.Equal(fresh) || size.EventBytes == 0 {
		t.Fatalf("size after prune = %+v", size)
	}
}
