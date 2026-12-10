package placement

import (
	"slices"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

func TestChoose(t *testing.T) {
	for _, tc := range []struct {
		name     string
		local    Load
		workers  []Load
		eligible func(string) bool
		want     string
	}{
		{name: "no workers stays here", local: Local(5, 20, true), want: ""},
		{name: "fewer live agents wins", local: Local(5, 20, true),
			workers: []Load{{Name: "a", LiveAgents: 7}, {Name: "b", LiveAgents: 3}}, want: "b"},
		{name: "a tie stays here", local: Local(3, 20, true),
			workers: []Load{{Name: "a", LiveAgents: 3}}, want: ""},
		{name: "a saturated machine yields to an unsaturated one", local: Local(1, 100, true),
			workers: []Load{{Name: "a", LiveAgents: 18}}, want: "a"},
		{name: "a saturated worker never beats an unsaturated machine", local: Local(30, 50, true),
			workers: []Load{{Name: "a", LiveAgents: 1, Saturated: true}}, want: ""},
		{name: "both saturated: fewer live agents wins", local: Local(30, 99, true),
			workers: []Load{{Name: "a", LiveAgents: 18, Saturated: true}}, want: "a"},
		{name: "an unknown CPU reading is not saturated", local: Local(1, 100, false),
			workers: []Load{{Name: "a", LiveAgents: 18}}, want: ""},
		{name: "a worker that did not answer is skipped", local: Local(5, 100, true),
			workers: []Load{{}, {Name: "b", LiveAgents: 9}}, want: "b"},
		{name: "an ineligible worker is skipped", local: Local(5, 20, true),
			workers:  []Load{{Name: "a", LiveAgents: 0}, {Name: "b", LiveAgents: 2}},
			eligible: func(name string) bool { return name != "a" }, want: "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Choose(tc.local, tc.workers, tc.eligible); got != tc.want {
				t.Fatalf("Choose = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLocalSaturatesAtThreshold(t *testing.T) {
	if !Local(0, SaturatedCPU, true).Saturated || Local(0, SaturatedCPU-0.1, true).Saturated {
		t.Fatal("saturation threshold moved")
	}
}

func TestLaunchHostsListsOnlyGrantedWorkersInOrder(t *testing.T) {
	got := LaunchHosts(map[string]config.Host{
		"zeta": {SSH: "z", LaunchTokenFile: "z"}, "alpha": {SSH: "a", LaunchTokenFile: "a"}, "browse": {SSH: "b"},
	})
	if !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Fatalf("LaunchHosts = %v", got)
	}
}

func TestLoadString(t *testing.T) {
	for _, tc := range []struct {
		load Load
		want string
	}{
		{Local(18, 97.6, true), "cpu 98% (saturated), 18 live agents"},
		{Local(18, 63.2, true), "cpu 63%, 18 live agents"},
		{Local(3, 0, false), "cpu unknown, 3 live agents"},
	} {
		if got := tc.load.String(); got != tc.want {
			t.Errorf("String() = %q, want %q", got, tc.want)
		}
	}
}
