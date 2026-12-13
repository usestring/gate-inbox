package sessionhooks

import (
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// Every launch carries the row's workload, with the board's session id as
// the run, and an untracked one withholds both so it never inherits the
// launching process's.
func TestEnvCarriesTheSessionsWorkload(t *testing.T) {
	env, err := Env(nil, store.Session{ID: "abcd1234", TrackUsageAs: "fixer"}, extension.LaunchSpawn, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env[trackusage.Env] != "fixer" || env[trackusage.RunEnv] != "abcd1234" {
		t.Errorf("tracked env = %v", env)
	}
	env, err = Env(nil, store.Session{ID: "abcd1234"}, extension.LaunchRelaunch, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env[trackusage.Env] != tmux.Withheld || env[trackusage.RunEnv] != tmux.Withheld {
		t.Errorf("untracked env = %v, want both withheld", env)
	}
}
