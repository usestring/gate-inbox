package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v4/load"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/opencode"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/store"
)

// standbyWarmInterval is how often the warmer looks for work: a spare
// moment to start the next standby in, or a dead one to clear.
const standbyWarmInterval = 20 * time.Second

// startWarmStandby keeps one warmed OpenCode server ready for the next
// session on the default provider while the standby experiment is on.
// It warms one only when the machine has spare CPU: a cold start is
// seconds of busy work, and warming into an already saturated box
// would slow the sessions it means to speed up. The returned stop
// ends the loop; a warmed server is the supervisor verb's to end (it
// is bound to the board's liveness), not this loop's.
func startWarmStandby(dir string, cfg config.Config, st *store.Store, exe string) func() {
	ctx, cancel := context.WithCancel(context.Background())
	go warmStandbyLoop(ctx, dir, cfg, st, exe)
	return cancel
}

func warmStandbyLoop(ctx context.Context, dir string, cfg config.Config, st *store.Store, exe string) {
	ticker := time.NewTicker(standbyWarmInterval)
	defer ticker.Stop()
	var warmingSince, cooldownUntil time.Time
	var warming int // the supervisor of the warm this loop last started
	// The first look is taken at once rather than an interval in: a
	// restarted board may have adopted a standby an earlier run warmed,
	// and retires it before a launch comes along.
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		if !st.OpenCodeStandbyEnabled() {
			warmingSince = time.Time{}
			continue
		}
		if state, ok := opencode.StandbyStateAt(dir); ok && state.Alive(ctx) {
			if ownStandby(state, standbyProvider(cfg), warming) {
				warmingSince = time.Time{}
				continue
			}
			logging.Info("retiring an OpenCode standby this board did not warm", "provider", state.Provider, "pid", state.PID)
			opencode.RetireStandby(dir, state.PID)
		} else if ok {
			opencode.RemoveStandby(dir, state.PID)
		}
		if !warmingSince.IsZero() && opencode.StandbyClaimedFrom(dir, warming) {
			// A session claimed the warm before this loop saw it
			// recorded: it worked, and the next one is due now.
			warmingSince = time.Time{}
		}
		if !warmingSince.IsZero() {
			// A warm in flight records itself within seconds. One
			// that has had over a minute, unrecorded and unclaimed,
			// has failed without a trace (its supervisor exited):
			// back off rather than paying a cold start every
			// interval into the same failure.
			if time.Since(warmingSince) < time.Minute {
				continue
			}
			warmingSince = time.Time{}
			cooldownUntil = time.Now().Add(5 * time.Minute)
			logging.Warn("OpenCode standby warm produced no server; backing off", "provider", standbyProvider(cfg))
			continue
		}
		if time.Now().Before(cooldownUntil) {
			continue
		}
		provider := standbyProvider(cfg)
		if provider == "" || !spareCPU() {
			continue
		}
		supervisor, err := warmStandbyOnce(ctx, dir, cfg, exe, provider)
		if err != nil {
			logging.Warn("could not warm an OpenCode standby server", "provider", provider, "err", err)
			cooldownUntil = time.Now().Add(5 * time.Minute)
			continue
		}
		warmingSince, warming = time.Now(), supervisor
	}
}

// ownStandby is whether the recorded standby is one this warmer may
// keep: on the provider it warms for, and started by it (warming is the
// supervisor it last started). Only such a standby is known to carry
// this board run's profile and key. One an earlier run left, adopted
// across a restart, may carry neither: its key could have been rotated
// since, which only resolving the key again would show. Retiring it
// costs one warm; a launch refuses a mismatched one anyway
// (ClaimStandby compares both), so kept it could only hold its memory
// until its TTL.
func ownStandby(state opencode.StandbyState, provider string, warming int) bool {
	return provider != "" && state.Provider == provider && warming > 0 && state.Supervisor == warming
}

// standbyProvider is the provider a warmed server must load: the one
// the opencode tool block names, or the build's previewed default for
// it. An explicit "none" (the own login) warms nothing, as those
// launches attach to the shared server instead.
func standbyProvider(cfg config.Config) string {
	if name := strings.TrimSpace(cfg.Tools["opencode"].Provider); name == providers.None {
		return ""
	} else if name != "" {
		return name
	}
	return providers.PreviewDefault("opencode")
}

// spareCPU reports whether the machine has a core to spare: the
// one-minute load is below the core count.
func spareCPU() bool {
	avg, err := load.Avg()
	return err == nil && avg.Load1 < float64(runtime.NumCPU())
}

// warmStandbyOnce mints the provider wiring a standby server starts
// with (its inline config and the keeper-held key, as a launch would
// get them) and starts its supervisor verb detached, as the shared
// server's supervisor is started. The verb records the standby once
// the provider has loaded. It returns the supervisor's pid, which a
// claim of the standby names (opencode.StandbyClaimedFrom).
func warmStandbyOnce(ctx context.Context, dir string, cfg config.Config, exe, provider string) (int, error) {
	profile, ok := cfg.Providers[provider]
	if !ok {
		return 0, fmt.Errorf("provider %q is not configured", provider)
	}
	tool := cfg.Tools["opencode"]
	bin := strings.TrimSpace(tool.Command)
	if bin == "" {
		bin = "opencode"
	}
	hooksDir := filepath.Join(dir, "hooks")
	// A launch inherits the board's inline config (inheritParentEnv) and
	// wiring adds the provider to it; the standby starts from the same
	// one, so a session claiming it keeps the operator's settings.
	env := map[string]string{}
	if inherited := os.Getenv(providers.OpencodeConfigContentEnv); inherited != "" {
		env[providers.OpencodeConfigContentEnv] = inherited
	}
	if _, err := providers.Wire(providers.Request{
		Name: provider, Provider: profile, ToolName: "opencode", Tool: tool,
		Command: bin, Env: env, SessionID: "opencode-standby", HooksDir: hooksDir,
	}); err != nil {
		return 0, err
	}
	generic, err := mcpreg.SharedServerConfig(exe, hooksDir)
	if err != nil {
		return 0, err
	}
	serverEnv, err := opencode.StandbyEnv(os.Environ(), generic)
	if err != nil {
		return 0, err
	}
	serverEnv = append(serverEnv,
		providers.OpencodeConfigContentEnv+"="+env[providers.OpencodeConfigContentEnv],
		extension.ProviderKeyEnv+"="+env[extension.ProviderKeyEnv],
	)
	logPath := filepath.Join(dir, "opencode-standby-serve.log")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `"$0" "$1" --home "$2" --config "$3" --provider "$4" --fingerprint "$5" -- "$6" </dev/null >>"$7" 2>&1 & echo $!`,
		exe, opencode.StandbyVerb, dir, generic, provider, standbyFingerprint(cfg, provider, env[extension.ProviderKeyEnv]), bin, logPath)
	cmd.Env = serverEnv
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("start standby supervisor: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("start standby supervisor: no pid in %q", out)
	}
	logging.Info("warming an OpenCode standby server", "provider", provider, "supervisor", pid)
	return pid, nil
}
