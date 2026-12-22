package opencode

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/parentseal"
)

// A session on a provider keeps a private server (see mcpreg): the shared
// one reads its own environment, where the provider's config and key are
// not. With --standalone the TUI starts that server itself and draws at
// once, but the server answers with the providers it knows on its own for
// a second or two before it has loaded the session's config. Until then the
// TUI shows, and sends to, a model off its last-used list on one of those,
// so whatever is typed into the pane is lost or goes to the wrong model.
// The board's own input waits for the model row (provider_model_line), but
// a person typing into the pane does not. So the launch starts the private
// server itself, waits until it serves the session's provider, and only
// then opens the TUI on it, which then starts on the session's model.

// privateReady bounds the wait for a private server to load its config.
// Past it the session starts on the server anyway, as --standalone would.
const privateReady = 30 * time.Second

// Private is a launch's own opencode server, started before its TUI.
type Private struct {
	Server
	cmd  *exec.Cmd
	log  string
	done chan error
}

// StartPrivate starts the private server a session on a.Model's provider
// runs on and waits until it serves that provider. Its TUI attaches with
// TUI; Stop ends it once the TUI has exited.
func (a Attach) StartPrivate(ctx context.Context) (*Private, error) {
	provider, _, ok := strings.Cut(a.Model, "/")
	if !ok || provider == "" {
		return nil, fmt.Errorf("opencode: model %q is not provider/model", a.Model)
	}
	password, err := newPassword()
	if err != nil {
		return nil, err
	}
	logFile, err := os.CreateTemp("", "gate-inbox-opencode-*.log")
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	p := &Private{log: logFile.Name(), done: make(chan error, 1)}
	// Confined as the TUI's own private server would be, under the TUI's
	// confinement (launch.confine): its shells are the session's.
	keep, err := parentseal.CallerVerification(a.Home, true)
	if err != nil {
		p.cleanup()
		return nil, err
	}
	argv, err := keyconfine.Argv(parentseal.KeyDir(a.Home), keep, []string{a.Argv[0], "serve", "--hostname", "127.0.0.1", "--port", "0"})
	if err != nil {
		p.cleanup()
		return nil, fmt.Errorf("opencode: private server cannot be kept out of the key directory: %w", err)
	}
	p.cmd = exec.Command(argv[0], argv[1:]...)
	// The environment the TUI's own server would have had, which is where
	// the session's config, provider and key are, plus the password the TUI
	// is handed to reach it.
	p.cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return key == PasswordEnv || key == "OPENCODE_PASSWORD"
	}), PasswordEnv+"="+password)
	p.cmd.Dir = a.Dir
	p.cmd.Stdout, p.cmd.Stderr = logFile, logFile
	if err := p.cmd.Start(); err != nil {
		p.cleanup()
		return nil, err
	}
	go func() { p.done <- p.cmd.Wait() }()
	p.Password = password
	deadline := time.Now().Add(privateReady)
	for {
		if p.URL == "" {
			p.URL = listenURL(p.log, 0)
		}
		if p.URL != "" && p.serves(ctx, provider) {
			p.PID = servePID(ctx, p.cmd.Process.Pid)
			return p, nil
		}
		select {
		case err := <-p.done:
			p.done <- err
			tail := p.logTail()
			p.cleanup()
			return nil, fmt.Errorf("opencode: private server exited at start: %v%s", err, tail)
		case <-ctx.Done():
			p.Stop()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			if p.URL == "" {
				tail := p.logTail()
				p.Stop()
				return nil, fmt.Errorf("opencode: private server did not answer within 30s%s", tail)
			}
			// It answers but has not loaded the provider: the TUI would
			// have met it the same way.
			p.PID = servePID(ctx, p.cmd.Process.Pid)
			return p, nil
		}
	}
}

// serves reports whether the server has loaded provider, which it does only
// once it has read the session's config.
func (p *Private) serves(ctx context.Context, provider string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := p.request(ctx, http.MethodGet, "/api/provider/"+url.PathEscape(provider), nil)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// TUI is argv, the launch's opencode command, attached to the server, and
// the variables its environment needs to reach it.
func (p *Private) TUI(argv []string) ([]string, map[string]string) {
	argv = slices.DeleteFunc(slices.Clone(argv), func(arg string) bool { return arg == "--standalone" })
	return append(argv, "--server", p.URL), map[string]string{PasswordEnv: p.Password}
}

// Stop ends the server: TERM to the server itself, as the confinement's own
// process does not pass one on, then KILL if it is still up.
func (p *Private) Stop() {
	defer p.cleanup()
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(servePID(context.Background(), p.cmd.Process.Pid), syscall.SIGTERM)
	select {
	case err := <-p.done:
		p.done <- err
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
	}
}

func (p *Private) cleanup() {
	_ = os.Remove(p.log)
}

// logTail is the last of the server's log, for an error a person in the
// pane can act on: cleanup deletes the log with the server, so without it
// a server that exits at start leaves a blank pane and no reason.
func (p *Private) logTail() string {
	raw, err := os.ReadFile(p.log)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	return "\n" + strings.Join(lines, "\n")
}
