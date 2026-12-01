package providers

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
)

var (
	offerersMu      sync.Mutex
	resolveOfferers = func() []extension.ProviderOfferer { return nil }
)

// UseOfferers sets how this process finds the build's ProviderOfferers. It
// returns a func restoring the previous one, for tests.
func UseOfferers(resolve func() []extension.ProviderOfferer) (restore func()) {
	offerersMu.Lock()
	defer offerersMu.Unlock()
	previous := resolveOfferers
	resolveOfferers = resolve
	return func() {
		offerersMu.Lock()
		defer offerersMu.Unlock()
		resolveOfferers = previous
	}
}

func offerers() []extension.ProviderOfferer {
	offerersMu.Lock()
	resolve := resolveOfferers
	offerersMu.Unlock()
	return resolve()
}

// Offer is how the build offers provider name to a CLI: hidden when any
// offerer hides it, unavailable with the first reason one gives.
func Offer(name, toolName string, tool config.Tool) extension.ProviderOffer {
	all := offerers()
	if len(all) == 0 {
		return extension.ProviderOffer{}
	}
	harness, _ := Harness(toolName, tool)
	req := extension.ProviderOfferRequest{Provider: name, ToolName: toolName, Harness: harness}
	var offer extension.ProviderOffer
	for _, o := range all {
		got := o.ProviderOffer(req)
		offer.Hidden = offer.Hidden || got.Hidden
		if offer.Unavailable == "" {
			offer.Unavailable = strings.TrimSpace(got.Unavailable)
		}
	}
	return offer
}

// Label is the name provider name is shown by: its label, else its name.
func Label(cfg config.Config, name string) string {
	if label := strings.TrimSpace(cfg.Providers[name].Label); label != "" {
		return label
	}
	return name
}

// Choice is one provider the new-session form offers a CLI.
type Choice struct {
	// Name is the profile a launch on this choice runs on.
	Name string
	// Label is what the form shows.
	Label string
	// Unavailable, when set, is why the choice is shown but cannot be taken.
	Unavailable string
}

// Choices are the providers the form offers toolName, one per label, by
// label: of the profiles sharing one, the one the CLI can run on, prefer when
// it is among them (the profile the CLI's default resolves to), else the
// first by name. A label the CLI can run on no profile of is offered
// unavailable when the build says so, with its reason, and otherwise not at
// all. Nil when the CLI can run on none, so a board without providers, or a
// CLI that cannot be pointed at one, keeps the form it had.
func Choices(cfg config.Config, toolName string, tool config.Tool, prefer string) []Choice {
	if len(cfg.Providers) == 0 {
		return nil
	}
	harness, err := Harness(toolName, tool)
	if err != nil {
		return nil
	}
	if wires, err := Wires(harness); err != nil || len(wires) == 0 {
		return nil
	}
	runnable := map[string][]string{}
	unavailable := map[string]Choice{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		offer := Offer(name, toolName, tool)
		if offer.Hidden {
			continue
		}
		label := Label(cfg, name)
		if offer.Unavailable != "" {
			if _, seen := unavailable[label]; !seen {
				unavailable[label] = Choice{Name: name, Label: label, Unavailable: offer.Unavailable}
			}
			continue
		}
		if _, err := Compatible(cfg, name, toolName, tool); err == nil {
			runnable[label] = append(runnable[label], name)
		}
	}
	if len(runnable) == 0 {
		return nil
	}
	var choices []Choice
	for label, names := range runnable {
		pick := names[0]
		if slices.Contains(names, prefer) {
			pick = prefer
		}
		choices = append(choices, Choice{Name: pick, Label: label})
	}
	for label, choice := range unavailable {
		if _, ok := runnable[label]; !ok {
			choices = append(choices, choice)
		}
	}
	// Runnable first, then what is coming; each by label, so the row reads
	// the same on every open.
	slices.SortFunc(choices, func(a, b Choice) int {
		if (a.Unavailable == "") != (b.Unavailable == "") {
			if a.Unavailable == "" {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
	})
	return choices
}

// unavailableErr refuses a launch that names a provider the build says it
// cannot run yet.
func unavailableErr(name, toolName string, tool config.Tool) error {
	if offer := Offer(name, toolName, tool); offer.Unavailable != "" {
		return fmt.Errorf("%s cannot run on provider %q yet: %s", toolName, name, offer.Unavailable)
	}
	return nil
}
