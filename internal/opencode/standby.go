package opencode

// A standby server is a private opencode server started before any
// session asks for it, with one provider already loaded: the board
// warms one when the machine has spare CPU and the standby experiment
// is on, and the next session launched on that provider claims it
// instead of cold-starting a server of its own in its pane. The claim
// is the state file's atomic rename, so exactly one launch takes a
// standby; the claiming session then runs on it alone, as on a private
// server, and ends it when its TUI exits.
//
// A standby carries the provider's key for the one session it starts:
// the key is the keeper-held one every launch on the provider already
// shares within a board run, but a session's tracking headers are its
// own, so a tracked launch never claims a standby (the launch command
// says so by omitting --standby), and neither does a profile-restricted
// or skip-permissions launch, whose server config a warmed generic
// server cannot carry.
//
// The board warms one only while such launches are happening: each one
// touches a demand marker (TouchStandbyDemand), and a board that has
// seen none for StandbyDemandWindow warms nothing and retires what it
// had warmed. The first launch after a quiet spell cold-starts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// StandbyVerb is the gate-inbox verb that supervises a standby server.
const StandbyVerb = "opencode-standby-serve"

// StandbyHelperKind is the board-helper kind supervisor pid records
// itself under. Each standby has a kind of its own: a restarted board
// keeps only the newest helper of a kind (boardhelper.Adopt), which
// would end a claimed standby, and the session on it, once the warmer
// had started its replacement.
func StandbyHelperKind(pid int) string {
	return fmt.Sprintf("%s-%d", StandbyVerb, pid)
}

// standbyStateName is the file under the board home naming the warmed
// server; standbyLogName is its server's log.
const (
	standbyStateName = "opencode-standby.json"
	standbyLogName   = "opencode-standby.log"
)

// standbyTTL bounds how long an unclaimed standby holds its memory
// waiting for a launch. A claimed one is the session's until its TUI
// exits, however long that takes.
const standbyTTL = 30 * time.Minute

// StandbyState is the warmed server as the supervisor recorded it.
type StandbyState struct {
	PID        int    `json:"pid"`
	URL        string `json:"url"`
	Password   string `json:"password"`
	Supervisor int    `json:"supervisor,omitempty"`
	Provider   string `json:"provider"`
	// Fingerprint sums the provider wiring the server loaded (the
	// profile, the opencode tool block and the key, as the warmer read
	// them). A standby adopted across a board restart may have loaded a
	// profile the operator has since changed, or a key since rotated,
	// so a claim checks this, not only the provider's name.
	Fingerprint string `json:"fingerprint,omitempty"`
}

func (s StandbyState) server() Server {
	return Server{PID: s.PID, URL: s.URL, Password: s.Password, Supervisor: s.Supervisor}
}

// Alive is the recorded server still running and answering.
func (s StandbyState) Alive(ctx context.Context) bool {
	return s.server().alive(ctx)
}

func standbyStatePath(home string) string {
	return filepath.Join(home, standbyStateName)
}

func standbyClaimedPath(home string, pid int) string {
	return filepath.Join(home, fmt.Sprintf("opencode-standby.%d.claimed", pid))
}

// standbyLastClaimPath names the supervisor of the standby last
// claimed. It outlives the claimed file, which goes when the session
// ends, so a warmer can tell a warm claimed between its looks (even
// one claimed and ended there) from a warm that failed.
func standbyLastClaimPath(home string) string {
	return filepath.Join(home, "opencode-standby.last-claim")
}

// StandbyDemandWindow is how long one launch that could claim a standby
// keeps the board warming them. A launch after it has passed
// cold-starts, and its touch opens the window again.
const StandbyDemandWindow = 3 * time.Hour

// standbyDemandPath is the marker whose modification time is the last
// launch that could have claimed a standby. Only its time is read, so
// the warmer's check is one stat.
func standbyDemandPath(home string) string {
	return filepath.Join(home, "opencode-standby.demand")
}

// TouchStandbyDemand records a launch that could claim a standby, whether
// or not one is ready for it, so the warmer keeps one ready for the next.
// It is the launch's own pane that calls it, so every path that starts
// or revives such a session counts.
func TouchStandbyDemand(home string) error {
	path := standbyDemandPath(home)
	now := time.Now()
	err := os.Chtimes(path, now, now)
	if errors.Is(err, fs.ErrNotExist) {
		err = writeWhole(path, nil, 0o600)
	}
	return err
}

