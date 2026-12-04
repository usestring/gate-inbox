package hooks

import (
	"os"
	"testing"
)

// Consent goes into the session's own file and comes out again, and a file
// left with nothing else in it is removed so the session returns to the
// shared one. Setting it twice writes nothing new.
func TestSetSessionSkipConsentRoundTrip(t *testing.T) {
	m := NewManager(t.TempDir())
	const id = "abcd1234"
	path := m.SessionSettingsPath(id)
	if err := m.SetSessionSkipConsent(id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("consent off made a file: %v", err)
	}
	if err := m.SetSessionSkipConsent(id, true); err != nil {
		t.Fatal(err)
	}
	settings, err := m.readSessionSettings(id)
	if err != nil || !skipConsent(settings) {
		t.Fatalf("consent on: %v, %v", settings, err)
	}
	if err := m.SetSessionCompactWindow(id, 300000); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSessionSkipConsent(id, false); err != nil {
		t.Fatal(err)
	}
	settings, err = m.readSessionSettings(id)
	if err != nil || skipConsent(settings) || compactWindow(settings) != 300000 {
		t.Fatalf("consent off kept the window? %v, %v", settings, err)
	}
	if err := m.SetSessionCompactWindow(id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an empty session file was kept: %v", err)
	}
}
