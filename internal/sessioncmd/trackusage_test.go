package sessioncmd

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/trackusage"
)

func stringPtr(s string) *string { return &s }

// A session is tracked only under a workload its launch declared or the
// session that launched it carries; an empty one drops the inherited value,
// and a name the proxy would refuse fails the launch.
func TestCreateTracksUsageOnlyAsDeclared(t *testing.T) {
	h := newSessionHarness(t)
	parent, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "parent", Tool: "echoer", TrackUsageAs: stringPtr("  Raf-Every-6h ")})
	if err != nil {
		t.Fatalf("Create parent: %v", err)
	}
	if parent.TrackUsageAs != "raf-every-6h" || !strings.Contains(FormatSession(parent), "tracked: raf-every-6h") {
		t.Fatalf("parent = %q, line %q", parent.TrackUsageAs, FormatSession(parent))
	}
	if row, err := h.store.Get(parent.ID); err != nil || row.TrackUsageAs != "raf-every-6h" {
		t.Fatalf("stored %q, %v", row.TrackUsageAs, err)
	}
	for _, tc := range []struct {
		name  string
		asked *string
		want  string
	}{
		{"inherits", nil, "raf-every-6h"},
		{"drops", stringPtr(""), ""},
		{"names its own", stringPtr("review-pr"), "review-pr"},
	} {
		child, err := h.sessions.Create(parent.ID, CreateSessionOptions{Name: "child-" + tc.name, TrackUsageAs: tc.asked})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if row, err := h.store.Get(child.ID); err != nil || row.TrackUsageAs != tc.want {
			t.Errorf("%s: child tracked as %q, %v; want %q", tc.name, row.TrackUsageAs, err, tc.want)
		}
	}
	// An untracked caller passes nothing on, whatever its name says.
	plain, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "raf-every-6h", Tool: "echoer"})
	if err != nil || plain.TrackUsageAs != "" {
		t.Fatalf("an untracked spawn = %q, %v; nothing is derived from the name", plain.TrackUsageAs, err)
	}
	for _, bad := range []string{"gh-x", "name@host", "unset", "has space"} {
		if _, err := h.sessions.Create(parent.ID, CreateSessionOptions{Name: "bad", TrackUsageAs: stringPtr(bad)}); err == nil || !strings.Contains(err.Error(), trackusage.Rule) {
			t.Errorf("track_usage_as %q: %v, want refused with the rule", bad, err)
		}
	}
}

// A spawn from outside any session has no caller row and carries the
// workload of the process that launches it.
func TestAnOperatorSpawnCarriesTheProcessWorkload(t *testing.T) {
	h := newSessionHarness(t)
	nest := false
	t.Setenv(trackusage.Env, "nightly")
	created, err := h.sessions.Create("", CreateSessionOptions{Name: "own", Tool: "echoer", Nest: &nest, Directory: t.TempDir()})
	if err != nil || created.TrackUsageAs != "nightly" {
		t.Fatalf("operator spawn = %q, %v; want nightly", created.TrackUsageAs, err)
	}
	t.Setenv(trackusage.Env, "gh-x")
	if _, err := h.sessions.Create("", CreateSessionOptions{Name: "bad", Tool: "echoer", Nest: &nest, Directory: t.TempDir()}); err == nil || !strings.Contains(err.Error(), trackusage.Env) {
		t.Fatalf("a bad inherited workload: %v, want refused naming %s", err, trackusage.Env)
	}
}

// A worker's launch request carries no workload, so a spawn that would
// inherit one starts here.
func TestATrackedSpawnIsNotPlacedOnAWorker(t *testing.T) {
	h := newSessionHarness(t)
	parent, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "parent", Tool: "echoer", TrackUsageAs: stringPtr("fixer")})
	if err != nil {
		t.Fatal(err)
	}
	if plan, err := h.sessions.PlanRemoteSpawn(parent.ID, CreateSessionOptions{}); err != nil || plan.Local == "" {
		t.Fatalf("plan = %+v, %v; want it kept here", plan, err)
	}
	if plan, err := h.sessions.PlanRemoteSpawn(parent.ID, CreateSessionOptions{TrackUsageAs: stringPtr("")}); err != nil || plan.Local != "" {
		t.Fatalf("an untracked spawn's plan = %+v, %v; want it placeable", plan, err)
	}
}
