package ui

import (
	"slices"
	"sync"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/status"
)

const autoHostSaturatedCPU = 90

type autoHost struct {
	name   string
	config config.Host
}

type autoHostLoad struct {
	name       string
	liveAgents int
	saturated  bool
}

func (m *Model) autoLaunchHosts() []autoHost {
	var hosts []autoHost
	for _, name := range m.launchHostNames() {
		hosts = append(hosts, autoHost{name: name, config: m.cfg.Hosts[name]})
	}
	return hosts
}

func readAutoHostLoads(configDir string, hosts []autoHost, tool string) []autoHostLoad {
	loads := make([]autoHostLoad, len(hosts))
	var workers sync.WaitGroup
	for i, host := range hosts {
		workers.Go(func() {
			options, err := remotehost.LaunchOptions(configDir, host.config)
			if err != nil || !slices.Contains(options.Tools, tool) {
				return
			}
			live := 0
			if options.LiveAgents != nil {
				live = *options.LiveAgents
				if live < 0 {
					return
				}
			} else {
				// Older workers still report live panes through their session list.
				snapshot, err := remotehost.Sessions(host.config)
				if err != nil || snapshot.Matched != len(snapshot.Sessions) {
					return
				}
				for _, session := range snapshot.Sessions {
					if session.Running {
						live++
					}
				}
			}
			loads[i] = autoHostLoad{
				name: host.name, liveAgents: live,
				saturated: options.CPUPercent != nil && *options.CPUPercent >= autoHostSaturatedCPU,
			}
		})
	}
	workers.Wait()
	return loads
}

func (m *Model) autoLaunchHost(hosts []autoHostLoad) string {
	best := autoHostLoad{saturated: m.snap.CPUOK && m.snap.CPUPercent >= autoHostSaturatedCPU}
	for _, session := range m.sessions {
		if !session.Archived && !m.isShell(session.Tool) && session.Status != status.Dead && session.Status != status.Hibernating {
			best.liveAgents++
		}
	}
	for _, host := range hosts {
		if host.name == "" || m.cfg.Hosts[host.name].LaunchTokenFile == "" {
			continue
		}
		if (host.saturated == best.saturated && host.liveAgents < best.liveAgents) || (best.saturated && !host.saturated) {
			best = host
		}
	}
	return best.name
}
