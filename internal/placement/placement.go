// Package placement decides which machine a new agent session should run on:
// this board or one of the workers that granted it remote launch. The board's
// auto launch, the New Session card's suggestion and an agent's create_session
// all ask the same question, so they share this one answer.
package placement

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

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
	// Providers are the providers the worker offers a launch of the CLI
	// asked about; one too old to take a launch's provider offers none.
	Providers []string
	// CPUPercent is the reading Saturated came from, when CPUKnown.
	CPUPercent float64
	CPUKnown   bool
}

// Local is this machine's load from its own CPU reading and live agent count.
// cpuKnown is false when the board has no CPU reading yet; an unknown reading
// never counts as saturated.
func Local(liveAgents int, cpuPercent float64, cpuKnown bool) Load {
	return Load{
		LiveAgents: liveAgents, Saturated: cpuKnown && cpuPercent >= SaturatedCPU,
		CPUPercent: cpuPercent, CPUKnown: cpuKnown,
	}
}

// Offers reports whether a launch on the worker may name provider.
func (l Load) Offers(provider string) bool { return slices.Contains(l.Providers, provider) }

// String is the load as a log or a create result words it.
func (l Load) String() string {
	cpu := "cpu unknown"
	if l.CPUKnown {
		cpu = fmt.Sprintf("cpu %.0f%%", l.CPUPercent)
		if l.Saturated {
			cpu += " (saturated)"
		}
	}
	return fmt.Sprintf("%s, %d live agents", cpu, l.LiveAgents)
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
//
// The answers are last-known loads: a worker asked for the first time,
// or not asked within the usable window, is asked synchronously — once.
// After that an auto placement decides from the reading the last ask
// brought back and refreshes it in the background, rather than holding
// every launch for an SSH round trip (see cachedLoad). A launch that
// names its worker outright does not use this: ReadLoad asks
// synchronously, because there the answer decides whether the launch
// may go there at all.
func ReadLoads(configDir string, hosts map[string]config.Host, names []string, tool string) []Load {
	loads, _ := ReadLoadsExplained(configDir, hosts, names, tool)
	return loads
}

// ReadLoadsExplained is ReadLoads with, beside each zero Load, why that
// worker cannot take the session.
func ReadLoadsExplained(configDir string, hosts map[string]config.Host, names []string, tool string) ([]Load, []error) {
	loads := make([]Load, len(names))
	errs := make([]error, len(names))
	var workers sync.WaitGroup
	for i, name := range names {
		host := hosts[name]
		workers.Go(func() {
			loads[i], errs[i] = cachedLoad(configDir, name, host, tool)
		})
	}
	workers.Wait()
	return loads, errs
}

// ReadLoad asks one worker, synchronously and uncached, how busy it is
// and whether it can run tool, and remembers the answer for the
// last-known loads. It is the explicit host's read: the launch is going
// there or refused, so its answer cannot be last month's.
func ReadLoad(configDir, name string, host config.Host, tool string) (Load, error) {
	key := loadKey(configDir, name, tool)
	ticket := beginAsk(key)
	load, err := fetchLoad(configDir, name, host, tool)
	loadCache.Lock()
	storeLoadLocked(key, ticket, load, err)
	loadCache.Unlock()
	return load, err
}

// Invalidate drops a worker's remembered loads, so the next auto
// placement asks again instead of trusting a reading a failed launch
// just disproved. A launch that reaches a worker whose load said
// available and is refused there has learned the load is wrong.
func Invalidate(name string) {
	loadCache.Lock()
	defer loadCache.Unlock()
	matches := func(key string) bool { return strings.Contains(key, "\x00"+name+"\x00") }
	for key := range loadCache.entries {
		if matches(key) {
			delete(loadCache.entries, key)
		}
	}
	// An ask still in flight began before the launch disproved its
	// worker; marking the invalidation newer than its ticket makes its
	// answer land nowhere.
	loadCache.seq++
	for key := range loadCache.latest {
		if matches(key) {
			loadCache.latest[key] = loadCache.seq
		}
	}
}

// The windows a last-known load is trusted for. Fresh is served without
// a refresh on its account; past fresh and within usable it is served
// while one refresh runs in the background. Past usable — or never
// asked — the worker is asked synchronously, once, and that answer
// serves until it ages out the same way. A failure is remembered for
// the usable window too, so a worker that is down costs one background
// retry a minute rather than every launch its connect timeout.
const (
	loadFreshFor  = time.Minute
	loadUsableFor = 5 * time.Minute
)

// fetchLoad is one synchronous ask, replaced in tests so no placement
// test reaches SSH.
var fetchLoad = readLoad

type loadEntry struct {
	load Load
	err  error
	at   time.Time
}

// Every ask and invalidation takes the next ticket from seq, so tickets
// order them by when they began. latest holds each key's ticket of the
// newest answer stored or invalidation made; an answer is kept only if
// its ask began after that, so neither an answer a failed launch
// disproved nor one from an ask older than a stored answer overwrites
// the newer state, whichever finishes first.
var loadCache = struct {
	sync.Mutex
	entries  map[string]loadEntry
	inflight map[string]bool
	seq      uint64
	latest   map[string]uint64
}{
	entries:  map[string]loadEntry{},
	inflight: map[string]bool{},
	latest:   map[string]uint64{},
}

// refreshes tracks background refreshes, so a test can wait for one to
// land before it resets the cache.
var refreshes sync.WaitGroup

// loadKey names one worker's remembered load for one tool under one
// board's config directory: two boards in one process (a test's, or a
// board beside a scratch board) never serve each other's readings.
func loadKey(configDir, name, tool string) string {
	return configDir + "\x00" + name + "\x00" + tool
}

// beginAsk records that an ask for key is starting and returns its
// ticket, which orders it against every other ask and invalidation.
func beginAsk(key string) uint64 {
	loadCache.Lock()
	defer loadCache.Unlock()
	return beginAskLocked(key)
}

func beginAskLocked(key string) uint64 {
	loadCache.seq++
	if _, ok := loadCache.latest[key]; !ok {
		// Listed so an invalidation finds the key while the ask is out.
		loadCache.latest[key] = 0
	}
	return loadCache.seq
}

// storeLoadLocked remembers an answer from the ask holding ticket,
// unless an invalidation or an answer from a later ask came first.
func storeLoadLocked(key string, ticket uint64, load Load, err error) {
	if ticket < loadCache.latest[key] {
		return
	}
	loadCache.latest[key] = ticket
	loadCache.entries[key] = loadEntry{load: load, err: err, at: time.Now()}
}

// cachedLoad is one worker's last-known load for tool. A fresh or
// usable-stale entry is served at once, the stale one refreshing in the
// background; a missing or expired entry is asked synchronously.
func cachedLoad(configDir, name string, host config.Host, tool string) (Load, error) {
	key := loadKey(configDir, name, tool)
	loadCache.Lock()
	entry, ok := loadCache.entries[key]
	loadCache.Unlock()

	if ok {
		age := time.Since(entry.at)
		switch {
		case age < loadFreshFor:
			return entry.load, entry.err
		case age < loadUsableFor:
			refreshLoadAsync(configDir, name, host, tool)
			return entry.load, entry.err
		}
	}
	return ReadLoad(configDir, name, host, tool)
}

// refreshLoadAsync asks one worker off the launch path, at most one
// ask per worker and tool at a time however many launches overlap it.
func refreshLoadAsync(configDir, name string, host config.Host, tool string) {
	key := loadKey(configDir, name, tool)
	loadCache.Lock()
	if loadCache.inflight[key] {
		loadCache.Unlock()
		return
	}
	loadCache.inflight[key] = true
	ticket := beginAskLocked(key)
	loadCache.Unlock()

	refreshes.Go(func() {
		load, err := fetchLoad(configDir, name, host, tool)
		loadCache.Lock()
		storeLoadLocked(key, ticket, load, err)
		delete(loadCache.inflight, key)
		loadCache.Unlock()
	})
}

func readLoad(configDir, name string, host config.Host, tool string) (Load, error) {
	options, err := remotehost.LaunchOptions(configDir, host)
	if err != nil {
		return Load{}, err
	}
	if !slices.Contains(options.Tools, tool) {
		return Load{}, fmt.Errorf("cannot run %s", tool)
	}
	live := 0
	if options.LiveAgents != nil {
		live = *options.LiveAgents
		if live < 0 {
			return Load{}, errors.New("reported a negative live agent count")
		}
	} else {
		// Older workers still report live panes through their session list.
		snapshot, err := remotehost.Sessions(host)
		if err != nil {
			return Load{}, err
		}
		if snapshot.Matched != len(snapshot.Sessions) {
			return Load{}, errors.New("listed only some of its sessions")
		}
		for _, session := range snapshot.Sessions {
			if session.Running {
				live++
			}
		}
	}
	load := Load{
		Name: name, LiveAgents: live,
		Steering: options.Steering, Directory: options.Directory, Providers: options.Providers[tool],
	}
	if options.CPUPercent != nil {
		load.CPUPercent, load.CPUKnown = *options.CPUPercent, true
		load.Saturated = load.CPUPercent >= SaturatedCPU
	}
	return load, nil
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
