package accounts

import (
	"errors"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
)

// A session coming back on its own row keeps its account while that reads,
// and its launch reads the secret only once.
func TestRelaunchKeepsAReadableAccount(t *testing.T) {
	freshMarks(t)
	ran := secrets(t, nil)
	c := &excluding{order: []string{"BOB2"}, honor: true}
	t.Cleanup(UseChooser(func() (extension.AccountChooser, error) { return c, nil }))
	got, err := Relaunch(readable, "carol3", Request{SessionID: "s1", Reason: extension.LaunchRelaunch})
	if err != nil || got != "CAROL3" || len(c.requests) != 0 {
		t.Fatalf("Relaunch = %q %v, asked %d", got, err, len(c.requests))
	}
	reads := len(*ran)
	if token, err := Resolve(readable, got); err != nil || token != "token-CAROL3" || len(*ran) != reads {
		t.Fatalf("launch read %q %v, %d more reads", token, err, len(*ran)-reads)
	}
}

// A session whose account's secret was disabled while it was parked comes
// back on the chooser's pick: the chooser hears of the account and is asked
// with it excluded.
func TestRelaunchMovesOffAnUnavailableAccount(t *testing.T) {
	freshMarks(t)
	secrets(t, map[string]error{"CAROL3": errors.New(disabled)})
	c := &excluding{order: []string{"CAROL3", "BOB2"}, honor: true}
	t.Cleanup(UseChooser(func() (extension.AccountChooser, error) { return c, nil }))
	got, err := Relaunch(readable, "CAROL3", Request{SessionID: "s1", ToolName: "claude", Reason: extension.LaunchRelaunch})
	if err != nil || got != "BOB2" {
		t.Fatalf("Relaunch = %q %v", got, err)
	}
	if len(c.requests) != 1 || strings.Join(c.requests[0].Exclude, ",") != "CAROL3" || c.requests[0].Reason != extension.LaunchRelaunch || c.requests[0].SessionID != "s1" {
		t.Fatalf("requests = %+v", c.requests)
	}
	if len(c.told) != 1 || c.told[0] != "s1:CAROL3:account CAROL3 is unavailable: its secret version is disabled" {
		t.Fatalf("told = %v", c.told)
	}
}

// With a chooser that has nothing else, the session comes back on the CLI's
// own login with a warning, as a launch does. So does a read that failed
// for no reason the secret store named (a credential command exiting 1, a
// timeout), and so does any of them in a build with no chooser: a
// credential that cannot be had never strands the session.
func TestRelaunchFallsBackOnAnyFailedRead(t *testing.T) {
	freshMarks(t)
	secrets(t, map[string]error{
		"CAROL3": errors.New(disabled),
		"DAVE4":  errors.New("exit status 1: no credential for this account"),
		"EVE5":   errors.New("no answer within 30s"),
	})
	c := &excluding{order: []string{"CAROL3"}, honor: true}
	restore := UseChooser(func() (extension.AccountChooser, error) { return c, nil })
	warned := ""
	got, err := Relaunch(readable, "CAROL3", Request{SessionID: "s1", Warn: func(why string) { warned = why }})
	if err != nil || got != "" || warned != "account CAROL3 is unavailable: its secret version is disabled; choosing an account: nothing usable" {
		t.Fatalf("nothing else: Relaunch = %q %v, warned %q", got, err, warned)
	}
	for account, why := range map[string]string{
		"DAVE4": "account DAVE4 is unavailable: its credential command failed: no credential for this account",
		"EVE5":  "account EVE5: read SUB_EVE5: no answer within 30s",
	} {
		c.told = nil
		got, err = Relaunch(readable, account, Request{SessionID: "s1", Warn: func(w string) { warned = w }})
		if err != nil || got != "" || !strings.HasPrefix(warned, why) {
			t.Fatalf("%s: Relaunch = %q %v, warned %q", account, got, err, warned)
		}
		if len(c.told) == 0 || c.told[0] != "s1:"+account+":"+why {
			t.Fatalf("%s: told = %v", account, c.told)
		}
	}
	if !MarkedUnavailable(readable, "DAVE4") || MarkedUnavailable(readable, "EVE5") {
		t.Fatal("a credential command's non-zero exit marks its account unavailable; a timeout does not")
	}
	restore()
	t.Cleanup(UseChooser(func() (extension.AccountChooser, error) { return nil, nil }))
	for _, account := range []string{"CAROL3", "DAVE4", "EVE5"} {
		warned = ""
		got, err = Relaunch(readable, account, Request{SessionID: "s1", Warn: func(why string) { warned = why }})
		if err != nil || got != "" || !strings.Contains(warned, "account "+account) {
			t.Fatalf("no chooser, %s: Relaunch = %q %v, warned %q", account, got, err, warned)
		}
	}
}

// A chooser that cannot be asked (a timeout, a ledger fault) is named in the
// warning, not read as a pool with nothing in it; so is a pick that proved
// unavailable too.
func TestRelaunchWarnsWhyTheChooserGaveNothing(t *testing.T) {
	freshMarks(t)
	secrets(t, map[string]error{"CAROL3": errors.New(disabled), "BOB2": errors.New(disabled)})
	c := &excluding{order: []string{"BOB2"}, honor: true}
	t.Cleanup(UseChooser(func() (extension.AccountChooser, error) { return c, nil }))
	warned := ""
	got, err := Relaunch(readable, "CAROL3", Request{SessionID: "s1", Warn: func(why string) { warned = why }})
	want := "account CAROL3 is unavailable: its secret version is disabled; account BOB2 is unavailable: its secret version is disabled; choosing an account: nothing usable"
	if err != nil || got != "" || warned != want {
		t.Fatalf("Relaunch = %q %v, warned %q", got, err, warned)
	}
}

// A store that refuses every read, the row's account and each pick alike,
// is the operator's access failing, not the accounts: the relaunch keeps
// the error, so the session stays where it was instead of moving onto the
// CLI's own login. A refusal for one account only, with a pick that fails
// for another reason, is still that account's, and falls back.
func TestRelaunchKeepsTheErrorWhenEveryReadIsRefused(t *testing.T) {
	const denied = "exit status 1: ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied"
	freshMarks(t)
	secrets(t, map[string]error{"CAROL3": errors.New(denied), "BOB2": errors.New(denied), "DAVE4": errors.New(disabled)})
	c := &excluding{order: []string{"BOB2"}, honor: true}
	restore := UseChooser(func() (extension.AccountChooser, error) { return c, nil })
	warned := ""
	got, err := Relaunch(readable, "CAROL3", Request{SessionID: "s1", Warn: func(why string) { warned = why }})
	if !errors.Is(err, ErrUnavailable) || got != "" || warned != "" || !strings.Contains(err.Error(), "every other account tried") {
		t.Fatalf("all refused: Relaunch = %q %v, warned %q", got, err, warned)
	}
	restore()
	freshMarks(t)
	c = &excluding{order: []string{"DAVE4"}, honor: true}
	t.Cleanup(UseChooser(func() (extension.AccountChooser, error) { return c, nil }))
	got, err = Relaunch(readable, "CAROL3", Request{SessionID: "s1", Warn: func(why string) { warned = why }})
	if err != nil || got != "" || !strings.HasPrefix(warned, "account CAROL3 is unavailable: you may not read its secret") {
		t.Fatalf("mixed: Relaunch = %q %v, warned %q", got, err, warned)
	}
}
