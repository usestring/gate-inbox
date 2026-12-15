package placement

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
)

// stubFetch replaces the synchronous worker ask with a counter-backed
// stub answering load, and restores the real ask and an empty cache
// when the test ends.
func stubFetch(t *testing.T, load Load, err error) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	old := fetchLoad
	fetchLoad = func(string, string, config.Host, string) (Load, error) {
		calls.Add(1)
		return load, err
	}
	resetCache()
	t.Cleanup(func() {
		fetchLoad = old
		resetCache()
	})
	return &calls
}

// resetCache waits for any background refresh to land, so none writes
// into the next test's cache, then empties the cache.
func resetCache() {
	refreshes.Wait()
	loadCache.Lock()
	loadCache.entries = map[string]loadEntry{}
	loadCache.inflight = map[string]bool{}
	loadCache.seq = 0
	loadCache.latest = map[string]uint64{}
	loadCache.Unlock()
}

func seedEntry(configDir, name, tool string, load Load, err error, age time.Duration) {
	loadCache.Lock()
	defer loadCache.Unlock()
	loadCache.entries[loadKey(configDir, name, tool)] = loadEntry{load: load, err: err, at: time.Now().Add(-age)}
}

// waitEntry polls until the cache holds an entry for name/tool stamped
// at or after after.
func waitEntry(t *testing.T, configDir, name, tool string, after time.Time) loadEntry {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		loadCache.Lock()
		e, ok := loadCache.entries[loadKey(configDir, name, tool)]
		loadCache.Unlock()
		if ok && !e.at.Before(after) {
			return e
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("background refresh never landed")
	return loadEntry{}
}

var workerHost = config.Host{SSH: "worker", LaunchTokenFile: "tok"}

func TestCachedLoadServesAFreshEntryWithoutAsking(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 9}, nil)
	seeded := Load{Name: "worker", LiveAgents: 2}
	seedEntry("", "worker", "claude", seeded, nil, 10*time.Second)

	load, err := cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 2 {
		t.Fatalf("cachedLoad = %+v, %v; want the fresh reading", load, err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("worker asked %d times for a fresh entry, want none", got)
	}
}

// A worker never asked is asked synchronously, once: the first
// placement decides on a real answer, and the reading then serves
// without another ask.
func TestCachedLoadAsksAnUnaskedWorkerOnce(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 4}, nil)

	load, err := cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 4 {
		t.Fatalf("first read = %+v, %v; want the synchronous ask's answer", load, err)
	}
	load, err = cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 4 {
		t.Fatalf("second read = %+v, %v; want the remembered answer", load, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("worker asked %d times, want the one synchronous ask", got)
	}
}

func TestCachedLoadServesStaleWhileRefreshing(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 7}, nil)
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, 2*time.Minute)
	seededAt := time.Now()

	load, err := cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 2 {
		t.Fatalf("stale read = %+v, %v; want the last-known reading served at once", load, err)
	}
	e := waitEntry(t, "", "worker", "claude", seededAt)
	if e.load.LiveAgents != 7 {
		t.Fatalf("refreshed entry = %+v, want the new answer", e.load)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("worker asked %d times, want one background refresh", got)
	}
}

// Past the usable window the reading is asked again synchronously
// rather than trusted: the place it reported may have filled since.
func TestCachedLoadAsksAgainPastTheUsableWindow(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 1}, nil)
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, loadUsableFor+time.Minute)

	load, err := cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 1 {
		t.Fatalf("expired read = %+v, %v; want a fresh ask's answer", load, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("worker asked %d times, want the one synchronous ask", got)
	}
}

func TestCachedLoadServesAFreshFailureWithoutAsking(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 1}, nil)
	seedEntry("", "worker", "claude", Load{}, errors.New("ssh: connect timeout"), 10*time.Second)

	load, err := cachedLoad("", "worker", workerHost, "claude")
	if load.Name != "" || err == nil || calls.Load() != 0 {
		t.Fatalf("fresh failure = %+v, %v after %d asks; want the remembered failure, no ask", load, err, calls.Load())
	}
}

func TestCachedLoadRefreshesOnceAtATime(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var calls atomic.Int32
	old := fetchLoad
	fetchLoad = func(string, string, config.Host, string) (Load, error) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return Load{Name: "worker", LiveAgents: 3}, nil
	}
	resetCache()
	t.Cleanup(func() {
		fetchLoad = old
		resetCache()
	})
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, 2*time.Minute)

	for range 5 {
		load, err := cachedLoad("", "worker", workerHost, "claude")
		if err != nil || load.LiveAgents != 2 {
			t.Fatalf("stale read = %+v, %v; want the last-known reading", load, err)
		}
	}
	<-started
	if got := calls.Load(); got != 1 {
		t.Fatalf("overlapping reads asked %d times, want one refresh in flight", got)
	}
	close(release)
	refreshes.Wait()
}

