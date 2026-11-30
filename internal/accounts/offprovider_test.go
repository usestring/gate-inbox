package accounts

import (
	"context"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

type keeper struct{ keep bool }

func (k keeper) KeepProvider(context.Context, extension.ProviderRequest, string) bool { return k.keep }

func useKeeper(t *testing.T, keep bool) {
	t.Cleanup(providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{keeper{keep}} }))
}

func savedOnProvider(t *testing.T, st *store.Store) store.Session {
	t.Helper()
	sess := store.Session{ID: "s1", Name: "s1", Tool: "pi", Cwd: t.TempDir(), Status: "idle", Model: "proxy/claude-opus-5-5", Provider: "proxy"}
	if err := st.LaunchSession(sess, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	return sess
}

// A session whose provider no longer keeps it relaunches on the account
// the chooser picks, with the bare model, and the row says so.
func TestOffProviderMovesATakenBackSessionOntoAnAccount(t *testing.T) {
	st := testStore(t)
	if err := st.SetSetting(store.AccountRoutingSetting, Extension); err != nil {
		t.Fatal(err)
	}
	useChooser(t, &accountstest.Chooser{Account: "picked"})
	useKeeper(t, false)
	sess := savedOnProvider(t, st)
	got, err := OffProvider(st, config.Config{}, tokened, sess, extension.LaunchRelaunch)
	if err != nil || got.Provider != "" || got.Account != "PICKED" || got.Model != "claude-opus-5-5" {
		t.Fatalf("OffProvider = %+v, %v", got, err)
	}
	row, err := st.Get(sess.ID)
	if err != nil || row.Provider != "" || row.Account != "PICKED" || row.Model != "claude-opus-5-5" {
		t.Fatalf("the row kept %q/%q/%q, %v", row.Provider, row.Account, row.Model, err)
	}
}

// A provider that keeps its session leaves it, and its row, as they were.
func TestOffProviderLeavesAKeptSessionAlone(t *testing.T) {
	st := testStore(t)
	chooser := &accountstest.Chooser{Account: "picked"}
	useChooser(t, chooser)
	useKeeper(t, true)
	sess := savedOnProvider(t, st)
	got, err := OffProvider(st, config.Config{}, tokened, sess, extension.LaunchRelaunch)
	if err != nil || got.Provider != "proxy" || got.Model != "proxy/claude-opus-5-5" || len(chooser.Requests()) != 0 {
		t.Fatalf("OffProvider = %+v, %v, asked %d", got, err, len(chooser.Requests()))
	}
}
