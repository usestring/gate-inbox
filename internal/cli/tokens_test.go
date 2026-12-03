package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

func TestTokensRecordThenReportAsJSON(t *testing.T) {
	dir := tmuxtest.ScratchDir(t)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCacheWake(store.CacheWake{At: time.Now().Add(-time.Minute), Receiver: "abc", Feature: "message",
		IdleFor: 2 * time.Hour, Transcript: filepath.Join(dir, "missing.jsonl")}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	lifecycle := strings.Repeat("l", 330)
	if err := runTokensRecord(strings.NewReader(lifecycle), []string{"--feature", "lifecycle"}, "abc", dir); err != nil {
		t.Fatal(err)
	}
	// An unknown flag, as from a newer hook, records nothing and fails nothing.
	if err := runTokensRecord(strings.NewReader("x"), []string{"--feature", "f", "--future-flag"}, "abc", dir); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runTokens(&out, []string{"--json", "--days", "1"}, "abc", dir); err != nil {
		t.Fatal(err)
	}
	var report TokensReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if len(report.Days) != 1 || report.Days[0].Feature != "lifecycle" || report.Days[0].Tokens != 100 {
		t.Fatalf("days = %+v", report.Days)
	}
	if len(report.Wakes) != 1 || report.Wakes[0].Bucket != ">1h" || report.Wakes[0].Wakes != 1 {
		t.Fatalf("wakes = %+v", report.Wakes)
	}
	if report.Size.Events != 1 || report.Ratios["framing"] != 2.2 {
		t.Fatalf("size/ratios = %+v %+v", report.Size, report.Ratios)
	}

	out.Reset()
	if err := runTokens(&out, []string{"--days", "1"}, "abc", dir); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lifecycle", ">1h", "est. tokens: lifecycle 100", "ledger: 1 events"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("report lacks %q:\n%s", want, out.String())
		}
	}
}
