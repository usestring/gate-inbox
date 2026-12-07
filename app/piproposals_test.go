package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/piproposals"
)

// The try verb refuses before any model call when it cannot make one
// properly: no key, no calls, no cap, or a verb it does not know. No test
// makes a live call.
func TestPiProposalsTryRefusesBeforeCalling(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "calls.json")
	if err := os.WriteFile(empty, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		key  string
		want string
	}{
		"no key":           {nil, "", piproposals.ErrNoKey.Error()},
		"a zero cap":       {[]string{"--cap", "0"}, "k", "--cap must be at least 1"},
		"an empty file":    {[]string{"--calls", empty}, "k", "holds no calls"},
		"a stray argument": {[]string{"now"}, "k", "usage: gate-inbox pi-proposals try"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := runPiProposalsTry(&out, tc.args, t.TempDir(), tc.key)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("printed %q before refusing", out.String())
			}
		})
	}
	if err := runPiProposals(&bytes.Buffer{}, []string{"approve", "1"}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("approve: %v, want the usage", err)
	}
	if errors.Is(runPiProposals(&bytes.Buffer{}, nil, t.TempDir()), piproposals.ErrNoKey) {
		t.Fatal("no verb reached the key check")
	}
}

func TestPiProposalsExportWritesLabelledCases(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	log := `{"event":"block","id":"a1","at":"2026-11-10T11:00:00Z","session":"s1","tool":"bash","args":{"command":"make deploy"},"decision":"ask","layer":"rule"}
{"event":"choice","id":"a1","session":"s1","choice":"no"}
{"event":"block","id":"d1","at":"2026-11-10T11:00:00Z","session":"s1","tool":"bash","args":{"command":"make clean"},"decision":"deny","layer":"rule"}
not json
`
	if err := os.WriteFile(filepath.Join(dir, pigate.BlockLogName), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runPiProposalsExport(&out, &bytes.Buffer{}, nil, dir, now); err != nil {
		t.Fatal(err)
	}
	var set piproposals.EvalSet
	if err := json.Unmarshal(out.Bytes(), &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Calls) != 1 || set.Calls[0].ID != "a1" || set.Calls[0].Label != piproposals.LabelUpheld {
		t.Fatalf("calls = %+v", set.Calls)
	}

	file := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(file, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runPiProposalsExport(&out, &bytes.Buffer{}, []string{"--settle", "30m", "--out", file}, dir, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 || out.Len() != 0 {
		t.Fatalf("--out: %v, %v, stdout %q", info, err, out.String())
	}
	raw, _ := os.ReadFile(file)
	if err := json.Unmarshal(raw, &set); err != nil || len(set.Calls) != 2 {
		t.Fatalf("--out cases = %+v, %v", set.Calls, err)
	}

	if err := runPiProposalsExport(&out, &bytes.Buffer{}, []string{"extra"}, dir, now); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("a stray argument: %v", err)
	}
}
