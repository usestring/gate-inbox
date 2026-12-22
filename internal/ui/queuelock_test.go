package ui

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"github.com/usestring/gate-inbox/internal/launchpace"
)

// holdQueueLock takes the relaunch queue's lock in dir the way another
// process looking at the queue would, until release.
func holdQueueLock(t *testing.T, dir string) (release func()) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(dir, launchpace.FileName+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open queue lock: %v", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		t.Fatalf("lock queue: %v", err)
	}
	var once sync.Once
	release = func() { once.Do(func() { file.Close() }) }
	t.Cleanup(release)
	return release
}
