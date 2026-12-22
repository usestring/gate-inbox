package sessioncmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shirou/gopsutil/v4/process"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/opencode"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

var ErrUnmanagedCaller = errors.New("caller is not a Gate Inbox session")

type StopOptions struct {
	DryRun    bool
	Archive   bool
	Hibernate bool
}

type StopResult struct {
	CallerProofLine string  `json:"caller_proof_line,omitempty"`
	Managed         bool    `json:"managed"`
	Target          Session `json:"session"`
	DryRun          bool    `json:"dry_run"`
	Archive         bool    `json:"archive"`
	Hibernate       bool    `json:"hibernate,omitempty"`
	CallerProof     string  `json:"caller_proof,omitempty"`
}

// Stop leaves the lifecycle worker outside the pane it will end, so killing
// the caller cannot interrupt the end record or the extensions' kill notices.
// With archive the worker also files the row out of the active list once the
// session has ended: a session cannot archive itself through Archive, which
// would end its caller before the row is written.
func (s *Sessions) Stop(sessionID string, opts StopOptions) (StopResult, error) {
	if sessionID == "" {
		if _, err := os.Stat(filepath.Join(s.configDir, "state.db")); errors.Is(err, os.ErrNotExist) {
			return StopResult{}, ErrUnmanagedCaller
		} else if err != nil {
			return StopResult{}, err
		}
	}
	runtime, err := s.open()
	if err != nil {
		return StopResult{}, err
	}
	defer runtime.store.Close()
	target, err := runtime.stopCaller(sessionID)
	if err != nil {
		return StopResult{}, err
	}
	owned, err := runtime.paneAncestor(target)
	if err != nil {
		return StopResult{}, err
	}
	if !owned {
		if runtime.isOpencode(target.Tool) {
			target, err = runtime.sharedOpencodeTarget()
			if err != nil {
				return StopResult{}, err
			}
		} else if sessionID != "" && target.Tool == "codex" && target.AgentSessionID != os.Getenv("CODEX_THREAD_ID") {
			target, err = runtime.sharedCodexThreadTarget()
			if err != nil {
				return StopResult{}, err
			}
		}
	}
	pin, err := runtime.paneProcess(target)
	if err != nil {
		return StopResult{}, err
	}
	if opts.Hibernate {
		if err := validateSelfHibernate(runtime, target); err != nil {
			return StopResult{}, err
		}
	}
	result := StopResult{Managed: true, Target: runtime.sessionInfo(target, true, true), DryRun: opts.DryRun, Archive: opts.Archive, Hibernate: opts.Hibernate}
	if !owned {
		if err := runtime.stopCandidate(target); err != nil {
			return StopResult{}, err
		}
		result.CallerProof = uuid.NewString()
		result.CallerProofLine = stopProofPrefix + result.CallerProof
	}
	if opts.DryRun && owned {
		return result, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return StopResult{}, err
	}
	command := []string{"env", "GATE_INBOX_HOME=" + s.configDir,
		"GATE_INBOX_SESSION_ID=" + target.ID, "CODEX_THREAD_ID=", "GATE_INBOX_TMUX_SOCKET=" + runtime.driver.SocketName()}
	for _, name := range []string{"HOME", "PATH", "TMUX_TMPDIR", "GATE_INBOX_TEST_TMUX_TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			command = append(command, name+"="+value)
		}
	}
	pane, err := runtime.driver.PaneID(target.ID)
	if err != nil {
		return StopResult{}, err
	}
	command = append(command, executable, "_finish-stop")
	if opts.Archive {
		command = append(command, "--archive")
	}
	if opts.Hibernate {
		command = append(command, "--hibernate")
	}
	if result.CallerProof != "" {
		command = append(command, "--caller-proof", result.CallerProof)
		if opts.DryRun {
			command = append(command, "--dry-run")
		}
	}
	if opts.Hibernate || result.CallerProof != "" {
		command = append(command, "--caller-thread", target.AgentSessionID)
	}
	command = append(command, target.LaunchTime().Format(time.RFC3339Nano), pane, pin)
	for i, word := range command {
		command[i] = tmux.ShellQuote(word)
	}
	if err := runtime.driver.RunOutsidePane(target.ID, strings.Join(command, " ")); err != nil {
		return StopResult{}, err
	}
	// Hibernation needs the caller to return to its prompt first.
	if result.CallerProof != "" || opts.Hibernate {
		return result, nil
	}
	// A shell running stop as its last command must not exit its pane before
	// the worker verifies it and takes ownership of the lifecycle writes.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !runtime.driver.Exists(target.ID) {
			return result, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return StopResult{}, errors.New("queued stop did not end this session within 10 seconds")
}

