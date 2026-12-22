// Package remotehost talks to a Gate Inbox worker over the operator's SSH connection.
package remotehost

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/parentseal"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/tmux"
)

const timeout = 8 * time.Second

// Sessions reads a snapshot without asking for passwords or occupying the terminal.
func Sessions(host config.Host) (sessioncmd.HostSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", arguments(host, "-T", "sessions")...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return sessioncmd.HostSnapshot{}, fmt.Errorf("SSH session list timed out")
	}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && len(exit.Stderr) > 0 {
			return sessioncmd.HostSnapshot{}, errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return sessioncmd.HostSnapshot{}, err
	}
	var snapshot sessioncmd.HostSnapshot
	if err := json.Unmarshal(out, &snapshot); err != nil {
		return sessioncmd.HostSnapshot{}, fmt.Errorf("invalid worker response: %w", err)
	}
	if snapshot.Sessions == nil || snapshot.Matched < len(snapshot.Sessions) {
		return sessioncmd.HostSnapshot{}, fmt.Errorf("invalid worker session list")
	}
	return snapshot, nil
}

// LaunchOptions gets the receiving board's permitted directory and installed agents.
func LaunchOptions(configDir string, host config.Host) (sessioncmd.HostLaunchOptions, error) {
	var options sessioncmd.HostLaunchOptions
	err := tokenCommand(configDir, host, launchOptionsVerb, func(token string) any {
		return sessioncmd.HostLaunchRequest{Token: token}
	}, &options)
	return options, err
}

// Launch asks the receiving board to create one top-level agent session.
// Name the parent only to a worker whose options report Steering: an older
// worker refuses the whole request.
func Launch(configDir string, host config.Host, request sessioncmd.HostLaunchRequest) (sessioncmd.HostSession, error) {
	var session sessioncmd.HostSession
	if err := tokenCommand(configDir, host, launchVerb, func(token string) any {
		request.Token = token
		return request
	}, &session); err != nil {
		return sessioncmd.HostSession{}, err
	}
	if session.ID == "" {
		return sessioncmd.HostSession{}, unconfirmed("worker returned no session ID; check Remote sessions before trying again")
	}
	return session, nil
}

// ChildRead reads a session this board's grant launched on host.
func ChildRead(configDir string, host config.Host, request sessioncmd.HostChildRequest) (sessioncmd.SessionScreen, error) {
	var screen sessioncmd.SessionScreen
	err := tokenCommand(configDir, host, childReadVerb, childPayload(request), &screen)
	return screen, err
}

// ChildSend queues request.Message for a session this board's grant launched
// on host, from request.Parent, the session here that asked for the launch.
func ChildSend(configDir string, host config.Host, request sessioncmd.HostChildRequest) (sessioncmd.SendResult, error) {
	var result sessioncmd.SendResult
	if err := tokenCommand(configDir, host, childSendVerb, childPayload(request), &result); err != nil {
		return sessioncmd.SendResult{}, err
	}
	if result.MessageID == 0 {
		return sessioncmd.SendResult{}, unconfirmed(childSendVerb.unconfirmed)
	}
	return result, nil
}

// ChildStatus reports those of request.Sessions this board's grant launched
// on host. The rest are left out of the snapshot.
func ChildStatus(configDir string, host config.Host, request sessioncmd.HostChildRequest) (sessioncmd.HostSnapshot, error) {
	var snapshot sessioncmd.HostSnapshot
	if err := tokenCommand(configDir, host, childStatusVerb, childPayload(request), &snapshot); err != nil {
		return sessioncmd.HostSnapshot{}, err
	}
	if snapshot.Sessions == nil || snapshot.Matched < len(snapshot.Sessions) {
		return sessioncmd.HostSnapshot{}, errors.New("invalid worker session status")
	}
	return snapshot, nil
}

// ChildKill stops a session this board's grant launched on host, for
// request.Parent, the session here that asked for the launch. The worker keeps
// its row for a revive there.
func ChildKill(configDir string, host config.Host, request sessioncmd.HostChildRequest) (sessioncmd.Session, error) {
	return childEnd(configDir, host, childKillVerb, request)
}