// StandbyWanted reports whether a launch that could claim a standby has
// happened within window of now: one stat of the demand marker, and no
// marker is no demand.
func StandbyWanted(home string, window time.Duration, now time.Time) bool {
	info, err := os.Stat(standbyDemandPath(home))
	return err == nil && now.Sub(info.ModTime()) < window
}

// RetireIdleStandby ends the unclaimed standby recorded in home, when one
// is: a warmer with no demand left for it. A recorded server that is no
// longer running is only forgotten. A claimed standby is not recorded
// any more, so the session on it keeps it. It returns the standby it
// found, if any: only a recorded one costs more than a missing file.
func RetireIdleStandby(ctx context.Context, home string) (StandbyState, bool) {
	st, ok := StandbyStateAt(home)
	if !ok {
		return StandbyState{}, false
	}
	if st.Alive(ctx) {
		RetireStandby(home, st.PID)
	} else {
		RemoveStandby(home, st.PID)
	}
	return st, true
}

// StandbyClaimedFrom reports whether the last standby claimed was the
// one supervisor started: that warm succeeded and was taken, though the
// warmer never saw it recorded.
func StandbyClaimedFrom(home string, supervisor int) bool {
	if supervisor <= 0 {
		return false
	}
	raw, err := os.ReadFile(standbyLastClaimPath(home))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && pid == supervisor
}

// StandbyStateAt is the recorded standby, when one is recorded.
func StandbyStateAt(home string) (StandbyState, bool) {
	raw, err := os.ReadFile(standbyStatePath(home))
	if err != nil {
		return StandbyState{}, false
	}
	var st StandbyState
	if err := json.Unmarshal(raw, &st); err != nil || st.PID <= 0 || st.URL == "" || st.Password == "" || st.Provider == "" {
		return StandbyState{}, false
	}
	return st, true
}

// ClaimedStandbyPID reports whether pid is a standby server a session
// has claimed. Its claimed file lasts until the supervisor sees the
// server end, so a shell the server runs for its one session can name
// it as an ancestor, as one on the shared server names SharedServerPID.
func ClaimedStandbyPID(home string, pid int) bool {
	if pid <= 0 {
		return false
	}
	raw, err := os.ReadFile(standbyClaimedPath(home, pid))
	if err != nil {
		return false
	}
	var st StandbyState
	return json.Unmarshal(raw, &st) == nil && st.PID == pid
}

// RemoveStandby forgets the standby recorded for pid: a warmer
// clearing a dead standby before warming the next. It removes only
// the state file, never a claimed file: a claim in flight owns its
// file, and the supervisor removes it when its server ends.
func RemoveStandby(home string, pid int) {
	if st, ok := StandbyStateAt(home); ok && st.PID == pid {
		_ = os.Remove(standbyStatePath(home))
	}
}

// Standby is a claimed standby server: the session that claimed it runs
// on it alone and stops it when its TUI exits.
type Standby struct {
	StandbyState
	claimedPath string
}

// Server is the claimed server, to attach a session to as on the
// shared server.
func (s *Standby) Server() Server {
	return s.server()
}

// ClaimStandby takes the warmed standby for provider, when one is
// recorded, still serves that provider as fingerprint describes it, and
// is unclaimed. The claim is the state file's rename to its claimed
// name, so two launches racing for one standby cannot both have it. A
// standby that fails its checks is unclaimed again rather than
// half-used; one wired from another profile is left for the warmer to
// retire (RetireStandby).
func ClaimStandby(ctx context.Context, home, provider, fingerprint string) (*Standby, error) {
	st, ok := StandbyStateAt(home)
	if !ok {
		return nil, fmt.Errorf("opencode: no standby server recorded")
	}
	if st.Provider != provider {
		return nil, fmt.Errorf("opencode: standby serves %q, not %q", st.Provider, provider)
	}
	if st.Fingerprint != fingerprint {
		return nil, fmt.Errorf("opencode: standby for %q was wired from another profile", provider)
	}
	claimed := standbyClaimedPath(home, st.PID)
	if err := os.Rename(standbyStatePath(home), claimed); err != nil {
		return nil, fmt.Errorf("opencode: standby already claimed: %w", err)
	}
	sb := &Standby{StandbyState: st, claimedPath: claimed}
	srv := st.server()
	if !srv.alive(ctx) || !srv.ServesProvider(ctx, provider) {
		_ = os.Remove(claimed)
		return nil, fmt.Errorf("opencode: standby for %q is not serving", provider)
	}
	if st.Supervisor > 0 {
		_ = writeWhole(standbyLastClaimPath(home), []byte(strconv.Itoa(st.Supervisor)), 0o600)
	}
	return sb, nil
}

