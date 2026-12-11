// Package hostmove moves a session between this board and a worker's: the
// controller side of gate-inbox move and move_session. The per-board halves
// are sessioncmd's ExportMove, ImportMove, FinishMove and AbortMove; this
// sequences them across two boards so the conversation runs in exactly one
// place at each step and the boards keep one row for it.
package hostmove

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// Local names this machine's board as a move's target.
const Local = "local"

// Board is one side of a move.
type Board interface {
	Name() string
	Export(id string) (sessioncmd.MoveExport, error)
	Import(export sessioncmd.MoveExport, directory string) (sessioncmd.Session, error)
	Finish(id, digest string) (sessioncmd.Session, error)
	Abort(id string) error
}

// Result is a finished move.
type Result struct {
	From, To string
	// Source is the row the move filed away on From.
	Source sessioncmd.Session
	// Moved is the row now running the conversation on To.
	Moved sessioncmd.Session
}

// Move resumes id's conversation on to and ends it on from. directory picks
// where it runs on to from what from exported. A failure before the target
// starts leaves the source untouched; one after takes the target back, so
// the conversation never runs in two places.
func Move(from, to Board, id string, directory func(sessioncmd.MoveExport) (string, error)) (Result, error) {
	export, err := from.Export(id)
	if err != nil {
		return Result{}, fmt.Errorf("%s would not hand over %s: %w", from.Name(), id, err)
	}
	dir, err := directory(export)
	if err != nil {
		return Result{}, err
	}
	moved, err := to.Import(export, dir)
	if err != nil {
		if errors.Is(err, remotehost.ErrUnconfirmed) {
			return Result{}, fmt.Errorf("%s may have started the moved session; %s still runs on %s: %w", to.Name(), id, from.Name(), err)
		}
		return Result{}, fmt.Errorf("%s did not resume %s, which still runs on %s: %w", to.Name(), id, from.Name(), err)
	}
	// The export's own id, not the one asked for: that may have been a
	// conversation id, which the finish must not resolve differently.
	source, err := from.Finish(export.Session, export.Digest)
	if err != nil {
		if abortErr := to.Abort(moved.ID); abortErr != nil {
			return Result{}, fmt.Errorf("%s did not end %s (%v), and %s could not take back its copy %s either (%v): the conversation may be running in both places; end one by hand",
				from.Name(), id, err, to.Name(), moved.ID, abortErr)
		}
		return Result{}, fmt.Errorf("%s did not end %s, so %s took back its copy and it still runs on %s: %w", from.Name(), id, to.Name(), from.Name(), err)
	}
	return Result{From: from.Name(), To: to.Name(), Source: source, Moved: moved}, nil
}

// Request is one move as an operator or a session asks for it.
type Request struct {
	// Caller is the session asking, "" for the operator's shell.
	Caller  string
	Session string
	// Host is where the session goes: Local or a [hosts] name.
	Host string
	// From is the [hosts] name a session coming to Local runs on; found
	// by asking every host when empty.
	From string
	// Directory is where it runs on Host; mapped from the source's
	// working directory through the host's repo when empty.
	Directory string
}

// Run carries out request between this board and one of its hosts.
func Run(cfg config.Config, configDir string, sessions *sessioncmd.Sessions, request Request) (Result, error) {
	request.Host = strings.TrimSpace(request.Host)
	if request.Host == "" {
		return Result{}, fmt.Errorf("name a host to move to: %s or one of [hosts] (%s)", Local, strings.Join(hostNames(cfg), ", "))
	}
	local := localBoard{sessions: sessions, caller: request.Caller}
	if request.Host == Local {
		if held, _ := sessions.HoldsSession(request.Session); held {
			return Result{}, fmt.Errorf("%s already runs on this machine", request.Session)
		}
		name, host, err := sourceHost(cfg, request)
		if err != nil {
			return Result{}, err
		}
		from := remoteBoard{name: name, host: host, configDir: configDir}
		return Move(from, local, request.Session, func(export sessioncmd.MoveExport) (string, error) {
			return pullDirectory(request.Directory, host, export)
		})
	}
	host, ok := cfg.Hosts[request.Host]
	if !ok {
		return Result{}, fmt.Errorf("no host %q; move to %s or one of [hosts] (%s)", request.Host, Local, strings.Join(hostNames(cfg), ", "))
	}
	held, err := sessions.HoldsSession(request.Session)
	if err != nil {
		return Result{}, err
	}
	if !held {
		return Result{}, fmt.Errorf("%s is not a live session on this machine; a move goes from this machine to a host or from a host to %s, never between two hosts", request.Session, Local)
	}
	to := remoteBoard{name: request.Host, host: host, configDir: configDir}
	return Move(local, to, request.Session, func(export sessioncmd.MoveExport) (string, error) {
		if request.Directory != "" {
			return request.Directory, nil
		}
		return pushDirectory(configDir, host, export.Cwd)
	})
}

