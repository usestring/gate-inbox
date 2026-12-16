package mcprelay

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/store"
)

// A board about to migrate tells a relay's worker, which uses the database,
// from the relay in front of it, which never does, by this variable.
func TestTheStoreKnowsTheWorkerVariable(t *testing.T) {
	if store.RelayWorkerEnv != WorkerEnv {
		t.Fatalf("store.RelayWorkerEnv = %q, want mcprelay.WorkerEnv %q", store.RelayWorkerEnv, WorkerEnv)
	}
}