// FinishStop pins the queued request to one launch and pane: an intervening
// revive must not let the old worker end a new agent on the same board row.
func (s *Sessions) FinishStop(sessionID, launched, pane, processPin, thread string, opts StopOptions) (Session, error) {
	runtime, err := s.open()
	if err != nil {
		return Session{}, err
	}
	defer runtime.store.Close()
	if opts.Hibernate {
		return s.finishSelfHibernate(runtime, sessionID, launched, pane, processPin, thread)
	}
	target, err := runtime.pinnedStopTarget(sessionID, launched, pane, processPin, thread)
	if err != nil {
		return Session{}, err
	}
	stopped, err := s.stopSession(runtime, target, extension.KillByCLI, target.ID, func(id string) error {
		return runtime.killPinnedStopTarget(target, pane, processPin, thread)
	})
	if err != nil || !opts.Archive {
		return stopped, err
	}
	archived, err := runtime.store.ArchiveStoppedLaunch(target)
	if err != nil {
		return Session{}, err
	}
	stopped.Archived = archived
	if archived {
		recordArchiveWhy(runtime, target.ID, "archived by the session itself, which stopped with --archive")
	}
	return stopped, nil
}

func (r *runtime) pinnedStopTarget(sessionID, launched, pane, processPin, thread string) (store.Session, error) {
	target, err := r.agent(sessionID)
	if err != nil {
		return store.Session{}, err
	}
	if launched != target.LaunchTime().Format(time.RFC3339Nano) {
		return store.Session{}, errors.New("stop request no longer matches this managed launch")
	}
	if thread != "" && thread != target.AgentSessionID {
		return store.Session{}, errors.New("stop request no longer matches this conversation")
	}
	if err := r.reach(target); err != nil {
		return store.Session{}, err
	}
	current, err := r.driver.PaneID(target.ID)
	if err != nil {
		return store.Session{}, err
	}
	if pane == "" || current != pane {
		return store.Session{}, errors.New("stop request no longer matches this session's pane")
	}
	currentPin, err := r.paneProcess(target)
	if err != nil || currentPin != processPin {
		return store.Session{}, errors.New("stop request no longer matches this pane process")
	}
	return target, nil
}

func (r *runtime) killPinnedStopTarget(target store.Session, pane, processPin, thread string) error {
	row, err := r.store.Get(target.ID)
	if err != nil {
		return err
	}
	if !row.LaunchTime().Equal(target.LaunchTime()) {
		return errors.New("stop request no longer matches this managed launch")
	}
	if thread != "" && row.AgentSessionID != thread {
		return errors.New("stop request no longer matches this conversation")
	}
	if row.TmuxPaneID != target.TmuxPaneID || row.TmuxSocket != target.TmuxSocket {
		return errors.New("stop request no longer matches this adopted target")
	}
	pid, _, _ := strings.Cut(processPin, ":")
	if target.TmuxPaneID != "" {
		return r.driver.KillAdoptedPane(target.ID, pane, pid)
	}
	return r.driver.KillPane(target.ID, pane, pid)
}