// ChildArchive files away a session this board's grant launched on host, and
// what it spawned there, for request.Parent, the session here that asked for
// the launch.
func ChildArchive(configDir string, host config.Host, request sessioncmd.HostChildRequest) (sessioncmd.Session, error) {
	return childEnd(configDir, host, childArchiveVerb, request)
}

// MoveOut asks host for one of its sessions, transcript and all, for this
// board to resume. It changes nothing on host: the source runs on there
// until MoveFinish ends it.
func MoveOut(configDir string, host config.Host, id string) (sessioncmd.MoveExport, error) {
	var export sessioncmd.MoveExport
	err := tokenCommand(configDir, host, moveOutVerb, movePayload(sessioncmd.HostMoveRequest{Session: id}), &export)
	if err == nil && export.Session != id {
		err = errors.New(moveOutVerb.invalid)
	}
	return export, err
}

// MoveIn has host resume a session exported here.
func MoveIn(configDir string, host config.Host, request sessioncmd.HostMoveRequest) (sessioncmd.Session, error) {
	var session sessioncmd.Session
	if err := tokenCommand(configDir, host, moveInVerb, movePayload(request), &session); err != nil {
		return sessioncmd.Session{}, err
	}
	if session.ID == "" {
		return sessioncmd.Session{}, unconfirmed(moveInVerb.unconfirmed)
	}
	return session, nil
}

// MoveFinish has host end the source of a move, or with request.Abort take
// back a session MoveIn started there.
func MoveFinish(configDir string, host config.Host, request sessioncmd.HostMoveRequest) (sessioncmd.Session, error) {
	var session sessioncmd.Session
	if err := tokenCommand(configDir, host, moveFinishVerb, movePayload(request), &session); err != nil {
		return sessioncmd.Session{}, err
	}
	if session.ID != request.Session {
		return sessioncmd.Session{}, unconfirmed(moveFinishVerb.unconfirmed)
	}
	return session, nil
}

func movePayload(request sessioncmd.HostMoveRequest) func(string) any {
	return func(token string) any {
		request.Token = token
		return request
	}
}

func childEnd(configDir string, host config.Host, v verb, request sessioncmd.HostChildRequest) (sessioncmd.Session, error) {
	var session sessioncmd.Session
	if err := tokenCommand(configDir, host, v, childPayload(request), &session); err != nil {
		return sessioncmd.Session{}, err
	}
	if session.ID != request.Session {
		return sessioncmd.Session{}, unconfirmed(v.unconfirmed)
	}
	return session, nil
}

func childPayload(request sessioncmd.HostChildRequest) func(string) any {
	return func(token string) any {
		request.Token = token
		return request
	}
}

// ErrUnconfirmed is under every failure after which the worker may already
// have done what was asked: a launch or a message must not be repeated, or
// made somewhere else instead, until the worker has been checked.
var ErrUnconfirmed = errors.New("worker did not confirm the request")

type unconfirmedError string

func (e unconfirmedError) Error() string        { return string(e) }
func (e unconfirmedError) Is(target error) bool { return target == ErrUnconfirmed }

func unconfirmed(message string) error { return unconfirmedError(message) }

// verb is one request carrying the launch token. unconfirmed is what the
// caller is told when SSH dropped a request the worker may already have
// carried out, so it checks before repeating it; a verb that changes nothing
// on the worker has none.
type verb struct {
	name        string
	deadline    time.Duration
	unconfirmed string
	// timedOut and invalid word the failures of a verb with nothing to
	// confirm.
	timedOut, invalid string
}

