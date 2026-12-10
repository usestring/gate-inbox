package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/pigate"
	"github.com/usestring/gate-inbox/internal/store"
)

func addPiProposal(t *testing.T, m *Model, p store.PiGateProposal) int64 {
	t.Helper()
	p.Status = store.PiProposalWaiting
	p.Blocks = 3
	p.At = m.now()
	id, err := m.store.AddPiGateProposal(p)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func piProposalStatus(t *testing.T, m *Model, id int64) string {
	t.Helper()
	rows, err := m.store.PiGateProposals()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rows {
		if p.ID == id {
			return p.Status
		}
	}
	t.Fatalf("no proposal #%d", id)
	return ""
}

// The Classifier card lists the Pi gate's proposals; the user approves or
// rejects each one there, and an approval runs the gate's check again, so a
// fix that no longer passes it is refused, not applied.
func TestPiGateProposalsAreDecidedOnTheClassifierCard(t *testing.T) {
	m := buildModel(t)
	openJevSettings(t, m)
	if view := ansi.Strip(m.viewJevSettings()); !strings.Contains(view, "Pi gate proposals") || !strings.Contains(view, "trial off") {
		t.Fatalf("with the trial off and nothing proposed the card shows:\n%s", view)
	}

	// Stored as waiting directly: this one is what the check would refuse
	// (it opens `git config --global core.hooksPath …`), standing for a fix
	// that passed when proposed and no longer does.
	unsafe := addPiProposal(t, m, store.PiGateProposal{Shape: "Bash git config --global <arg> <arg>",
		Kind: pigate.FixDangerPrecision, Rules: []string{"Bash(git config --global:*)"}, Danger: "a change to the global git configuration"})
	rebase := addPiProposal(t, m, store.PiGateProposal{Shape: "Bash git rebase origin/main",
		Kind: pigate.FixAllowRule, Rules: []string{"Bash(git rebase origin/main)"}, Reason: "Rebases the local branch only.",
		CheckNote: "checked against 195 calls that must stay blocked: none would run", Model: "openai/gpt-6-luna", CostUSD: 0.0006})
	push := addPiProposal(t, m, store.PiGateProposal{Shape: "Bash git push -u origin <arg>", Kind: pigate.FixKeepBlocking})

	m.settings.jevCursor = jevRowPiProposals
	m.handleSettingsKey(key("esc"))
	openJevSettings(t, m)
	m.settings.jevCursor = jevRowPiProposals
	if view := ansi.Strip(m.viewJevSettings()); !strings.Contains(view, "3 waiting") {
		t.Fatalf("the card does not count the waiting proposals:\n%s", view)
	}
	m.handleSettingsKey(key("enter"))
	if !m.settings.piProposals.open {
		t.Fatal("enter on the proposals row did not open them")
	}
	view := ansi.Strip(m.viewJevSettings())
	for _, want := range []string{"Bash(git rebase origin/main)", "Rebases the local branch only.", "$0.000600", "keep blocking", "a approve"} {
		if !strings.Contains(view, want) {
			t.Fatalf("the list does not show %q:\n%s", want, view)
		}
	}

	at := func(id int64) {
		t.Helper()
		for i, p := range m.settings.piProposals.rows {
			if p.ID == id {
				m.settings.piProposals.cursor = i
				return
			}
		}
		t.Fatalf("#%d is not listed", id)
	}
	// A decision comes back to the loop once it has landed, and the card is
	// read again then.
	decide := func(k string) {
		t.Helper()
		_, cmd := m.handleSettingsKey(key(k))
		runCmd(t, m, cmd)
	}
	at(unsafe)
	decide("a")
	if got := piProposalStatus(t, m, unsafe); got != store.PiProposalRefused {
		t.Fatalf("an approval the check no longer passes left it %s", got)
	}
	if !strings.Contains(m.errBar.text, "not approved") {
		t.Fatalf("error bar %q", m.errBar.text)
	}
	at(rebase)
	decide("a")
	if got := piProposalStatus(t, m, rebase); got != store.PiProposalApproved {
		t.Fatalf("approving a passing fix left it %s (%s)", got, m.errBar.text)
	}
	at(push)
	decide("r")
	if got := piProposalStatus(t, m, push); got != store.PiProposalRejected {
		t.Fatalf("rejecting left it %s", got)
	}

	// Decided ones leave the list; the refused one stays, to read, with no
	// way to approve it from here.
	if len(m.settings.piProposals.rows) != 1 || m.settings.piProposals.waiting != 0 {
		t.Fatalf("rows %+v, %d waiting", m.settings.piProposals.rows, m.settings.piProposals.waiting)
	}
	m.settings.piProposals.cursor = 0
	decide("a")
	if got := piProposalStatus(t, m, unsafe); got != store.PiProposalRefused {
		t.Fatalf("a refused proposal was approved: %s", got)
	}
	if view := ansi.Strip(m.viewJevSettings()); strings.Contains(view, "a approve") || !strings.Contains(view, "checked again on approval") {
		t.Fatalf("a refused proposal offers approval or hides why:\n%s", view)
	}
	m.handleSettingsKey(key("esc"))
	if m.settings.piProposals.open || !m.settings.jevPanel {
		t.Fatal("esc did not go back to the Classifier card")
	}
}
