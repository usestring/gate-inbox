package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
)

// benchBoard is a store holding the full compat fixture's settings, as a
// board that imported a hand-kept config.toml does.
func benchBoard(b *testing.B) (string, *Store) {
	b.Helper()
	dir := b.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "..", "compat", "testdata", "input", "config-full.toml"))
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), data, 0o644); err != nil {
		b.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		config.ForgetSource(dir)
		st.Close()
	})
	if _, ok, err := st.ImportConfigDir(dir, time.Now()); err != nil || !ok {
		b.Fatalf("import: %v %v", ok, err)
	}
	return dir, st
}

// The board's load: one revision read and a copy of the config resolved at
// that revision.
func BenchmarkConfigLoadDirCached(b *testing.B) {
	dir, _ := benchBoard(b)
	if _, err := config.LoadDir(dir); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := config.LoadDir(dir); err != nil {
			b.Fatal(err)
		}
	}
}

// A load after a change: the overrides read again and resolved.
func BenchmarkConfigLoadDirAfterAChange(b *testing.B) {
	dir, st := benchBoard(b)
	editors := []string{"vi", "nvim"}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		b.StopTimer()
		i++
		if _, err := st.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": editors[i%2]}), nil); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := config.LoadDir(dir); err != nil {
			b.Fatal(err)
		}
	}
}

// A process's first load: the store opened, then the overrides read and
// resolved.
func BenchmarkConfigLoadDirFirstInAProcess(b *testing.B) {
	dir, _ := benchBoard(b)
	editors := []string{"vi", "nvim"}
	writer, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer writer.Close()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		b.StopTimer()
		config.ForgetSource(dir)
		migrated.Clear()
		i++
		if _, err := writer.ChangeConfig(ConfigSourceSet, set(map[string]any{"editor": editors[i%2]}), nil); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := config.LoadDir(dir); err != nil {
			b.Fatal(err)
		}
	}
}
