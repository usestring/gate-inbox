package ui

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// accountRecipe points the claude tool at a secret store answering with
// command, for the session's account checks.
func accountRecipe(m *Model, command string) {
	withAccountTools(m)
	claude := m.cfg.Tools["claude"]
	claude.AccountCommand = command
	m.cfg.Tools["claude"] = claude
}

// The board's own revive goes through the same check unpark does: a row
// whose account's secret was disabled comes back on the chooser's pick,
// written to the row, and the status line says so.
func TestTheBoardsReviveMovesOffAnUnavailableAccount(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "lane-lead", t.TempDir(), "")
	sess := m.sessionRows()[0]
	if sess.Tool != "claude" {
		t.Skipf("the first tool is %s, not claude", sess.Tool)
	}
	accountRecipe(m, "case {secret} in *CAROL3) echo 'ERROR: (gcloud.secrets.versions.access) FAILED_PRECONDITION: Secret Version [projects/1/secrets/{secret}/versions/2] is in DISABLED state.' >&2; exit 1;; *) echo sk-test;; esac")
	chooser := &accountstest.Chooser{Account: "BOB2"}
	t.Cleanup(accounts.UseChooser(chooser.Resolve))
	if err := m.store.SetAccount(sess.ID, "CAROL3"); err != nil {
		t.Fatal(err)
	}
	if err := m.tmux.Kill(sess.ID); err != nil {
		t.Fatal(err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "lane-lead")
	m.reviveSelected()
	if !m.tmux.Exists(sess.ID) {
		t.Fatalf("not revived: %q", m.errBar.text)
	}
	if row, err := m.store.Get(sess.ID); err != nil || row.Account != "BOB2" {
		t.Fatalf("row account = %q (%v)", row.Account, err)
	}
	if !strings.Contains(m.errBar.text, "account CAROL3 is unavailable; relaunched on BOB2") {
		t.Fatalf("errBar = %q", m.errBar.text)
	}
}

// A restart settles the account before it ends the agent, so a store that
// refuses every read (the operator's access, not the account) leaves the
// running agent alone instead of killing it and failing the launch.
func TestTheBoardsRestartKeepsTheAgentWhenTheAccountCannotBeUsed(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "lane-lead", t.TempDir(), "")
	sess := m.sessionRows()[0]
	if sess.Tool != "claude" {
		t.Skipf("the first tool is %s, not claude", sess.Tool)
	}
	accountRecipe(m, `echo "ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource '{secret}'" >&2; exit 1`)
	chooser := &accountstest.Chooser{Account: "BOB2"}
	t.Cleanup(accounts.UseChooser(chooser.Resolve))
	if err := m.store.SetAccount(sess.ID, "CAROL3"); err != nil {
		t.Fatal(err)
	}
	sess.Account = "CAROL3"
	err := m.restartSession(sess)
	if err == nil || !strings.Contains(err.Error(), "every other account tried") {
		t.Fatalf("restart err = %v", err)
	}
	if !m.tmux.Exists(sess.ID) {
		t.Fatal("restart killed the agent before finding no account to launch on")
	}
	if row, err := m.store.Get(sess.ID); err != nil || row.Account != "CAROL3" {
		t.Fatalf("row account = %q (%v)", row.Account, err)
	}
}

// A row naming an account its CLI no longer takes (the config dropped the
// CLI's account settings) relaunches where a new launch would go: on the
// default provider when one takes it, else on the own login. The stale
// account leaves the row either way.
func TestPrepareRelaunchMovesAStaleAccountToWhereANewLaunchGoes(t *testing.T) {
	for _, tc := range []struct {
		name, chooser, want string
	}{
		{"with a default provider", "glm", "glm"},
		{"with no default provider", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			createSession(t, m, "lane-lead", t.TempDir(), "")
			sess := m.sessionRows()[0]
			if sess.Tool != "claude" {
				t.Skipf("the first tool is %s, not claude", sess.Tool)
			}
			// The default is set only now, after the session launched on
			// the own login, as a config edit would set it.
			m.cfg.Providers = map[string]config.Provider{
				"glm": {Wire: "anthropic", BaseURL: "https://glm.example"},
			}
			asked := 0
			t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
				return previewChooser{preview: tc.chooser, asked: &asked}, nil
			}))
			if m.cfg.Tools["claude"].AccountEnv != "" {
				t.Fatal("the claude tool takes accounts; the account would not be stale")
			}
			if err := m.store.SetAccount(sess.ID, "POOL1"); err != nil {
				t.Fatal(err)
			}
			sess.Account = "POOL1"
			got, _, err := m.prepareRelaunch(sess)
			if err != nil {
				t.Fatalf("prepareRelaunch: %v", err)
			}
			if got.Provider != tc.want || got.Account != "" {
				t.Fatalf("relaunch on provider %q account %q; want provider %q and no account", got.Provider, got.Account, tc.want)
			}
			row, err := m.store.Get(sess.ID)
			if err != nil || row.Provider != tc.want || row.Account != "" {
				t.Fatalf("the row is on provider %q account %q, %v; want %q and no account", row.Provider, row.Account, err, tc.want)
			}
		})
	}
}

// A board relaunch of a row whose account's credential command exits 1
// does not fail: with no account to pick, the session goes to the default
// provider, the move saved to the row with its conversation kept, and the
// status line gets a one-line note rather than an error.
func TestPrepareRelaunchMovesOffAFailingCredentialOntoTheDefaultProvider(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "lane-lead", t.TempDir(), "")
	sess := m.sessionRows()[0]
	if sess.Tool != "claude" {
		t.Skipf("the first tool is %s, not claude", sess.Tool)
	}
	accountRecipe(m, "echo 'helper: no credential for {secret}' >&2; exit 1")
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	m.cfg.Providers = map[string]config.Provider{
		"glm": {Wire: "anthropic", BaseURL: "https://glm.example"},
	}
	asked := 0
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return previewChooser{preview: "glm", asked: &asked}, nil
	}))
	if err := m.store.SetAccount(sess.ID, "CAROL3"); err != nil {
		t.Fatal(err)
	}
	sess.Account = "CAROL3"
	before, err := m.store.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := m.prepareRelaunch(sess)
	if err != nil {
		t.Fatalf("prepareRelaunch: %v", err)
	}
	if got.Provider != "glm" || got.Account != "" {
		t.Fatalf("relaunch on provider %q account %q; want glm and no account", got.Provider, got.Account)
	}
	row, err := m.store.Get(sess.ID)
	if err != nil || row.Provider != "glm" || row.Account != "" || row.AgentSessionID != before.AgentSessionID {
		t.Fatalf("row on provider %q account %q conversation %q (was %q), %v", row.Provider, row.Account, row.AgentSessionID, before.AgentSessionID, err)
	}
	note := m.relaunchNotice(got)
	if !strings.Contains(note, "account CAROL3 is unavailable: its credential command failed") || !strings.Contains(note, "relaunched on provider glm") {
		t.Fatalf("notice = %q", note)
	}
}
