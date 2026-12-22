package debugserver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"time"
)

// The pprof listener answers whoever asks, while somebody is asking. A
// regression is usually noticed after it has landed, though, and by then the
// board that had it has often been restarted onto something else. So a board
// can also keep its own record: every so often it writes a short CPU profile
// and a heap profile -- the same profiles the listener serves -- into a
// directory, and keeps a week of them. `go tool pprof -diff_base` across two
// builds' files then says what changed.
//
// It is off unless ProfileEnv names a directory, and costs nothing then.
// On, it profiles CPU for cpuWindow out of every interval: about one percent
// of the board's CPU for those ten seconds, which over the default interval
// is a few hundredths of a percent.
const (
	// ProfileEnv is the directory to write profiles into. Unset or empty --
	// the default -- writes nothing.
	ProfileEnv = "GATE_INBOX_PROFILE_DIR"
	// ProfileEveryEnv is how often, as a Go duration; defaultEvery when
	// unset, and never less than minEvery.
	ProfileEveryEnv = "GATE_INBOX_PROFILE_EVERY"

	defaultEvery = 15 * time.Minute
	// minEvery keeps the CPU window a small share of the interval: a
	// profile every ten seconds would be profiling the whole time.
	minEvery  = time.Minute
	cpuWindow = 10 * time.Second
	// keepFor is how long a profile is kept; older ones are removed as new
	// ones are written.
	keepFor = 7 * 24 * time.Hour
)

// profileKinds prefix the files this package writes, the last being a
// profile still being written, or one a crash left half-written. Pruning
// removes only files carrying one, so a directory shared with anything else
// loses nothing it did not write.
var profileKinds = []string{"cpu-", "heap-", ".profile-"}

// Profiles is a running periodic profiler.
type Profiles struct {
	dir   string
	every time.Duration
	stop  chan struct{}
	done  chan struct{}
}

// Dir is the directory profiles go to, or "" when profiling is off.
func (p *Profiles) Dir() string {
	if p == nil {
		return ""
	}
	return p.dir
}

// Every is how often a profile is taken.
func (p *Profiles) Every() time.Duration {
	if p == nil {
		return 0
	}
	return p.every
}

// Close stops profiling, discarding a CPU profile still being taken, and
// waits for the profiler to finish. It is safe on a nil Profiles.
func (p *Profiles) Close() {
	if p == nil {
		return
	}
	close(p.stop)
	<-p.done
}

// StartProfiles starts writing profiles into dir every interval, or returns
// (nil, nil) when dir is empty. every is a Go duration, empty for the default.
func StartProfiles(dir, every string) (*Profiles, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	interval := defaultEvery
	if every = strings.TrimSpace(every); every != "" {
		parsed, err := time.ParseDuration(every)
		if err != nil {
			return nil, fmt.Errorf("%s=%q: %w", ProfileEveryEnv, every, err)
		}
		if parsed < minEvery {
			return nil, fmt.Errorf("%s=%q: profiles are taken at most once a %v", ProfileEveryEnv, every, minEvery)
		}
		interval = parsed
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("%s=%q: %w", ProfileEnv, dir, err)
	}
	// A profile holds the board's function names and allocation sites, which
	// are nobody else's business on a shared machine.
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", ProfileEnv, err)
	}
	return startProfiles(abs, interval, cpuWindow), nil
}

func startProfiles(dir string, every, window time.Duration) *Profiles {
	p := &Profiles{dir: dir, every: every, stop: make(chan struct{}), done: make(chan struct{})}
	go p.run(window)
	return p
}

func (p *Profiles) run(window time.Duration) {
	defer close(p.done)
	ticker := time.NewTicker(p.every)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
		}
		if !p.round(time.Now(), window) {
			return
		}
	}
}

// round takes one CPU profile and one heap profile, then prunes. It reports
// false when Close interrupted it. Each step that fails is skipped rather
// than retried: the next round is the retry.
func (p *Profiles) round(now time.Time, window time.Duration) bool {
	stamp := now.UTC().Format("20060102T150405Z")
	if !p.cpu(filepath.Join(p.dir, "cpu-"+stamp+".pprof"), window) {
		return false
	}
	_ = p.write(filepath.Join(p.dir, "heap-"+stamp+".pprof"), func(f *os.File) error {
		return pprof.Lookup("heap").WriteTo(f, 0)
	})
	prune(p.dir, now.Add(-keepFor))
	return true
}

// cpu profiles for window into path. Only one CPU profile can run in a
// process, so a round that finds one already running -- an operator pulling
// one from the listener -- skips its own rather than disturbing theirs.
func (p *Profiles) cpu(path string, window time.Duration) bool {
	interrupted := false
	_ = p.write(path, func(f *os.File) error {
		if err := pprof.StartCPUProfile(f); err != nil {
			return err
		}
		timer := time.NewTimer(window)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-p.stop:
			interrupted = true
		}
		pprof.StopCPUProfile()
		if interrupted {
			return errInterrupted
		}
		return nil
	})
	return !interrupted
}

var errInterrupted = errors.New("profiling stopped")

// write writes a profile to a temporary file and renames it into place, so a
// file under a profile's name is always a whole profile.
func (p *Profiles) write(path string, fill func(*os.File) error) error {
	f, err := os.CreateTemp(p.dir, ".profile-*.pprof")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := fill(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// prune removes the profiles this package wrote that are older than before.
func prune(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".pprof") || !hasKind(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(before) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func hasKind(name string) bool {
	for _, kind := range profileKinds {
		if strings.HasPrefix(name, kind) {
			return true
		}
	}
	return false
}
