package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// seedSpawnedChild files one agent child under parentID with no pane of its
// own, so the row reads dead: the archive dialog offers it as a child the
// parent would take with it, and the restart dialog offers it as one it would
// bring back.
func seedSpawnedChild(t *testing.T, m *Model, parentID, name string) store.Session {
	t.Helper()
	sess := store.Session{
		ID: name, Name: name, Tool: "claude", Cwd: t.TempDir(),
		ParentID: parentID, SpawnedBy: parentID,
		Status: status.Dead, CreatedAt: time.Now(), LastStatusAt: time.Now(),
	}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatalf("CreateSession %s: %v", name, err)
	}
	return sess
}

// The kill card's foot used to read "k spawned": a noun, on the key that
// decides whether a parent's agents outlive it. Pressing it toward the state
// the dialog is already in (they are being taken) says nothing about which
// way the key moves, so the foot names the outcome instead -- and names the
// other one once k has been pressed.
func TestKillCardFootNamesWhatKDoesToItsChildren(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "parent", t.TempDir(), "")
	parent := m.sessionRows()[0]
	seedSpawnedChild(t, m, parent.ID, "kid")
	m.selectSessionRow(t, "parent")

	if _, _ = m.archiveSelected(); m.mode != modeConfirmDelete {
		t.Fatalf("archiveSelected should open the kill card, mode = %v, err = %q", m.mode, m.errBar.text)
	}
	if m.confirm.keepChildren {
		t.Fatal("the child should start out coming along, which is the old behaviour")
	}
	frame := ansi.Strip(m.frame())
	if !strings.Contains(frame, "k leave it running") {
		t.Fatalf("the foot does not say what k does to the child:\n%s", frame)
	}
	if strings.Contains(frame, "k spawned") {
		t.Fatalf("the foot still labels the key with the noun:\n%s", frame)
	}

	m.handleConfirmKey(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if !m.confirm.keepChildren {
		t.Fatal("k should have turned the child off")
	}
	if frame := ansi.Strip(m.frame()); !strings.Contains(frame, "k take it too") {
		t.Fatalf("the foot does not offer to take the child along after k:\n%s", frame)
	}
}

// A restart's children are the dead ones it would bring back, so the foot
// has to say that rather than name a spawn: "leave it alive" would be a
// promise about a row that is already dead.
func TestRestartCardFootNamesWhatKDoesToItsDeadChildren(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "parent", t.TempDir(), "")
	parent := m.sessionRows()[0]
	seedSpawnedChild(t, m, parent.ID, "kid")
	m.selectSessionRow(t, "parent")

	if _, _ = m.reviveSelected(); m.mode != modeConfirmDelete {
		t.Fatalf("v on a live parent should open the restart card, mode = %v, err = %q", m.mode, m.errBar.text)
	}
	if !m.confirm.keepChildren {
		t.Fatal("the dead child should start out left alone")
	}
	frame := ansi.Strip(m.frame())
	if !strings.Contains(frame, "k bring it back too") {
		t.Fatalf("the foot does not say what k does to the dead child:\n%s", frame)
	}

	m.handleConfirmKey(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if m.confirm.keepChildren {
		t.Fatal("k should have turned the child on")
	}
	if frame := ansi.Strip(m.frame()); !strings.Contains(frame, "k leave it as it is") {
		t.Fatalf("the foot does not offer to leave the dead child alone after k:\n%s", frame)
	}
}
