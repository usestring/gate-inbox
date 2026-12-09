package sessioncmd

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/store"
)

// HostSession is the part of a session shown in another board's browser.
type HostSession struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Running bool   `json:"running"`
}

// HostSnapshot is the worker's response to a remote refresh.
type HostSnapshot struct {
	Sessions []HostSession `json:"sessions"`
	Matched  int           `json:"matched"`
	// StatusesStale is nil for older workers. Running still comes from tmux.
	StatusesStale *bool `json:"statuses_stale,omitempty"`
}

// HostSessions is the worker's session snapshot. Opening the database
// read-only keeps a repeated remote snapshot off the board's write path.
func (s *Sessions) HostSessions() (HostSnapshot, error) {
	worker, err := s.openHost()
	if err != nil {
		return HostSnapshot{}, err
	}
	defer worker.store.Close()
	// A missing or unreadable heartbeat leaves saved statuses stale.
	awake, _ := worker.managerAwake(time.Now())
	list, err := worker.list("", ListOptions{Limit: MaxSessionLimit})
	if err != nil {
		return HostSnapshot{}, err
	}
	items := make([]HostSession, 0, len(list.Sessions))
	for _, session := range list.Sessions {
		items = append(items, HostSession{
			ID: session.ID, Name: session.Name, Status: session.Status, Running: session.Running,
		})
	}
	return HostSnapshot{Sessions: items, Matched: list.Matched, StatusesStale: new(!awake)}, nil
}

func (s *Sessions) openHost() (*runtime, error) {
	// Check for a board before LoadDir, which would write a default config
	// when SSH reached the wrong Gate Inbox home.
	if _, err := os.Stat(s.statePath()); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.configDir, "config.toml")); err != nil {
		return nil, err
	}
	return s.openOn(func() (*store.Store, error) {
		return store.OpenReadOnly(s.statePath())
	})
}

// AttachHost opens a worker's existing agent pane on this process's terminal.
func (s *Sessions) AttachHost(id string) error {
	worker, err := s.openHost()
	if err != nil {
		return err
	}
	defer worker.store.Close()
	target, err := worker.agent(id)
	if err != nil {
		return err
	}
	if err := worker.reach(target); err != nil {
		return err
	}
	if target.Archived || !worker.driver.Exists(target.ID) {
		return fmt.Errorf("session %s has no live pane", target.ID)
	}

	// A sizing failure can leave the pane narrow but must not prevent access.
	restoreSize, _ := worker.driver.PrepareAttachWithRestore(target.ID)
	defer restoreSize()
	defer worker.driver.AttachDone(target.ID)
	cmd := worker.driver.AttachCommand(target.ID)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// HostLaunchRequest carries operator choices over SSH stdin. The receiving
// board owns the directory, routing, and permissions for the resulting agent.
type HostLaunchRequest struct {
	Token  string `json:"token"`
	Tool   string `json:"tool,omitempty"`
	Model  string `json:"model,omitempty"`
	Name   string `json:"name,omitempty"`
	Prompt string `json:"prompt,omitempty"`
}

type HostLaunchOptions struct {
	Directory  string   `json:"directory"`
	Tools      []string `json:"tools"`
	LiveAgents *int     `json:"live_agents,omitempty"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
}

func (s *Sessions) HostLaunchOptions(token string) (HostLaunchOptions, error) {
	worker, err := s.openHost()
	if err != nil {
		return HostLaunchOptions{}, err
	}
	defer worker.store.Close()

	options, err := worker.hostLaunchOptions(token)
	if err != nil {
		return HostLaunchOptions{}, err
	}
	if list, err := worker.list("", ListOptions{Limit: MaxSessionLimit}); err == nil && !list.Truncated {
		live := 0
		for _, session := range list.Sessions {
			if session.Running {
				live++
			}
		}
		options.LiveAgents = &live
	}
	// A fresh SSH process needs two readings to measure current CPU load.
	if percents, err := cpu.Percent(250*time.Millisecond, false); err == nil && len(percents) > 0 {
		options.CPUPercent = &percents[0]
	}
	return options, nil
}

func (worker *runtime) hostLaunchOptions(token string) (HostLaunchOptions, error) {
	directory, authorized := remoteLaunchDirectory(worker.cfg.RemoteLaunch, token)
	if !authorized {
		return HostLaunchOptions{}, fmt.Errorf("this worker has not granted remote launch permission to the controller")
	}
	awake, err := worker.managerAwake(time.Now())
	if err != nil {
		return HostLaunchOptions{}, err
	}
	if !awake {
		return HostLaunchOptions{}, fmt.Errorf("the worker board is not running")
	}

	tools := make([]string, 0, len(worker.cfg.Tools))
	for _, name := range agentToolNames(worker) {
		if config.CheckInstalled(worker.cfg.Tools[name].Command) == nil {
			tools = append(tools, name)
		}
	}
	return HostLaunchOptions{Directory: directory, Tools: tools}, nil
}

func remoteLaunchDirectory(grants map[string]config.RemoteLaunchGrant, token string) (string, bool) {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != sha256.Size {
		return "", false
	}
	digest := sha256.Sum256([]byte(token))
	var directory string
	for _, grant := range grants {
		expected, err := hex.DecodeString(grant.TokenSHA256)
		if err == nil && subtle.ConstantTimeCompare(digest[:], expected) == 1 {
			directory = grant.Directory
		}
	}
	return directory, directory != ""
}

func (s *Sessions) LaunchHost(request HostLaunchRequest) (HostSession, error) {
	worker, err := s.openHost()
	if err != nil {
		return HostSession{}, err
	}
	options, err := worker.hostLaunchOptions(request.Token)
	worker.store.Close()
	if err != nil {
		return HostSession{}, err
	}
	if !slices.Contains(options.Tools, request.Tool) {
		return HostSession{}, fmt.Errorf("the selected agent is unavailable on this worker")
	}
	nest := false
	created, err := s.Create("", CreateSessionOptions{
		Nest: &nest, Directory: options.Directory, Tool: request.Tool,
		Model: request.Model, Name: request.Name, Prompt: request.Prompt,
	})
	if err != nil {
		return HostSession{}, err
	}
	return HostSession{ID: created.ID, Name: created.Name, Status: created.Status, Running: created.Running}, nil
}
