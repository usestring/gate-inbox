package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
)

// BenchmarkSyncCompactWindows is one pass's compact-window sync on a board the
// size of the heaviest measured: 473 unarchived claude sessions, each with a
// settings file of its own (about 1.2 KB, grants included) and a launch stamp,
// none of them changing. Every pass used to read and decode all 946 files.
func BenchmarkSyncCompactWindows(b *testing.B) {
	dir := b.TempDir()
	p := &poller{hooks: hooks.NewManager(dir), compactTools: compactWindowTools(10 * time.Minute)}
	sessions := make([]store.Session, 473)
	for i := range sessions {
		sessions[i] = store.Session{ID: fmt.Sprintf("%08x", 0x10000000+i), Tool: "claude", Priority: priority.High}
	}
	p.syncCompactWindows(sessions, nil)
	allow := make([]string, 24)
	for i := range allow {
		allow[i] = fmt.Sprintf("Bash(some-command-prefix-%d:*)", i)
	}
	old := time.Now().Add(-time.Hour)
	for _, sess := range sessions {
		path := p.hooks.SessionSettingsPath(sess.ID)
		raw, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		settings := map[string]any{}
		if err := json.Unmarshal(raw, &settings); err != nil {
			b.Fatal(err)
		}
		settings["permissions"] = map[string]any{"allow": allow}
		body, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			b.Fatal(err)
		}
		stamp := filepath.Join(p.hooks.Dir(), "compact-launched."+sess.ID)
		for file, content := range map[string][]byte{path: body, stamp: []byte("300000")} {
			if err := os.WriteFile(file, content, 0o644); err != nil {
				b.Fatal(err)
			}
			if err := os.Chtimes(file, old, old); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		p.syncCompactWindows(sessions, nil)
	}
}
