package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
