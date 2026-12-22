package accounts

import (
	"context"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts/accountstest"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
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

// OffStaleAccount touches only a row on no provider that names an account
// its CLI no longer takes. A row on a provider, a row on the own login and
// a row on a CLI that still takes accounts are returned and saved as they
// were, and no provider is asked.
func TestOffStaleAccountLeavesEveryOtherRowAlone(t *testing.T) {
	st := testStore(t)
	onProvider := savedOnProvider(t, st)
	ownLogin := store.Session{ID: "s2", Name: "s2", Tool: "pi", Cwd: t.TempDir(), Status: "idle"}
	pinned := store.Session{ID: "s3", Name: "s3", Tool: "coder", Cwd: t.TempDir(), Status: "idle", Account: "ALICE1"}
	for _, s := range []store.Session{ownLogin, pinned} {
		if err := st.LaunchSession(s, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		tool config.Tool
		sess store.Session
	}{
		{"on a provider", config.Tool{}, onProvider},
		{"on the own login", config.Tool{}, ownLogin},
		{"on an account its CLI still takes", tokened, pinned},
	} {
		got, err := OffStaleAccount(st, config.Config{}, tc.tool, tc.sess, extension.LaunchRelaunch)
		if err != nil || got.Provider != tc.sess.Provider || got.Account != tc.sess.Account || got.Model != tc.sess.Model {
			t.Errorf("%s: OffStaleAccount = %+v, %v; want it unchanged", tc.name, got, err)
		}
		row, err := st.Get(tc.sess.ID)
		if err != nil || row.Provider != tc.sess.Provider || row.Account != tc.sess.Account {
			t.Errorf("%s: the row became %q/%q, %v", tc.name, row.Provider, row.Account, err)
		}
	}
}

// OntoDefaultProvider moves only a row on an account, and only when a
// provider takes it. A row on a provider or on the own login, and a row on
// an account with no provider to take it, are returned and saved as they
// were, with moved false.
func TestOntoDefaultProviderMovesOnlyWhenAProviderTakesIt(t *testing.T) {
	st := testStore(t)
	onProvider := savedOnProvider(t, st)
	ownLogin := store.Session{ID: "s2", Name: "s2", Tool: "pi", Cwd: t.TempDir(), Status: "idle"}
	pinned := store.Session{ID: "s3", Name: "s3", Tool: "pi", Cwd: t.TempDir(), Status: "idle", Account: "ALICE1"}
	for _, s := range []store.Session{ownLogin, pinned} {
		if err := st.LaunchSession(s, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		sess store.Session
	}{
		{"on a provider", onProvider},
		{"on the own login", ownLogin},
		{"on an account, with no provider configured", pinned},
	} {
		got, moved, err := OntoDefaultProvider(st, config.Config{}, tokened, tc.sess, extension.LaunchRelaunch)
		if err != nil || moved || got.Provider != tc.sess.Provider || got.Account != tc.sess.Account {
			t.Errorf("%s: OntoDefaultProvider = %+v, %v, %v; want it unchanged", tc.name, got, moved, err)
		}
		row, err := st.Get(tc.sess.ID)
		if err != nil || row.Provider != tc.sess.Provider || row.Account != tc.sess.Account {
			t.Errorf("%s: the row became %q/%q, %v", tc.name, row.Provider, row.Account, err)
		}
	}
}

// proxyConfig names the provider savedOnProvider's row runs on, so a
// session can go back on it.
var proxyConfig = config.Config{Providers: map[string]config.Provider{
	"proxy": {Wire: "anthropic", BaseURL: "https://proxy.example/", KeyEnv: "PROXY_TEST_KEY", Models: []string{"claude-opus-5-5"}},
}}

// piTool is tokened as a pi CLI, which the core can point at proxyConfig's
// provider and which spells its models "<provider>/<model>".
var piTool = func() config.Tool { t := tokened; t.StatusSource = hooks.StatusSourcePi; return t }()

// A session a keeper took off its provider carries the provider on its row,
// stays on its own login while the provider still refuses it, and goes back
// on it, marker cleared, once the provider keeps it again.
func TestBackOnProviderRestoresAFallbackOnceTheProviderKeepsIt(t *testing.T) {
	st := testStore(t)
	useKeeper(t, false)
	sess := savedOnProvider(t, st)
	off, err := OffProvider(st, proxyConfig, piTool, sess, extension.LaunchRelaunch)
	if err != nil || off.Provider != "" || off.FallbackFrom != "proxy" {
		t.Fatalf("OffProvider = %+v, %v", off, err)
	}
	row, err := st.Get(sess.ID)
	if err != nil || row.FallbackFrom != "proxy" {
		t.Fatalf("the row's fallback marker is %q, %v", row.FallbackFrom, err)
	}

	still, moved, err := BackOnProvider(st, proxyConfig, piTool, row, extension.LaunchRelaunch)
	if err != nil || moved || still.Provider != "" || still.FallbackFrom != "proxy" {
		t.Fatalf("while the provider is down BackOnProvider = %+v, %v, %v", still, moved, err)
	}

	useKeeper(t, true)
	back, moved, err := BackOnProvider(st, proxyConfig, piTool, still, extension.LaunchRelaunch)
	if err != nil || !moved || back.Provider != "proxy" || back.Account != "" || back.Model != "proxy/claude-opus-5-5" || back.FallbackFrom != "" {
		t.Fatalf("once the provider is back BackOnProvider = %+v, %v, %v", back, moved, err)
	}
	row, err = st.Get(sess.ID)
	if err != nil || row.Provider != "proxy" || row.Model != "proxy/claude-opus-5-5" || row.FallbackFrom != "" {
		t.Fatalf("the row became %q/%q marker %q, %v", row.Provider, row.Model, row.FallbackFrom, err)
	}
}

// A row with no fallback marker is never moved: one that was always on the
// own login, and one an account switch put there (SetAccountLaunch clears the
// marker), stay where the operator put them.
func TestBackOnProviderLeavesDeliberateOwnLoginSessionsAlone(t *testing.T) {
	st := testStore(t)
	useKeeper(t, false)
	sess := savedOnProvider(t, st)
	if _, err := OffProvider(st, proxyConfig, piTool, sess, extension.LaunchRelaunch); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccountLaunch(sess.ID, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	switched, err := st.Get(sess.ID)
	if err != nil || switched.FallbackFrom != "" {
		t.Fatalf("an account switch left the marker %q, %v", switched.FallbackFrom, err)
	}
	ownLogin := store.Session{ID: "s2", Name: "s2", Tool: "pi", Cwd: t.TempDir(), Status: "idle"}
	if err := st.LaunchSession(ownLogin, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	useKeeper(t, true)
	for _, s := range []store.Session{switched, ownLogin} {
		got, moved, err := BackOnProvider(st, proxyConfig, piTool, s, extension.LaunchRelaunch)
		if err != nil || moved || got.Provider != "" {
			t.Errorf("%s: BackOnProvider = %+v, %v, %v; want it left alone", s.ID, got, moved, err)
		}
	}
}

// A provider that can no longer take the session at all, dropped from the
// config, clears the marker so nothing keeps relaunching it to ask.
func TestBackOnProviderForgetsAProviderThatCannotTakeItAnyMore(t *testing.T) {
	st := testStore(t)
	useKeeper(t, false)
	sess := savedOnProvider(t, st)
	off, err := OffProvider(st, proxyConfig, piTool, sess, extension.LaunchRelaunch)
	if err != nil {
		t.Fatal(err)
	}
	useKeeper(t, true)
	got, moved, err := BackOnProvider(st, config.Config{}, piTool, off, extension.LaunchRelaunch)
	if err != nil || moved || got.Provider != "" || got.FallbackFrom != "" {
		t.Fatalf("BackOnProvider = %+v, %v, %v", got, moved, err)
	}
	if row, err := st.Get(sess.ID); err != nil || row.FallbackFrom != "" || row.Provider != "" {
		t.Fatalf("the row kept %q marker %q, %v", row.Provider, row.FallbackFrom, err)
	}
}
