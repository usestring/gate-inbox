package sessioncmd

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/store"
)

// These set the process's account chooser, so none of them is parallel.

// carol3FailingConfig is sessionConfig with a claude credential command
// that has nothing to hand out for CAROL3 and a token for every other
// account.
var carol3FailingConfig = strings.Replace(sessionConfig,
	`account_command = "echo test-token-{secret}"`,
	`account_command = "case {secret} in *CAROL3*) echo 'no credential for {secret}' >&2; exit 1;; esac; echo test-token-{secret}"`, 1)

// overridingChooser picks as its Chooser does, then puts every launch on
// to, as an extension.LaunchAccountOverrider may.
type overridingChooser struct {
	accountstest.Chooser
	to string
}

func (o *overridingChooser) Resolve() (extension.AccountChooser, error) { return o, nil }

func (o *overridingChooser) OverrideLaunchAccount(context.Context, extension.LaunchAccountRequest) (extension.LaunchAccount, error) {
	return extension.LaunchAccount{Override: true, Account: o.to}, nil
}

func choosingHarness(t *testing.T) *sessionHarness {
	t.Helper()
	if !strings.Contains(carol3FailingConfig, "CAROL3") {
		t.Fatal("the test config no longer has the account recipe this test replaces")
	}
	h := newSessionHarnessWithConfig(t, carol3FailingConfig)
	if err := h.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	return h
}

// A spawn whose chosen account cannot be used launches on the CLI's own
// login, and its result says both why and where it went.
func TestCreateFallingBackToTheOwnLoginSaysSo(t *testing.T) {
	t.Cleanup(accounts.UseChooser((&accountstest.Chooser{Account: "carol3"}).Resolve))
	h := choosingHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "fell-back", Tool: "claude"})
	if err != nil || created.Account != "" {
		t.Fatalf("Create = %+v %v, want it on the own login", created, err)
	}
	if !strings.Contains(created.AccountNote, "account CAROL3 is unavailable") || !strings.HasSuffix(created.AccountNote, "; launched on the CLI's own login") {
		t.Fatalf("account note = %q", created.AccountNote)
	}
	if line := FormatSession(created); !strings.Contains(line, "(account CAROL3 is unavailable") || !strings.Contains(line, "launched on the CLI's own login)") {
		t.Fatalf("result line = %q", line)
	}
}

// A launch a controller asks of this worker falls back the same way, and
// its reply carries the note back as its warning.
func TestHostLaunchFallingBackToTheOwnLoginSaysSo(t *testing.T) {
	t.Cleanup(accounts.UseChooser((&accountstest.Chooser{Account: "carol3"}).Resolve))
	token := strings.Repeat("01", 32)
	h := choosingHarness(t)
	grant := fmt.Sprintf("\n[remote_launch.controller]\ntoken_sha256 = %q\ndirectory = %q\n",
		fmt.Sprintf("%x", sha256.Sum256([]byte(token))), t.TempDir())
	if err := os.WriteFile(filepath.Join(h.sessions.configDir, "config.toml"), []byte(carol3FailingConfig+grant), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetSetting(store.PollerHeartbeatKey, fmt.Sprint(time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	launched, err := h.sessions.LaunchHost(HostLaunchRequest{Token: token, Tool: "claude", Name: "fell-back"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launched.Warning, "account CAROL3 is unavailable") || !strings.HasSuffix(launched.Warning, "; launched on the CLI's own login") {
		t.Fatalf("launch reply warning = %q", launched.Warning)
	}
	snapshot, err := h.sessions.HostSessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range snapshot.Sessions {
		if session.Warning != "" {
			t.Fatalf("snapshot row %s carries a launch warning: %q", session.ID, session.Warning)
		}
	}
}

// A spawn the chooser places on a usable account has nothing to say.
func TestCreateOnAUsableChoiceHasNoNote(t *testing.T) {
	t.Cleanup(accounts.UseChooser((&accountstest.Chooser{Account: "bob2"}).Resolve))
	h := choosingHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "placed", Tool: "claude"})
	if err != nil || created.Account != "BOB2" || created.AccountNote != "" {
		t.Fatalf("Create = %+v %v, want BOB2 with no note", created, err)
	}
}

// An overrider that puts the launch on an account after the fallback warned
// leaves the reason standing but does not claim the own login.
func TestCreateOverriddenAfterAFallbackIsNotOnTheOwnLogin(t *testing.T) {
	t.Cleanup(accounts.UseChooser((&overridingChooser{Chooser: accountstest.Chooser{Account: "carol3"}, to: "bob2"}).Resolve))
	h := choosingHarness(t)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "overridden", Tool: "claude"})
	if err != nil || created.Account != "BOB2" {
		t.Fatalf("Create = %+v %v, want the overrider's BOB2", created, err)
	}
	if !strings.Contains(created.AccountNote, "account CAROL3 is unavailable") || strings.Contains(created.AccountNote, "own login") {
		t.Fatalf("account note = %q", created.AccountNote)
	}
}

// A migration that falls back the same way says so in its result line.
func TestMigrateFallingBackToTheOwnLoginSaysSo(t *testing.T) {
	t.Cleanup(accounts.UseChooser((&accountstest.Chooser{Account: "carol3"}).Resolve))
	h := newSessionHarnessWithConfig(t, carol3FailingConfig)
	source, _ := claudeSource(t, h)
	moved, err := h.sessions.Migrate(h.caller.ID, source.ID, MigrateOptions{Tool: "claude"})
	if err != nil || moved.Account != "" {
		t.Fatalf("Migrate = %+v %v, want it on the own login", moved, err)
	}
	if line := FormatSession(moved); !strings.Contains(line, "(account CAROL3 is unavailable") || !strings.Contains(line, "launched on the CLI's own login)") {
		t.Fatalf("result line = %q", line)
	}
}
