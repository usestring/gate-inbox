// Package placement decides which machine a new agent session should run on:
// this board or one of the workers that granted it remote launch. The board's
// auto launch, the New Session card's suggestion and an agent's create_session
// all ask the same question, so they share this one answer.
package placement

import (
	"slices"
	"sync"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/remotehost"
)

// SaturatedCPU is the CPU percentage at which a machine counts as saturated.
const SaturatedCPU = 90

// Load is one machine's answer to "how busy are you". Name is "" for this
// machine. A worker that could not answer, or cannot run the requested CLI,
// has an empty Name and is never chosen.
type Load struct {
	Name       string
	LiveAgents int
	Saturated  bool
	// Steering is a worker whose sessions the controller's session that
	// launched them can read, message and wait on. Directory is where the
	// worker's grant starts every session it launches.
	Steering  bool
	Directory string
}

// Local is this machine's load from its own CPU reading and live agent count.
// cpuKnown is false when the board has no CPU reading yet; an unknown reading
// never counts as saturated.
func Local(liveAgents int, cpuPercent float64, cpuKnown bool) Load {
	return Load{LiveAgents: liveAgents, Saturated: cpuKnown && cpuPercent >= SaturatedCPU}
}

// LaunchHosts is every configured worker that granted this board remote
// launch, in name order.
func LaunchHosts(hosts map[string]config.Host) []string {
	var names []string
	for name, host := range hosts {
		if host.LaunchTokenFile != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// ReadLoads asks each named worker, in parallel, how busy it is and whether it
// can run tool. A worker that fails to answer comes back as a zero Load.
func ReadLoads(configDir string, hosts map[string]config.Host, names []string, tool string) []Load {
	loads := make([]Load, len(names))
	var workers sync.WaitGroup
	for i, name := range names {
		host := hosts[name]
		workers.Go(func() {
			loads[i] = readLoad(configDir, name, host, tool)
		})
	}
	workers.Wait()
	return loads
}

func readLoad(configDir, name string, host config.Host, tool string) Load {
	options, err := remotehost.LaunchOptions(configDir, host)
	if err != nil || !slices.Contains(options.Tools, tool) {
		return Load{}
	}
	live := 0
	if options.LiveAgents != nil {
		live = *options.LiveAgents
		if live < 0 {
			return Load{}
		}
	} else {
		// Older workers still report live panes through their session list.
		snapshot, err := remotehost.Sessions(host)
		if err != nil || snapshot.Matched != len(snapshot.Sessions) {
			return Load{}
		}
		for _, session := range snapshot.Sessions {
			if session.Running {
				live++
			}
		}
	}
	return Load{
		Name: name, LiveAgents: live,
		Saturated: options.CPUPercent != nil && *options.CPUPercent >= SaturatedCPU,
		Steering:  options.Steering, Directory: options.Directory,
	}
}

// Choose returns the worker a new session should run on, or "" for this
// machine. A saturated machine yields to an unsaturated one; between two
// machines in the same state, the one with fewer live agents wins, and a tie
// stays here. eligible filters out workers the caller cannot use, such as one
// whose launch grant was removed since its load was read; nil accepts all.
func Choose(local Load, workers []Load, eligible func(string) bool) string {
	best := local
	best.Name = ""
	for _, worker := range workers {
		if worker.Name == "" || (eligible != nil && !eligible(worker.Name)) {
			continue
		}
		if (worker.Saturated == best.Saturated && worker.LiveAgents < best.LiveAgents) || (best.Saturated && !worker.Saturated) {
			best = worker
		}
	}
	return best.Name
}
