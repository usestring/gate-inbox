package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

func TestGroupPassesEveryIDAndTheGroup(t *testing.T) {
	fake := &fakeSessions{}
	var out bytes.Buffer
	if err := runGroup(&out, fake, []string{"a1b2c3d4", "e5f6a7b8", "--group", "work/payments"}, "cafe0001"); err != nil {
		t.Fatalf("group: %v", err)
	}
	if fake.callerID != "cafe0001" || strings.Join(fake.groupedIDs, ",") != "a1b2c3d4,e5f6a7b8" || *fake.groupedTo != "work/payments" {
		t.Fatalf("engine got caller %q ids %v group %v", fake.callerID, fake.groupedIDs, fake.groupedTo)
	}
	for _, id := range []string{"a1b2c3d4", "e5f6a7b8"} {
		if !strings.Contains(out.String(), "moved row-"+id) {
			t.Errorf("output %q does not report %s", out.String(), id)
		}
	}
}

// --group "" is the root; no --group at all is a usage error, so a caller
// that forgot it does not empty a heading.
func TestGroupNeedsTheGroupNamedEvenForTheRoot(t *testing.T) {
	fake := &fakeSessions{}
	if err := runGroup(&bytes.Buffer{}, fake, []string{"a1b2c3d4", "--group", ""}, "cafe0001"); err != nil {
		t.Fatalf("group to the root: %v", err)
	}
	if fake.groupedTo == nil || *fake.groupedTo != "" {
		t.Fatalf("engine got group %v, want the root", fake.groupedTo)
	}
	fake = &fakeSessions{}
	err := runGroup(&bytes.Buffer{}, fake, []string{"a1b2c3d4"}, "cafe0001")
	if err == nil || !strings.Contains(err.Error(), "--group is required") {
		t.Fatalf("group without --group = %v, want a usage error", err)
	}
	if fake.groupedTo != nil {
		t.Fatal("the engine was called without a group")
	}
	if err := runGroup(&bytes.Buffer{}, &fakeSessions{}, []string{"--group", "backend"}, "cafe0001"); err == nil {
		t.Fatal("group with no session ids succeeded")
	}
}

// A refusal prints with the rest and makes the command fail, JSON included.
func TestGroupFailsWhenAnySessionIsRefused(t *testing.T) {
	var out bytes.Buffer
	err := runGroup(&out, &fakeSessions{}, []string{"a1b2c3d4", "nested01", "--group", "backend", "--json"}, "cafe0001")
	if !errors.Is(err, errGroupRefused) {
		t.Fatalf("group with a refusal = %v, want errGroupRefused", err)
	}
	var result sessioncmd.GroupResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if result.Failed != 1 || len(result.Sessions) != 2 || !result.Sessions[0].Moved || result.Sessions[1].Error == "" {
		t.Fatalf("result = %+v, want one moved and one refused", result)
	}
}
