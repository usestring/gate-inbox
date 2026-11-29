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
	err := launchCommand(configDir, host, "launch-options", sessioncmd.HostLaunchRequest{}, &options)
	return options, err
}

// Launch asks the receiving board to create one top-level agent session.
func Launch(configDir string, host config.Host, request sessioncmd.HostLaunchRequest) (sessioncmd.HostSession, error) {
	var session sessioncmd.HostSession
	if err := launchCommand(configDir, host, "launch", request, &session); err != nil {
		return sessioncmd.HostSession{}, err
	}
	if session.ID == "" {
		return sessioncmd.HostSession{}, errors.New("worker returned no session ID; check Remote sessions before trying again")
	}
	return session, nil
}

func launchCommand(configDir string, host config.Host, verb string, request sessioncmd.HostLaunchRequest, result any) error {
	token, err := readLaunchToken(configDir, host.LaunchTokenFile)
	if err != nil {
		return err
	}
	request.Token = token
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}

	// Keep the token and task out of both the SSH arguments and remote shell.
	deadline := timeout
	if verb == "launch" {
		deadline = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", arguments(host, "-T", verb)...)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		if verb == "launch" {
			return errors.New("worker did not confirm launch; check Remote sessions before trying again")
		}
		return errors.New("SSH launch options timed out")
	}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			// SSH uses 255 for transport failures, including disconnects
			// after the worker may already have committed the session.
			if exit.ExitCode() == 255 && verb == "launch" {
				return errors.New("SSH disconnected before launch was confirmed; check Remote sessions before trying again")
			}
			if reason := strings.TrimSpace(string(exit.Stderr)); reason != "" {
				return errors.New(strings.ReplaceAll(reason, token, "[redacted]"))
			}
		}
		return err
	}
	if err := json.Unmarshal(out, result); err != nil {
		if verb == "launch" {
			return errors.New("invalid launch confirmation; check Remote sessions before trying again")
		}
		return errors.New("invalid worker launch options")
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
