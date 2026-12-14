package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"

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
	case len(args) == 1 && slices.Contains(hostChildVerbs, args[0]):
		return runHostChild(worker, args[0], os.Stdin, os.Stdout)
	case len(args) == 1 && slices.Contains(hostMoveVerbs, args[0]):
		return runHostMove(worker, args[0], os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("usage: %s host sessions | host attach <session-id> | host launch-options | host launch | "+
			"host child-read | host child-send | host child-status | host child-kill | host child-archive | "+
			"host move-out | host move-in | host move-finish", Name)
	}
}

// hostChildVerbs act on a session a controller's grant launched here.
var hostChildVerbs = []string{"child-read", "child-send", "child-status", "child-kill", "child-archive"}

// hostMoveVerbs move a session between this board and a controller's: see
// sessioncmd.HostMoveRequest.
var hostMoveVerbs = []string{"move-out", "move-in", "move-finish"}

func runHostMove(worker *sessioncmd.Sessions, verb string, in io.Reader, out io.Writer) error {
	var request sessioncmd.HostMoveRequest
	if err := decodeHostRequestUpTo(in, &request, maxMoveRequest); err != nil {
		return fmt.Errorf("invalid move request")
	}
	var result any
	var err error
	switch verb {
	case "move-out":
		result, err = worker.HostMoveOut(request)
	case "move-in":
		result, err = worker.HostMoveIn(request)
	default:
		result, err = worker.HostMoveFinish(request)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

// maxMoveRequest bounds a move-in, which carries a whole transcript,
// base64-encoded, inside its JSON.
const maxMoveRequest = sessioncmd.MaxMoveTranscript/3*4 + 1<<20

func runHostLaunch(worker *sessioncmd.Sessions, verb string, in io.Reader, out io.Writer) error {
	var request sessioncmd.HostLaunchRequest
	if err := decodeHostRequest(in, &request); err != nil {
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

func runHostChild(worker *sessioncmd.Sessions, verb string, in io.Reader, out io.Writer) error {
	var request sessioncmd.HostChildRequest
	if err := decodeHostRequest(in, &request); err != nil {
		return fmt.Errorf("invalid remote session request")
	}
	var result any
	var err error
	switch verb {
	case "child-read":
		result, err = worker.HostChildRead(request)
	case "child-send":
		result, err = worker.HostChildSend(request)
	case "child-kill":
		result, err = worker.HostChildKill(request)
	case "child-archive":
		result, err = worker.HostChildArchive(request)
	default:
		result, err = worker.HostChildStatus(request)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

// decodeHostRequest reads one JSON request off SSH stdin. A field this
// worker does not know is refused rather than ignored: a controller asking
// for something an older worker cannot do must hear so, not get a launch or
// a message without it.
func decodeHostRequest(in io.Reader, request any) error {
	return decodeHostRequestUpTo(in, request, 128<<10)
}

func decodeHostRequestUpTo(in io.Reader, request any, maxRequest int) error {
	raw, err := io.ReadAll(io.LimitReader(in, int64(maxRequest)+1))
	if err != nil {
		return err
	}
	if len(raw) > maxRequest || !json.Valid(raw) {
		return fmt.Errorf("invalid request")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(request)
}
