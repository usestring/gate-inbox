package hooks

import (
	"os"
	"testing"
)

// A status line goes into the session's own file and comes out again, a
// second identical write changes nothing, and a file left with nothing else
// in it is removed.
func TestSetSessionStatusLineRoundTrip(t *testing.T) {
	m := NewManager(t.TempDir())
	const id = "abcd1234"
	path := m.SessionSettingsPath(id)
	if err := m.SetSessionStatusLine(id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("no status line made a file: %v", err)
	}
	if err := m.SetSessionStatusLine(id, "one"); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetSessionStatusLine(id, "one"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("an unchanged status line rewrote the file")
	}
	if err := m.SetSessionStatusLine(id, "two"); err != nil {
		t.Fatal(err)
	}
	settings, err := m.readSessionSettings(id)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := settings[statusLineKey].(map[string]any)
	if line["type"] != "command" || line["command"] != "two" {
		t.Fatalf("statusLine = %v", settings[statusLineKey])
	}
	if err := m.SetSessionCompactWindow(id, 300000); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSessionStatusLine(id, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := m.SessionCompactWindow(id); err != nil || got != 300000 {
		t.Fatalf("dropping the status line dropped the window: %d, %v", got, err)
	}
	if err := m.SetSessionCompactWindow(id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an empty session file was kept: %v", err)
	}
}