var (
	launchOptionsVerb = verb{name: "launch-options", deadline: timeout,
		timedOut: "SSH launch options timed out", invalid: "invalid worker launch options"}
	launchVerb = verb{name: "launch", deadline: 30 * time.Second,
		unconfirmed: "worker did not confirm launch; check Remote sessions before trying again"}
	childReadVerb = verb{name: "child-read", deadline: timeout,
		timedOut: "SSH session read timed out", invalid: "invalid worker session read"}
	childSendVerb = verb{name: "child-send", deadline: timeout,
		unconfirmed: "worker did not confirm the message; read the session before sending it again"}
	childStatusVerb = verb{name: "child-status", deadline: timeout,
		timedOut: "SSH session status timed out", invalid: "invalid worker session status"}
	childKillVerb = verb{name: "child-kill", deadline: timeout,
		unconfirmed: "worker did not confirm the kill; read the session before trying again"}
	childArchiveVerb = verb{name: "child-archive", deadline: timeout,
		unconfirmed: "worker did not confirm the archive; read the session before trying again"}
	// A move carries a whole transcript each way, and move-in waits for
	// the resume to start.
	moveOutVerb = verb{name: "move-out", deadline: 5 * time.Minute,
		timedOut: "SSH move-out timed out; the session is still running on the worker", invalid: "invalid worker move-out"}
	moveInVerb = verb{name: "move-in", deadline: 5 * time.Minute,
		unconfirmed: "worker did not confirm the move-in; check Remote sessions for the moved session before trying again"}
	moveFinishVerb = verb{name: "move-finish", deadline: timeout,
		unconfirmed: "worker did not confirm it ended its side of the move; check Remote sessions before trying again"}
)

func tokenCommand(configDir string, host config.Host, v verb, payload func(token string) any, result any) error {
	token, err := readLaunchToken(configDir, host.LaunchTokenFile)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload(token))
	if err != nil {
		return err
	}

	// Keep the token and task out of both the SSH arguments and remote shell.
	ctx, cancel := context.WithTimeout(context.Background(), v.deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", arguments(host, "-T", v.name)...)
	cmd.Stdin = bytes.NewReader(body)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		if v.unconfirmed != "" {
			return unconfirmed(v.unconfirmed)
		}
		return errors.New(v.timedOut)
	}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			// SSH uses 255 for transport failures, including disconnects
			// after the worker may already have committed the request.
			if exit.ExitCode() == 255 && v.unconfirmed != "" {
				return unconfirmed("SSH disconnected: " + v.unconfirmed)
			}
			if reason := strings.TrimSpace(string(exit.Stderr)); reason != "" {
				return errors.New(strings.ReplaceAll(reason, token, "[redacted]"))
			}
		}
		return err
	}
	if err := json.Unmarshal(out, result); err != nil {
		if v.unconfirmed != "" {
			return unconfirmed("invalid confirmation: " + v.unconfirmed)
		}
		return errors.New(v.invalid)
	}
	return nil
}

func readLaunchToken(configDir, name string) (string, error) {
	if !config.ValidLaunchTokenFile(name) {
		return "", errors.New("launch_token_file must name a file under channel-keys/remote-launch")
	}
	// Agent launches protect channel-keys, so the board keeps its authority
	// to launch on other hosts there, alongside its local credentials.
	keyDir := parentseal.KeyDir(configDir)
	tokenDir := filepath.Join(keyDir, "remote-launch")
	for _, dir := range []string{keyDir, tokenDir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("launch token directory must be a real directory")
		}
	}
	path := filepath.Join(tokenDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 128 {
		return "", errors.New("launch_token_file must be a private, regular token file (mode 0600)")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 129))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(token)
	if len(raw) > 128 || err != nil || len(decoded) != 32 {
		return "", errors.New("launch_token_file must contain a 64-digit hex token")
	}
	return token, nil
}

// Attach gives the same terminal to the worker's tmux client until it detaches.
func Attach(host config.Host, id string) *exec.Cmd {
	cmd := exec.Command("ssh", arguments(host, "-tt", "attach", id)...)
	// The board logs its own stderr. SSH's diagnostics go to the terminal
	// while the attach process has control of it.
	cmd.Stderr = os.Stdout
	return cmd
}

func arguments(host config.Host, tty string, operands ...string) []string {
	bin := host.Binary
	if bin == "" {
		bin = "gate-inbox"
	}
	command := "exec "
	if host.Home != "" {
		command += "env " + tmux.ShellQuote(config.HomeEnv+"="+host.Home) + " "
	}
	command += tmux.ShellQuote(bin) + " host"
	// OpenSSH joins the remote argv for the worker's shell. Quote each
	// operand, including session IDs received from the worker's snapshot.
	for _, arg := range operands {
		command += " " + tmux.ShellQuote(arg)
	}
	return []string{
		tty, "-o", "BatchMode=yes", "-o", "ConnectTimeout=4",
		"-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2",
		"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"--", host.SSH, command,
	}
}
