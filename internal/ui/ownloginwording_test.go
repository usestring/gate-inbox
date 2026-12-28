package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/store"
)

// These set the process's account chooser, so none of them is parallel.

// A new session named onto a spent account goes to the chooser's pick, and
// the status line names that account, not the CLI's own login.
func TestTheBoardsSpawnOffASpentAccountNamesWhereItWent(t *testing.T) {
	m := buildModel(t)
	withAccountTools(m)
	advisor := &accountstest.Advisor{
		Chooser: accountstest.Chooser{Account: "alice1"},
		Advice:  extension.Advice{Accounts: map[string]extension.AccountState{"BOB2": {Spent: true, Until: time.Now().Add(3 * time.Hour), Reason: "at its weekly limit"}}},
	}
	t.Cleanup(accounts.UseChooser(advisor.Resolve))
	if _, err := m.spawnSessionWith("claude", "", "", "redirected", t.TempDir(), "", "", false, "", nil, skipPermissions{}, "bob2", ""); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if !strings.Contains(m.errBar.text, "launched on ALICE1 instead") || strings.Contains(m.errBar.text, "own login") {
		t.Fatalf("errBar = %q", m.errBar.text)
	}
}

// A new session whose chosen account cannot be used still says it went to
// the CLI's own login.
func TestTheBoardsSpawnFallingBackSaysOwnLogin(t *testing.T) {
	m := buildModel(t)
	accountRecipe(m, "case {secret} in *CAROL3) echo 'no credential' >&2; exit 1;; *) echo sk-test;; esac")
	t.Cleanup(accounts.UseChooser((&accountstest.Chooser{Account: "carol3"}).Resolve))
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	if _, err := m.spawnSessionWith("claude", "", "", "fell-back", t.TempDir(), "", "", false, "", nil, skipPermissions{}, "", ""); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if !strings.Contains(m.errBar.text, "account CAROL3 is unavailable") || !strings.HasSuffix(m.errBar.text, "; launched on the CLI's own login") {
		t.Fatalf("errBar = %q", m.errBar.text)
	}
}
