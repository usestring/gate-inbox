package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/priority"
)

func TestPriorityScaleDefaultsToOneRaisedOneLowered(t *testing.T) {
	m := buildModel(t)
	if got := m.scale(); got != priority.DefaultScale {
		t.Fatalf("fresh board scale = %+v, want %+v", got, priority.DefaultScale)
	}
	if got := storedPriorityScale(m.store); got != "+1/-1" {
		t.Fatalf("stored default = %q, want +1/-1", got)
	}
	if got := m.scale().Tiers(); len(got) != 2 || got[0] != priority.High || got[1] != priority.Low {
		t.Fatalf("fresh board tiers = %v, want [high low]", got)
	}
}

// A scale stored before the default narrowed keeps working: nothing
// migrates it to the new default.
func TestPriorityScaleStoredTwoRaisedStillHonoured(t *testing.T) {
	m := buildModel(t)
	if err := m.store.SetSetting(priorityScaleSetting, "+2/-1"); err != nil {
		t.Fatal(err)
	}
	if got := storedPriorityScale(m.store); got != "+2/-1" {
		t.Fatalf("stored +2/-1 read as %q", got)
	}
	if got := parsePriorityScale(storedPriorityScale(m.store)); got != (priority.Scale{Raised: 2, Lowered: 1}) {
		t.Fatalf("stored +2/-1 parsed as %+v", got)
	}
}

func TestPriorityScaleSettingRoundTripsAndFailsSafe(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	m.settings.field = settingsFieldPriorityScale
	m.applyCmd(t, m.cycleSetting(1))
	if m.settings.priorityScale != "+1/-2" {
		t.Fatalf("one step from +1/-1 landed on %q, want +1/-2", m.settings.priorityScale)
	}
	if _, cmd := m.saveAndCloseSettings(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if got := m.scale(); got != (priority.Scale{Raised: 1, Lowered: 2}) {
		t.Fatalf("saved scale = %+v", got)
	}
	if got := storedPriorityScale(m.store); got != "+1/-2" {
		t.Fatalf("stored %q, want +1/-2", got)
	}
	for _, bad := range []string{"+4/-1", "+0/-1", "2/1", "lots"} {
		if err := m.store.SetSetting(priorityScaleSetting, bad); err != nil {
			t.Fatal(err)
		}
		if got := storedPriorityScale(m.store); got != "+1/-1" {
			t.Errorf("stored %q read as %q, want the default +1/-1", bad, got)
		}
	}
}

func TestPriorityScaleModesCoverEveryCombination(t *testing.T) {
	if len(priorityScaleModes) != 3*4 {
		t.Fatalf("modes = %v", priorityScaleModes)
	}
	for _, mode := range priorityScaleModes {
		if normalizePriorityScale(mode) != mode {
			t.Fatalf("mode %q does not round-trip", mode)
		}
	}
}

// The key cycles only the chosen tiers, and a tier stored past the scale
// paints and sorts as its edge.
func TestPriorityKeyCyclesTheConfiguredScale(t *testing.T) {
	m := buildModel(t)
	m.priorityScale = "+2/-1"
	tier := priority.Unset
	var seen []priority.Tier
	for range 4 {
		tier = m.scale().Next(tier)
		seen = append(seen, tier)
	}
	want := []priority.Tier{priority.High, priority.Medium, priority.Low, priority.Unset}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("cycle = %v, want %v", seen, want)
		}
	}
	m.priorityScale = "+3/-3"
	if got := m.scale().Next(priority.Unset); got != priority.Urgent {
		t.Fatalf("+3/-3 starts at %q, want urgent", got)
	}
	if got := priorityLegend(priority.Scale{Raised: 2, Lowered: 1}, priority.Urgent); got != "priority medium" {
		t.Fatalf("legend from a stored urgent on +2/-1 = %q", got)
	}
	if got := priorityLegend(priority.DefaultScale, priority.Medium); got != "priority low" {
		t.Fatalf("legend from a stored medium on +1/-1 = %q, want priority low", got)
	}
	m.priorityScale = "+1/-1"
	tier = priority.Unset
	seen = nil
	for range 3 {
		tier = m.scale().Next(tier)
		seen = append(seen, tier)
	}
	if want := []priority.Tier{priority.High, priority.Low, priority.Unset}; seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] {
		t.Fatalf("+1/-1 cycle = %v, want %v", seen, want)
	}
}
