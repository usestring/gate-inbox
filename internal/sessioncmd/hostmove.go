package sessioncmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/usestring/gate-inbox/internal/store"
)

// The worker's half of a move, for a controller reaching it over SSH with
// its launch token. A controller may move a session in under its grant, and
// move out a session its grant launched here, or any session on a board
// whose grant sets move_out: a move out hands the controller the whole
// transcript and ends the session here.

// HostMoveRequest is one of a controller's move-out, move-in and
// move-finish requests.
type HostMoveRequest struct {
	Token string `json:"token"`
	// Session is the one move-out exports, or move-finish ends or takes
	// back.
	Session string `json:"session,omitempty"`
	// Digest is the transcript move-finish checks the source still has.
	Digest string `json:"digest,omitempty"`
	// Abort makes move-finish take back a session move-in started, rather
	// than end a source.
	Abort bool `json:"abort,omitempty"`
	// Export is what move-in resumes.
	Export *MoveExport `json:"export,omitempty"`
	// Directory is where move-in runs the session: the grant's directory,
	// or one inside it.
	Directory string `json:"directory,omitempty"`
	// Parent and ParentName are the controller's session asking for a
	// move-in, recorded as a launch's are.
	Parent     string `json:"parent,omitempty"`
	ParentName string `json:"parent_name,omitempty"`
}

// HostMoveOut exports a session for a controller to resume on its own
// board.
func (s *Sessions) HostMoveOut(request HostMoveRequest) (MoveExport, error) {
	worker, err := s.openHostWritable()
	if err != nil {
		return MoveExport{}, err
	}
	defer worker.store.Close()
	target, directory, err := worker.movableOut(request.Token, request.Session)
	if err != nil {
		return MoveExport{}, err
	}
	export, err := s.exportMove(worker, "", target)
	export.Directory = directory
	return export, err
}

// HostMoveIn resumes a controller's session on this board.
func (s *Sessions) HostMoveIn(request HostMoveRequest) (Session, error) {
	if request.Export == nil {
		return Session{}, errors.New("move-in needs the exported session")
	}
	parentName, err := checkRemoteParent(request.Parent, request.ParentName)
	if err != nil {
		return Session{}, err
	}
	worker, err := s.openHostWritable()
	if err != nil {
		return Session{}, err
	}
	grant, root, authorized := remoteLaunchGrant(worker.cfg.RemoteLaunch, request.Token)
	worker.store.Close()
	if !authorized {
		return Session{}, errNotGranted
	}
	dir, err := insideGrant(root, request.Directory)
	if err != nil {
		return Session{}, err
	}
	return s.ImportMove(MoveImport{
		Export: *request.Export, Directory: dir,
		RemoteLaunch: &store.RemoteLaunch{Grant: grant, ParentID: request.Parent, ParentName: parentName},
	})
}

// HostMoveFinish ends a source a controller moved out once the controller's
// copy is running, or with Abort takes back one it moved in.
func (s *Sessions) HostMoveFinish(request HostMoveRequest) (Session, error) {
	worker, err := s.openHostWritable()
	if err != nil {
		return Session{}, err
	}
	if request.Abort {
		_, err := worker.childLaunch(request.Token, request.Session)
		worker.store.Close()
		if err != nil {
			return Session{}, err
		}
		return Session{ID: request.Session}, s.AbortMove(request.Session)
	}
	_, _, err = worker.movableOut(request.Token, request.Session)
	worker.store.Close()
	if err != nil {
		return Session{}, err
	}
	return s.FinishMove("", request.Session, request.Digest)
}

// movableOut is the session a controller holding token may move off this
// board, and the grant directory it reached the board through.
func (worker *runtime) movableOut(token, id string) (store.Session, string, error) {
	name, directory, authorized := remoteLaunchGrant(worker.cfg.RemoteLaunch, token)
	if !authorized {
		return store.Session{}, "", errNotGranted
	}
	if _, err := worker.childLaunch(token, id); err != nil {
		if !worker.cfg.RemoteLaunch[name].MoveOut || !sessionIDPattern.MatchString(id) {
			return store.Session{}, "", fmt.Errorf("%w; a worker lets a controller move out only what it launched there, unless its [remote_launch.%s] sets move_out = true", err, name)
		}
	}
	target, err := worker.agent(id)
	if err != nil {
		return store.Session{}, "", err
	}
	return target, directory, nil
}

// insideGrant is where a move-in runs: dir when it is the grant's directory
// or below it, the grant's directory when dir is empty.
func insideGrant(root, dir string) (string, error) {
	resolvedRoot, err := resolveTerminalDirectory(root)
	if err != nil {
		return "", fmt.Errorf("the grant's directory: %w", err)
	}
	if strings.TrimSpace(dir) == "" {
		return resolvedRoot, nil
	}
	resolved, err := resolveTerminalDirectory(dir)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s is outside the directory this worker grants (%s)", dir, resolvedRoot)
	}
	return resolved, nil
}
