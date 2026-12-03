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
// reads the row see the session where it now runs, and so is the provider it
// left (store.Session.FallbackFrom), so BackOnProvider can put it back once
// that provider keeps it again.
func OffProvider(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (store.Session, error) {
	if target.Provider == "" || providers.Kept(target.Provider, extension.ProviderRequest{SessionID: target.ID, ToolName: target.Tool, Reason: reason}) != "" {
		return target, nil
	}
	account, err := Select(st, tool, "", Request{SessionID: target.ID, ToolName: target.Tool, Reason: reason})
	if err != nil {
		return target, err
	}
	from := target.Provider
	model := providers.OffModel(cfg, target.Tool, tool, from, target.Model)
	if err := st.SetFallbackTarget(target.ID, from, "", account, model); err != nil {
		return target, err
	}
	target.Provider, target.Account, target.Model, target.FallbackFrom = "", account, model, from
	return target, nil
}

// BackOnProvider is target as it relaunches when OffProvider took it off a
// provider earlier (its row's FallbackFrom): back on that provider, saved to
// the row with the marker cleared, once the provider keeps it again
// (providers.Kept). While the provider still refuses it, target and its row
// are left as they are, so a later relaunch asks again. A provider that can
// no longer take the session at all (providers.BackOn fails) clears the
// marker and leaves the session where it runs. A row with no marker, which
// includes every session the operator put on its own login or an account on
// purpose, is never moved.
func BackOnProvider(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (_ store.Session, moved bool, _ error) {
	from := target.FallbackFrom
	if from == "" || target.Provider != "" {
		return target, false, nil
	}
	if providers.Kept(from, extension.ProviderRequest{SessionID: target.ID, ToolName: target.Tool, Reason: reason}) == "" {
		return target, false, nil
	}
	model, err := providers.BackOn(cfg, target.Tool, tool, from, target.Model)
	if err != nil {
		if err := st.SetLaunchTarget(target.ID, target.Provider, target.Account, target.Model); err != nil {
			return target, false, err
		}
		target.FallbackFrom = ""
		return target, false, nil
	}
	if err := st.SetLaunchTarget(target.ID, from, "", model); err != nil {
		return target, false, err
	}
	target.Provider, target.Account, target.Model, target.FallbackFrom = from, "", model, ""
	return target, true, nil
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
	provider, model, err := defaultProvider(cfg, tool, target, reason)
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

// OntoDefaultProvider is target as it relaunches when the account on its
// row cannot be used now (Relaunch found no credential for it and nothing
// better): on the default provider, the one a new launch naming no account
// would take (providers.ForLaunch), when one takes it. The move is saved to
// the row, account cleared, so the session keeps its conversation and
// later relaunches stay on the provider instead of failing on the account
// again. moved is false, and target and its row are left as they were, for
// a session already on a provider or on no account, or when no provider
// takes it; the caller then runs it on the CLI's own login as before.
func OntoDefaultProvider(st *store.Store, cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (_ store.Session, moved bool, _ error) {
	if target.Provider != "" || Normalize(target.Account) == "" {
		return target, false, nil
	}
	provider, model, err := defaultProvider(cfg, tool, target, reason)
	if err != nil || provider == "" {
		return target, false, nil
	}
	if err := st.SetLaunchTarget(target.ID, provider, "", model); err != nil {
		return target, false, err
	}
	target.Provider, target.Account, target.Model = provider, "", model
	return target, true, nil
}

// defaultProvider is the provider, and its model, a new launch of target's
// CLI naming no account would run on; provider is "" when none takes it.
func defaultProvider(cfg config.Config, tool config.Tool, target store.Session, reason extension.LaunchReason) (provider, model string, err error) {
	provider, model, _, err = providers.ForLaunch(cfg, target.Tool, tool, "", target.Model, "",
		extension.ProviderRequest{SessionID: target.ID, ToolName: target.Tool, Reason: reason}, nil)
	return provider, model, err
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
