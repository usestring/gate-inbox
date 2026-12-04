package sessioncmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// A respawn gets a child past its add-directory dialog only when the spawn
// would open in that directory. A fresh clone of another repository, which
// the CLI has never trusted, is diverted to the caller's launch directory, so
// a respawn there shows the same dialog again.
func TestRespawnOpensInOnlyWhereTheSpawnWouldNotBeDiverted(t *testing.T) {
	caller := t.TempDir()
	gitInit(t, caller)
	inside := filepath.Join(caller, "packages", "api")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	clone := t.TempDir()
	gitInit(t, clone)
	trusted := t.TempDir()
	gitInit(t, trusted)
	prev := trustedByCLI
	t.Cleanup(func() { trustedByCLI = prev })
	trustedByCLI = func(store, dir string) bool { return store == "claude" && dir == trusted }
	tool := config.Tool{TrustStore: "claude"}

	for _, tc := range []struct {
		name             string
		dir              string
		opens, wantKnown bool
	}{
		{"inside the caller's repository", inside, true, true},
		{"an untrusted clone of another repository", clone, false, true},
		{"a directory the CLI trusts", trusted, true, true},
		// A path cut short where the pane wrapped it names no directory, so
		// the spawn cannot be judged either way.
		{"a directory that does not exist", filepath.Join(clone, "gone"), false, false},
	} {
		if opens, known := RespawnOpensIn(tool, caller, tc.dir, false); opens != tc.opens || known != tc.wantKnown {
			t.Errorf("%s: RespawnOpensIn = %v, %v, want %v, %v", tc.name, opens, known, tc.opens, tc.wantKnown)
		}
	}
	if opens, _ := RespawnOpensIn(config.Tool{LaunchInPlace: true}, caller, clone, false); !opens {
		t.Errorf("a launch_in_place tool was diverted from %q", clone)
	}
}
