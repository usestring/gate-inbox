package mcprelay

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/internal/adopt"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/mcpshared"
)

// process is a worker that is a `gate-inbox mcp` child.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan []byte
	exited chan struct{}
	once   sync.Once
}

// WorkerEnv marks a `gate-inbox mcp` that a launched session's relay runs
// as its worker, so it serves rather than starting a relay of its own.
const WorkerEnv = "GATE_INBOX_MCP_WORKER"

// startProcess runs bin's MCP server as the row id, in configDir. It is
// marked a worker: with a session id set, `gate-inbox mcp` would otherwise
// start a relay of its own in front of another server.
func startProcess(bin, configDir, id string) (*process, error) {
	return startCommand(bin, []string{"mcp"}, append(withoutBoardEnv(os.Environ()),
		hooks.EnvSessionID+"="+id, config.HomeEnv+"="+configDir, WorkerEnv+"=1"))
}

// startCommand runs bin with args and env as a worker.
func startCommand(bin string, args, env []string) (*process, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, stdin: stdin, lines: make(chan []byte), exited: make(chan struct{})}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
		for scanner.Scan() {
			p.lines <- bytes.Clone(scanner.Bytes())
		}
		_ = cmd.Wait()
		close(p.exited)
		close(p.lines)
	}()
	return p, nil
}

// withoutBoardEnv drops what a launch would have set, which an adopted
// claude never has but a stale shell might.
func withoutBoardEnv(env []string) []string {
	out := env[:0:0]
	for _, entry := range env {
		if strings.HasPrefix(entry, hooks.EnvSessionID+"=") || strings.HasPrefix(entry, config.HomeEnv+"=") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (p *process) Send(line []byte) error {
	_, err := p.stdin.Write(line)
	return err
}

func (p *process) Lines() <-chan []byte { return p.lines }

// Stop closes the worker's stdin, which ends an MCP server, and kills it if
// it is still there a moment later. The lines it wrote meanwhile are drained
// so the reader can reach Wait.
func (p *process) Stop() {
	p.once.Do(func() {
		_ = p.stdin.Close()
		go func() {
			timer := time.AfterFunc(2*time.Second, func() { _ = p.cmd.Process.Kill() })
			for range p.lines {
			}
			timer.Stop()
		}()
	})
}

// Serve runs the relay for the claude session on stdin and stdout. A session
// the board launched carries its own gate-inbox server, which shadows this
// one by name; should both run, this one lists no tools for good.
func Serve(in io.Reader, out io.Writer, configDir, bin, version string) error {
	launched := os.Getenv(hooks.EnvSessionID) != "" || os.Getenv(hooks.EnvStatusFile) != ""
	manager := hooks.NewManager(configDir)
	// The relay starts with its claude, so it is a second way a session
	// started outside the board tells a running board where it is, for a
	// claude whose hooks did not.
	if !launched {
		manager.Announce(os.Getenv("TMUX"), os.Getenv("TMUX_PANE"), os.Getppid())
	}
	return serve(Relay{In: in, Out: out, Version: version, Caller: claudeCaller(manager, launched)}, bin,
		func(id string) (*process, error) { return startProcess(bin, configDir, id) })
}

// ServeLaunched runs the relay in front of a launched session's own server:
// `bin mcp args...` as session id, restarted on the binary installed at bin
// whenever that changes and the worker owes the client nothing.
func ServeLaunched(in io.Reader, out io.Writer, bin, version, id string, args []string) error {
	env := append(os.Environ(), WorkerEnv+"=1")
	return serve(Relay{In: in, Out: out, Version: version, Launched: true,
		Caller: func() (string, bool) { return id, true }}, bin,
		func(string) (*process, error) { return startCommand(bin, append([]string{"mcp"}, args...), env) })
}

// serve runs relay with workers from start, noticing when bin is replaced.
func serve(relay Relay, bin string, start func(id string) (*process, error)) error {
	stamp := mcpshared.BinaryStamp(bin)
	var workers []*process
	relay.Start = func(id string) (Worker, error) {
		stamp = mcpshared.BinaryStamp(bin)
		worker, err := start(id)
		if err != nil {
			return nil, err
		}
		workers = slices.DeleteFunc(workers, func(p *process) bool {
			select {
			case <-p.exited:
				return true
			default:
				return false
			}
		})
		workers = append(workers, worker)
		return worker, nil
	}
	relay.Upgraded = func() bool {
		now := mcpshared.BinaryStamp(bin)
		return now != "" && now != stamp
	}
	err := relay.Run()
	// Run stops its workers without waiting, and one on its way out still
	// logs its exit into configDir, so a caller that removes configDir once
	// Serve returns would race it. Stop kills a worker after 2s; the
	// deadline covers a child whose stdout outlives it.
	deadline := time.After(5 * time.Second)
	for _, worker := range workers {
		select {
		case <-worker.exited:
		case <-deadline:
			return err
		}
	}
	return err
}

// claudeCaller names the row this relay's claude is on the board as. Only a
// claude's own marker counts: a codex or opencode adopted in the pane is not
// the claude this relay serves, even a claude started from inside it.
func claudeCaller(manager *hooks.Manager, launched bool) func() (string, bool) {
	return func() (string, bool) {
		pane := os.Getenv("TMUX_PANE")
		if launched || pane == "" {
			return "", false
		}
		return manager.AdoptedClaudeCaller(os.Getenv("TMUX"), pane, func() []int {
			return adopt.Ancestors(int32(os.Getpid()))
		})
	}
}