// gatedFetch replaces the worker ask with one that answers load only
// once release is closed, signalling started when it begins.
func gatedFetch(t *testing.T, load Load) (started, release chan struct{}) {
	t.Helper()
	started, release = make(chan struct{}, 1), make(chan struct{})
	old := fetchLoad
	fetchLoad = func(string, string, config.Host, string) (Load, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return load, nil
	}
	resetCache()
	t.Cleanup(func() {
		fetchLoad = old
		resetCache()
	})
	return started, release
}

// A refresh begun before a failed launch invalidated its worker must
// not restore the disproved reading when it lands.
func TestInvalidateDiscardsARefreshInFlight(t *testing.T) {
	started, release := gatedFetch(t, Load{Name: "worker", LiveAgents: 3})
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, 2*time.Minute)

	cachedLoad("", "worker", workerHost, "claude")
	<-started
	Invalidate("worker")
	close(release)
	refreshes.Wait()

	loadCache.Lock()
	_, ok := loadCache.entries[loadKey("", "worker", "claude")]
	loadCache.Unlock()
	if ok {
		t.Fatal("a refresh begun before Invalidate restored its reading")
	}
}

// A refresh begun before an explicit ReadLoad must not overwrite that
// newer answer when it lands.
func TestARefreshDoesNotOverwriteANewerRead(t *testing.T) {
	started, release := gatedFetch(t, Load{Name: "worker", LiveAgents: 3})
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, 2*time.Minute)

	cachedLoad("", "worker", workerHost, "claude")
	<-started
	fetchLoad = func(string, string, config.Host, string) (Load, error) {
		return Load{Name: "worker", LiveAgents: 9}, nil
	}
	if load, err := ReadLoad("", "worker", workerHost, "claude"); err != nil || load.LiveAgents != 9 {
		t.Fatalf("ReadLoad = %+v, %v; want the newer answer", load, err)
	}
	close(release)
	refreshes.Wait()

	load, _ := cachedLoad("", "worker", workerHost, "claude")
	if load.LiveAgents != 9 {
		t.Fatalf("after an older refresh landed, cachedLoad = %+v; want the newer read kept", load)
	}
}

// An explicit ReadLoad begun while a refresh is out keeps its answer
// even when the older refresh lands first.
func TestANewerReadOutlivesAnOlderRefreshLandingFirst(t *testing.T) {
	started, releaseRefresh := gatedFetch(t, Load{Name: "worker", LiveAgents: 3})
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, 2*time.Minute)

	cachedLoad("", "worker", workerHost, "claude")
	<-started
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	fetchLoad = func(string, string, config.Host, string) (Load, error) {
		close(readStarted)
		<-releaseRead
		return Load{Name: "worker", LiveAgents: 9}, nil
	}
	read := make(chan Load)
	go func() {
		load, _ := ReadLoad("", "worker", workerHost, "claude")
		read <- load
	}()
	<-readStarted
	close(releaseRefresh)
	refreshes.Wait()
	close(releaseRead)
	if load := <-read; load.LiveAgents != 9 {
		t.Fatalf("ReadLoad = %+v; want its own answer", load)
	}

	load, _ := cachedLoad("", "worker", workerHost, "claude")
	if load.LiveAgents != 9 {
		t.Fatalf("after the newer read landed last, cachedLoad = %+v; want its answer kept", load)
	}
}

func TestReadLoadAsksAndRemembers(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 6}, nil)
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, time.Second)

	load, err := ReadLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 6 || calls.Load() != 1 {
		t.Fatalf("ReadLoad = %+v, %v after %d asks; want a fresh synchronous ask", load, err, calls.Load())
	}
	load, _ = cachedLoad("", "worker", workerHost, "claude")
	if load.LiveAgents != 6 || calls.Load() != 1 {
		t.Fatalf("after ReadLoad, cachedLoad = %+v after %d asks; want its answer remembered", load, calls.Load())
	}
}

func TestInvalidateDropsAWorkersLoads(t *testing.T) {
	calls := stubFetch(t, Load{Name: "worker", LiveAgents: 8}, nil)
	seedEntry("", "worker", "claude", Load{Name: "worker", LiveAgents: 2}, nil, time.Second)
	seedEntry("", "worker", "codex", Load{Name: "worker", LiveAgents: 2}, nil, time.Second)
	seedEntry("", "other", "claude", Load{Name: "other", LiveAgents: 2}, nil, time.Second)

	Invalidate("worker")

	loadCache.Lock()
	_, workerClaude := loadCache.entries[loadKey("", "worker", "claude")]
	_, workerCodex := loadCache.entries[loadKey("", "worker", "codex")]
	_, other := loadCache.entries[loadKey("", "other", "claude")]
	loadCache.Unlock()
	if workerClaude || workerCodex || !other {
		t.Fatalf("after Invalidate: worker claude=%v codex=%v other=%v, want only other kept", workerClaude, workerCodex, other)
	}
	load, err := cachedLoad("", "worker", workerHost, "claude")
	if err != nil || load.LiveAgents != 8 || calls.Load() != 1 {
		t.Fatalf("read after invalidate = %+v, %v after %d asks; want a fresh synchronous ask", load, err, calls.Load())
	}
}
