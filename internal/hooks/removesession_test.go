package hooks

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveSessionDeletesOnlyThatSessionsFiles(t *testing.T) {
	m := NewManager(t.TempDir())
	if err := os.MkdirAll(m.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := []string{"abcd1234.status", "abcd1234.ask.json", "abcd1234.name"}
	theirs := []string{"abcd9999.status", "abcd12345.status", "notes.txt"}
	for _, name := range append(append([]string{}, mine...), theirs...) {
		if err := os.WriteFile(filepath.Join(m.Dir(), name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RemoveSession("abcd1234"); err != nil {
		t.Fatal(err)
	}
	for _, name := range mine {
		if _, err := os.Stat(filepath.Join(m.Dir(), name)); !os.IsNotExist(err) {
			t.Errorf("%s survived", name)
		}
	}
	for _, name := range theirs {
		if _, err := os.Stat(filepath.Join(m.Dir(), name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
	if err := m.RemoveSession(""); err != nil {
		t.Fatal(err)
	}
	if err := NewManager(filepath.Join(t.TempDir(), "absent")).RemoveSession("abcd1234"); err != nil {
		t.Fatalf("a missing directory: %v", err)
	}
}