// RetireStandby ends the unclaimed standby recorded for pid: a warmer
// clearing one wired from a profile that has since changed. It takes
// the standby as a claim does, so a launch racing it cannot be handed
// the server being ended, and records no claim, since no session took
// the warm.
func RetireStandby(home string, pid int) {
	st, ok := StandbyStateAt(home)
	if !ok || st.PID != pid {
		return
	}
	claimed := standbyClaimedPath(home, st.PID)
	if err := os.Rename(standbyStatePath(home), claimed); err != nil {
		return
	}
	(&Standby{StandbyState: st, claimedPath: claimed}).Stop()
}

// Stop ends the claimed server, as Private.Stop ends a private one.
func (s *Standby) Stop() {
	if s.PID <= 0 {
		return
	}
	_ = syscall.Kill(s.PID, syscall.SIGTERM)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(s.PID, 0); err != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(s.PID, syscall.SIGKILL)
	if s.claimedPath != "" {
		_ = os.Remove(s.claimedPath)
	}
}

// OnStandby opens the session on a claimed standby server, as Shared
// does on the board's shared server.
func (a Attach) OnStandby(ctx context.Context, srv Server) ([]string, map[string]string, error) {
	return a.attachTo(ctx, srv)
}

// StandbyEnv is the environment a standby supervisor starts with: the
// shared server's trim, a fresh password, and whatever provider
// wiring (inline config, key) the caller appends for the server to
// load that provider from.
func StandbyEnv(environ []string, config string) ([]string, error) {
	password, err := newPassword()
	if err != nil {
		return nil, err
	}
	return serverEnv(environ, config, password), nil
}

// SuperviseStandby runs one standby server for provider, recorded with
// the warmer's fingerprint of its wiring, and keeps it
// until a session claims and ends it, the TTL runs out unclaimed, or
// ctx ends (the board going away, which the caller binds). It records
// the server in the standby state file once the provider has loaded,
// so a claim means warm, not merely listening.
func SuperviseStandby(ctx context.Context, home, bin, config, provider, fingerprint string) error {
	password := os.Getenv(PasswordEnv)
	if password == "" {
		return fmt.Errorf("opencode: standby supervisor started without a server password")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv, wait, err := runServer(ctx, home, standbyLogName, bin, config, password, "0")
	if err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- wait() }()
	cleanup := func() {
		RemoveStandby(home, srv.PID)
		_ = os.Remove(standbyClaimedPath(home, srv.PID))
	}
	// Warm means the provider has loaded, not only that the server
	// answers: a claim before that is the cold start again. The wait
	// is bounded like a private server's own: a provider that never
	// loads ends this standby rather than holding it unloaded.
	readyDeadline := time.Now().Add(30 * time.Second)
	for !srv.ServesProvider(ctx, provider) {
		select {
		case err := <-exited:
			cleanup()
			return fmt.Errorf("opencode: standby server exited at start: %v", err)
		case <-ctx.Done():
			cleanup()
			return nil
		case <-time.After(100 * time.Millisecond):
			if time.Now().After(readyDeadline) {
				cancel()
				cleanup()
				return fmt.Errorf("opencode: standby provider %q did not load within 30s", provider)
			}
		}
	}
	st := StandbyState{PID: srv.PID, URL: srv.URL, Password: password, Supervisor: os.Getpid(), Provider: provider, Fingerprint: fingerprint}
	raw, err := json.Marshal(st)
	if err != nil {
		cancel()
		return err
	}
	if err := writeWhole(standbyStatePath(home), raw, 0o600); err != nil {
		cancel()
		return err
	}
	claimed := false
	deadline := time.Now().Add(standbyTTL)
	for {
		select {
		case err := <-exited:
			// A claimed standby ending is its session ending it: not a
			// failure. An unclaimed one dying under the board is. The
			// claim is rechecked here rather than trusted to the poll:
			// a session can claim and end between two polls.
			if _, err := os.Stat(standbyClaimedPath(home, srv.PID)); err == nil {
				claimed = true
			}
			cleanup()
			if claimed || ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("opencode: standby server exited: %v", err)
		case <-ctx.Done():
			cleanup()
			return nil
		case <-time.After(500 * time.Millisecond):
			if claimed {
				continue
			}
			if _, err := os.Stat(standbyClaimedPath(home, srv.PID)); err == nil {
				claimed = true
				continue
			}
			if time.Now().After(deadline) {
				cancel()
			}
		}
	}
}
