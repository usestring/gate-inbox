package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// The first command on a new machine reads the config before anything has
// made the config directory.
func TestConfigLoadsBeforeItsDirectoryExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Application Support", "gate-inbox")
	t.Cleanup(func() { config.ForgetSource(dir) })
	if _, err := config.LoadDir(dir); err != nil {
		t.Fatalf("load config with no directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err != nil {
		t.Fatalf("the store was not created: %v", err)
	}
}