func hostNames(cfg config.Config) []string {
	names := make([]string, 0, len(cfg.Hosts))
	for name := range cfg.Hosts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// sourceHost is the host a session coming here runs on: the one named, or
// the one whose board lists it.
func sourceHost(cfg config.Config, request Request) (string, config.Host, error) {
	if request.From != "" {
		host, ok := cfg.Hosts[request.From]
		if !ok {
			return "", config.Host{}, fmt.Errorf("no host %q in [hosts]", request.From)
		}
		return request.From, host, nil
	}
	var found []string
	for _, name := range hostNames(cfg) {
		snapshot, err := remotehost.Sessions(cfg.Hosts[name])
		if err != nil {
			continue
		}
		for _, sess := range snapshot.Sessions {
			if sess.ID == request.Session {
				found = append(found, name)
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], cfg.Hosts[found[0]], nil
	case 0:
		return "", config.Host{}, fmt.Errorf("no host lists session %s; name the one it runs on", request.Session)
	}
	return "", config.Host{}, fmt.Errorf("session %s is on more than one host (%s); name the one to move from", request.Session, strings.Join(found, ", "))
}

// pullDirectory is where a session from host runs here: the directory
// asked for, else the source's directory mapped from host's grant onto this
// machine's checkout of it (host's repo), else that checkout itself.
func pullDirectory(asked string, host config.Host, export sessioncmd.MoveExport) (string, error) {
	if asked != "" {
		return asked, nil
	}
	if host.Repo == "" {
		return "", fmt.Errorf("the host sets no repo, so nothing says where %s's directory (%s) is on this machine; name a directory", export.Name, export.Cwd)
	}
	if mapped, ok := within(export.Directory, export.Cwd, host.Repo); ok {
		if info, err := os.Stat(mapped); err == nil && info.IsDir() {
			return mapped, nil
		}
	}
	return host.Repo, nil
}

// pushDirectory is where a session from here runs on host: its directory
// mapped from this machine's checkout (host's repo) onto the host's grant
// directory, else the grant directory itself ("").
func pushDirectory(configDir string, host config.Host, cwd string) (string, error) {
	if host.Repo == "" {
		return "", nil
	}
	options, err := remotehost.LaunchOptions(configDir, host)
	if err != nil {
		return "", err
	}
	if mapped, ok := within(host.Repo, cwd, options.Directory); ok {
		return mapped, nil
	}
	return "", nil
}

// within maps path, under root, to the same place under onto.
func within(root, path, onto string) (string, bool) {
	if root == "" || path == "" || onto == "" {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.Join(onto, rel), true
}

type localBoard struct {
	sessions *sessioncmd.Sessions
	caller   string
}

func (b localBoard) Name() string { return "this machine" }

func (b localBoard) Export(id string) (sessioncmd.MoveExport, error) {
	return b.sessions.ExportMove(b.caller, id)
}

func (b localBoard) Import(export sessioncmd.MoveExport, directory string) (sessioncmd.Session, error) {
	return b.sessions.ImportMove(sessioncmd.MoveImport{Export: export, Directory: directory})
}

func (b localBoard) Finish(id, digest string) (sessioncmd.Session, error) {
	return b.sessions.FinishMove(b.caller, id, digest)
}

func (b localBoard) Abort(id string) error { return b.sessions.AbortMove(id) }

type remoteBoard struct {
	name      string
	host      config.Host
	configDir string
}

func (b remoteBoard) Name() string { return "host " + b.name }

func (b remoteBoard) Export(id string) (sessioncmd.MoveExport, error) {
	return remotehost.MoveOut(b.configDir, b.host, id)
}

func (b remoteBoard) Import(export sessioncmd.MoveExport, directory string) (sessioncmd.Session, error) {
	return remotehost.MoveIn(b.configDir, b.host, sessioncmd.HostMoveRequest{Export: &export, Directory: directory})
}

func (b remoteBoard) Finish(id, digest string) (sessioncmd.Session, error) {
	return remotehost.MoveFinish(b.configDir, b.host, sessioncmd.HostMoveRequest{Session: id, Digest: digest})
}

func (b remoteBoard) Abort(id string) error {
	_, err := remotehost.MoveFinish(b.configDir, b.host, sessioncmd.HostMoveRequest{Session: id, Abort: true})
	return err
}
