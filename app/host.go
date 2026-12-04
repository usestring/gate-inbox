package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

func runHost(args []string, dir string) error {
	worker := sessioncmd.NewSessions(dir, sessioncmd.CLIVocabulary())
	switch {
	case len(args) == 1 && args[0] == "sessions":
		list, err := worker.HostSessions()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(list)
	case len(args) == 2 && args[0] == "attach":
		return worker.AttachHost(args[1])
	case len(args) == 1 && (args[0] == "launch-options" || args[0] == "launch"):
		return runHostLaunch(worker, args[0], os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("usage: %s host sessions | host attach <session-id> | host launch-options | host launch", Name)
	}
}

func runHostLaunch(worker *sessioncmd.Sessions, verb string, in io.Reader, out io.Writer) error {
	const maxRequest = 128 << 10
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err != nil {
		return err
	}
	if len(raw) > maxRequest || !json.Valid(raw) {
		return fmt.Errorf("invalid remote launch request")
	}
	var request sessioncmd.HostLaunchRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return fmt.Errorf("invalid remote launch request")
	}
	enc := json.NewEncoder(out)
	if verb == "launch-options" {
		options, err := worker.HostLaunchOptions(request.Token)
		if err != nil {
			return err
		}
		return enc.Encode(options)
	}
	session, err := worker.LaunchHost(request)
	if err != nil {
		return err
	}
	return enc.Encode(session)
}
