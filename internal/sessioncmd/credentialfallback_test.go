package sessioncmd

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// failingKeyConfig is providerConfig with a claude credential command that
// exits 1 for every account, as a key helper with nothing to hand out does:
// no secret store's words, just a failure.
var failingKeyConfig = strings.Replace(providerConfig,
	`account_command = "echo test-token-{secret}"`,
	`account_command = "echo 'no credential for {secret}' >&2; exit 1"`, 1)

// deadOnAccount is a dead claude session on account, with a conversation
// id for its relaunch to resume.
func deadOnAccount(t *testing.T, h *sessionHarness, account string) store.Session {
	t.Helper()
	sess := store.Session{ID: uuid.NewString()[:8], Name: "lane-lead", Tool: "claude", Cwd: h.caller.Cwd, Group: h.caller.Group, Status: status.Dead, AgentSessionID: "conv-x"}
	if err := h.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAccount(sess.ID, account); err != nil {
		t.Fatal(err)
	}
	sess.Account = account
	return sess
}

// A revive whose account's credential command exits 1 does not fail: the
// session comes back where a new launch would go, the default provider, on
// the same conversation, with the move saved to the row and a one-line
// note saying why.
func TestReviveOffAFailingCredentialLandsOnTheDefaultProvider(t *testing.T) {
	if !strings.Contains(failingKeyConfig, "exit 1") {
		t.Fatal("the test config no longer has the account recipe this test replaces")
	}
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("claude-only"), nil }))
	h := newSessionHarnessWithConfig(t, failingKeyConfig)
	sess := deadOnAccount(t, h, "ALICE1")
	revived, err := h.sessions.Revive(h.caller.ID, sess.ID)
	if err != nil || !revived.Running {
		t.Fatalf("Revive: %+v, %v", revived, err)
	}
	row, err := h.store.Get(sess.ID)
	if err != nil || row.Provider != "claude-only" || row.Account != "" {
		t.Fatalf("the row is on provider %q account %q, %v; want claude-only and no account", row.Provider, row.Account, err)
	}
	if row.AgentSessionID != "conv-x" {
		t.Errorf("the revive changed the conversation to %q", row.AgentSessionID)
	}
	if revived.Provider != "claude-only" || revived.Account != "" {
		t.Errorf("revive reported provider %q account %q", revived.Provider, revived.Account)
	}
	if !strings.Contains(revived.AccountNote, "ALICE1") || !strings.Contains(revived.AccountNote, "relaunched on provider claude-only") || strings.Contains(revived.AccountNote, "own login") {
		t.Errorf("note = %q", revived.AccountNote)
	}
}

// Unpark takes the same way off a failing credential: the parked session is
// revived on the default provider, warned about, not left parked.
func TestUnparkOffAFailingCredentialLandsOnTheDefaultProvider(t *testing.T) {
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("claude-only"), nil }))
	h := newSessionHarnessWithConfig(t, failingKeyConfig)
	sess := deadOnAccount(t, h, "ALICE1")
	if err := h.store.SetParked([]string{sess.ID}); err != nil {
		t.Fatal(err)
	}
	result, err := h.sessions.Unpark(h.caller.ID)
	if err != nil {
		t.Fatalf("Unpark: %v", err)
	}
	if len(result.Errors) != 0 || len(result.Revived) != 1 || result.Owed != 0 {
		t.Fatalf("unpark result = %+v", result)
	}
	if got := result.Revived[0]; got.Provider != "claude-only" || got.Account != "" {
		t.Fatalf("revived on provider %q account %q", got.Provider, got.Account)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "relaunched on provider claude-only") {
		t.Fatalf("warnings = %q", result.Warnings)
	}
	if row, err := h.store.Get(sess.ID); err != nil || row.Provider != "claude-only" || row.AgentSessionID != "conv-x" {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

// With no default provider to take it, the session comes back on the CLI's
// own login and the row keeps its account for the next relaunch to check.
func TestReviveOffAFailingCredentialWithNoProviderRunsOnTheOwnLogin(t *testing.T) {
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser(""), nil }))
	h := newSessionHarnessWithConfig(t, failingKeyConfig)
	sess := deadOnAccount(t, h, "ALICE1")
	revived, err := h.sessions.Revive(h.caller.ID, sess.ID)
	if err != nil || !revived.Running {
		t.Fatalf("Revive: %+v, %v", revived, err)
	}
	if revived.Account != "" || revived.Provider != "" || !strings.Contains(revived.AccountNote, "own login") {
		t.Fatalf("revived %+v", revived)
	}
	if row, err := h.store.Get(sess.ID); err != nil || row.Account != "ALICE1" || row.Provider != "" {
		t.Fatalf("row on provider %q account %q, %v; want ALICE1 kept", row.Provider, row.Account, err)
	}
}

// An account switch is the operator naming the account: one whose
// credential fails is refused, not quietly replaced by a provider.
func TestSwitchingOntoAFailingCredentialIsRefused(t *testing.T) {
	t.Cleanup(accounts.UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("claude-only"), nil }))
	h := newSessionHarnessWithConfig(t, failingKeyConfig)
	sess := deadOnAccount(t, h, "")
	if _, err := h.sessions.Revive(h.caller.ID, sess.ID); err != nil {
		t.Fatalf("Revive: %v", err)
	}
	if _, err := h.sessions.SwitchAccount(h.caller.ID, sess.ID, "BOB2"); err == nil || !strings.Contains(err.Error(), "no credential for") {
		t.Fatalf("switch err = %v", err)
	}
	if row, err := h.store.Get(sess.ID); err != nil || row.Account == "BOB2" {
		t.Fatalf("row = %+v, %v", row, err)
	}
}
