package ui

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
)

// Accounts rank by what their fullest window has left; accounts with no
// reading follow, and spent accounts go last.
func TestRankAccountsPutsTheMostQuotaLeftFirst(t *testing.T) {
	names := []string{"SPENT1", "UNREAD2", "BUSY3", "IDLE4", "HALF5"}
	advice := map[string]extension.AccountState{
		"SPENT1": {Spent: true, Until: time.Now().Add(time.Hour)},
		"BUSY3":  {Windows: []extension.UsageWindow{{Name: "five_hour", Used: 10}, {Name: "seven_day", Used: 90}}},
		"IDLE4":  {Windows: []extension.UsageWindow{{Name: "five_hour", Used: 5}}},
		"HALF5":  {Windows: []extension.UsageWindow{{Name: "five_hour", Used: 50}}},
	}
	rankAccounts(names, advice)
	want := []string{"IDLE4", "HALF5", "BUSY3", "UNREAD2", "SPENT1"}
	if !slices.Equal(names, want) {
		t.Fatalf("ranked %v, want %v", names, want)
	}
	if got := describeAccountUsage(advice["BUSY3"], true); got != "10% left · five_hour 10% · seven_day 90%" {
		t.Fatalf("usage reads %q", got)
	}
}

// The new-session box offers the CLI's named accounts, ranked with their
// usage shown, and enter launches on the one picked.
func TestTheNewSessionBoxLaunchesOnAPickedAccount(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "sample-repo"))
	withAccountTools(m)
	advisor := &accountstest.Advisor{Advice: extension.Advice{Accounts: map[string]extension.AccountState{
		"ALICE1": {Windows: []extension.UsageWindow{{Name: "five_hour", Used: 80}}},
		"BOB2":   {Windows: []extension.UsageWindow{{Name: "five_hour", Used: 20}}},
	}}}
	t.Cleanup(accounts.UseChooser(advisor.Resolve))

	m.openAgentPick()
	m.setAgentPick("claude")
	if !m.pickShowsAccount() {
		t.Fatal("the box draws no account row for a CLI with accounts")
	}
	cmd := m.pickAccountsCmd()
	if cmd == nil {
		t.Fatal("the box did not list the CLI's accounts")
	}
	m.update(cmd())
	if want := []string{"BOB2", "ALICE1"}; !slices.Equal(m.agentPick.accounts, want) {
		t.Fatalf("accounts %v, want %v ranked by quota left", m.agentPick.accounts, want)
	}

	for m.agentPick.focus != pickFocusAccount {
		m.handleAgentPickKey(tea.KeyPressMsg{Code: tea.KeyTab})
	}
	m.handleAgentPickKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if got := m.pickAccount(); got != "BOB2" {
		t.Fatalf("one step right picks %q, want BOB2", got)
	}
	view := ansi.Strip(m.viewPickAccount(80))
	if !strings.Contains(view, "1. BOB2  80% left") || !strings.Contains(view, "2. ALICE1  20% left") {
		t.Fatalf("the account row does not rank the accounts with their usage:\n%s", view)
	}

	_, spawn := m.handleAgentPickKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.applyCmd(t, spawn)
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 || rows[0].Account != "BOB2" {
		t.Fatalf("launched %+v, want one claude session on BOB2 (error %q)", rows, m.errBar.text)
	}
}
