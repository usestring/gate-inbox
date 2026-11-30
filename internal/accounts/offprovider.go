package accounts

import (
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

// OffProvider is target as it relaunches: unchanged while its provider
// keeps it, and otherwise moved onto the account path (providers.Kept) with
// its provider cleared, its model one its own login serves
// (providers.OffModel) and its account chosen as a new launch's would be.
// The move is saved to the row, so the next relaunch and everything that
// reads the row see the session where it now runs.
func OffProvider(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (store.Session, error) {
	if target.Provider == "" || providers.Kept(target.Provider, extension.ProviderRequest{SessionID: target.ID, ToolName: target.Tool, Reason: reason}) != "" {
		return target, nil
	}
	account, err := Select(st, tool, "", Request{SessionID: target.ID, ToolName: target.Tool, Reason: reason})
	if err != nil {
		return target, err
	}
	model := providers.OffModel(cfg, target.Tool, tool, target.Provider, target.Model)
	if err := st.SetLaunchTarget(target.ID, "", account, model); err != nil {
		return target, err
	}
	target.Provider, target.Account, target.Model = "", account, model
	return target, nil
}

// AlreadyOn reports whether a switch to account would leave target where it
// is. The own login is account "" on a session that is on a provider too, so
// only a session on no provider can already be on it.
func AlreadyOn(target store.Session, account string) bool {
	return account == target.Account && target.Provider == ""
}

// OffStaleAccount is target as it relaunches when its row names an account
// its CLI can no longer be launched on: the tool now takes no named account
// (no account_env), so the account is left over from a config that did, and
// would otherwise sit on the row while every relaunch ran on the own login.
// It relaunches where a new launch naming no account would: on the default
// provider when one takes it (providers.ForLaunch), else on the own login.
// The move is saved to the row. A session on a provider, on no account, or
// whose CLI still takes accounts is returned unchanged.
func OffStaleAccount(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (store.Session, error) {
	if target.Provider != "" || Normalize(target.Account) == "" || tool.AccountEnv != "" {
		return target, nil
	}
	provider, model, err := providers.ForLaunch(cfg, target.Tool, tool, "", target.Model, "",
		extension.ProviderRequest{SessionID: target.ID, ToolName: target.Tool, Reason: reason}, nil)
	if err != nil {
		// No provider takes it as it stands: the own login, as before, but
		// without the account it cannot use.
		provider, model = "", target.Model
	}
	if err := st.SetLaunchTarget(target.ID, provider, "", model); err != nil {
		return target, err
	}
	target.Provider, target.Account, target.Model = provider, "", model
	return target, nil
}

// OnAccount moves target onto account, as an account switch asks, and saves
// it. A session on a provider leaves it, with the bare model: it runs on a
// provider or on an account, never both, and the switch is the operator
// choosing the account.
func OnAccount(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, account string) (store.Session, error) {
	if target.Provider == "" {
		if err := st.SetAccount(target.ID, account); err != nil {
			return target, err
		}
		target.Account = account
		return target, nil
	}
	model := providers.OffModel(cfg, target.Tool, tool, target.Provider, target.Model)
	if err := st.SetLaunchTarget(target.ID, "", account, model); err != nil {
		return target, err
	}
	target.Provider, target.Account, target.Model = "", account, model
	return target, nil
}