func (r *runtime) stopCaller(id string) (store.Session, error) {
	if id != "" {
		target, err := r.agent(id)
		if err != nil {
			return target, err
		}
		if err := r.reach(target); err != nil {
			return target, err
		}
		owned, err := r.paneAncestor(target)
		if err != nil {
			return target, err
		}
		if !owned {
			sharedCodex, err := sharedCodexAncestor()
			if err != nil {
				return store.Session{}, err
			}
			sharedOpencode, err := r.sharedOpencodeAncestor()
			if err != nil {
				return store.Session{}, err
			}
			if sharedCodex || sharedOpencode {
				return target, nil
			}
			caller, err := r.stopCaller("")
			if err == nil {
				return caller, nil
			}
			if !errors.Is(err, ErrUnmanagedCaller) {
				return store.Session{}, err
			}
		}
		return target, nil
	}
	rows, err := r.store.ListSessions(true)
	if err != nil {
		return store.Session{}, err
	}
	var matches []store.Session
	var codexCandidates []store.Session
	unresolvedCodex := false
	shared, err := sharedCodexAncestor()
	if err != nil {
		return store.Session{}, err
	}
	sharedOpencode, err := r.sharedOpencodeAncestor()
	if err != nil {
		return store.Session{}, err
	}
	for _, row := range rows {
		if r.cfg.Tools[row.Tool].Shell {
			continue
		}
		if err := r.reach(row); err != nil {
			return store.Session{}, err
		}
		if !row.Archived && row.Status != "dead" {
			if shared && row.Tool == "codex" && validCodexStopThread(row.AgentSessionID) && row.AgentSessionID == os.Getenv("CODEX_THREAD_ID") {
				codexCandidates = append(codexCandidates, row)
			}
			owned, err := r.paneAncestor(row)
			if err != nil {
				return store.Session{}, err
			}
			if owned {
				matches = append(matches, row)
			}
		}
		if row.Tool == "codex" && (row.AgentSessionID == os.Getenv("CODEX_THREAD_ID") && row.AgentSessionID != "" || row.TmuxPaneID != "" && shared) {
			unresolvedCodex = true
		}
	}
	if len(codexCandidates) > 1 {
		return store.Session{}, errors.New("calling Codex thread belongs to multiple Gate Inbox rows")
	}
	if len(codexCandidates) == 1 {
		return codexCandidates[0], nil
	}
	if len(matches) > 1 {
		return store.Session{}, errors.New("calling process belongs to multiple Gate Inbox rows")
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if sharedOpencode {
		return r.sharedOpencodeTarget()
	}
	if unresolvedCodex {
		return store.Session{}, errors.New("cannot verify a Gate Inbox caller pane from the shared Codex daemon; refusing shutdown")
	}
	return store.Session{}, ErrUnmanagedCaller
}

func (r *runtime) paneProcess(target store.Session) (string, error) {
	state, err := r.driver.PaneState(target.ID, "#{pane_pid}")
	if err != nil {
		return "", err
	}
	pid, err := strconv.ParseInt(strings.TrimSpace(state), 10, 32)
	if err != nil || pid <= 0 {
		return "", errors.New("pane process is unavailable")
	}
	proc, err := process.NewProcess(int32(pid))
	if err != nil {
		return "", err
	}
	started, err := proc.CreateTime()
	if err != nil || started <= 0 {
		return "", errors.New("pane process start identity is unavailable")
	}
	return fmt.Sprintf("%d:%d", pid, started), nil
}

func (r *runtime) paneAncestor(target store.Session) (bool, error) {
	state, err := r.driver.PaneState(target.ID, "#{pane_pid}")
	if err == nil && strings.TrimSpace(state) == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	number, err := strconv.Atoi(strings.TrimSpace(state))
	if err != nil || number <= 0 {
		return false, errors.New("invalid pane process identity")
	}
	ancestors, err := callerAncestors()
	if err != nil {
		return false, err
	}
	return slices.Contains(ancestors, number), nil
}

func sharedCodexAncestor() (bool, error) {
	ancestors, err := callerAncestors()
	if err != nil {
		return false, err
	}
	for _, pid := range ancestors {
		proc, err := process.NewProcess(int32(pid))
		if err != nil {
			return false, err
		}
		argv, err := proc.CmdlineSlice()
		if err != nil {
			return false, err
		}
		if len(argv) < 2 || filepath.Base(argv[0]) != "codex" {
			continue
		}
		if argv[1] == "app-server" || argv[1] == "exec-server" {
			return true, nil
		}
	}
	return false, nil
}

// sharedOpencodeAncestor reports whether the caller runs under a shared
// opencode server: OpenCode's own background service, which owns every plain
// opencode session on the box, the board's shared server, which owns every
// session the board launched onto it, or a claimed standby, which the board
// started detached before its one session claimed it. Either way a shell it
// runs for a session is no descendant of the client in the pane, so
// paneAncestor cannot name the row; the pane marker does.
func (r *runtime) sharedOpencodeAncestor() (bool, error) {
	board := opencode.SharedServerPID(r.configDir)
	ancestors, err := callerAncestors()
	if err != nil {
		return false, err
	}
	for _, pid := range ancestors {
		proc, err := process.NewProcess(int32(pid))
		if err != nil {
			return false, err
		}
		argv, err := proc.CmdlineSlice()
		if err != nil {
			return false, err
		}
		if len(argv) < 2 || filepath.Base(argv[0]) != "opencode" || argv[1] != "serve" {
			continue
		}
		if slices.Contains(argv[2:], "--service") || board > 0 && pid == board || opencode.ClaimedStandbyPID(r.configDir, pid) {
			return true, nil
		}
	}
	return false, nil
}

func callerAncestors() ([]int, error) {
	pid := int32(os.Getpid())
	var ancestors []int
	for len(ancestors) < 32 && pid > 1 {
		ancestors = append(ancestors, int(pid))
		proc, err := process.NewProcess(pid)
		if err != nil {
			return nil, err
		}
		pid, err = proc.Ppid()
		if err != nil {
			return nil, err
		}
	}
	if pid > 1 {
		return nil, errors.New("caller ancestry exceeds verification bound")
	}
	return ancestors, nil
}
