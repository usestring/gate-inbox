package sessioncmd

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// HostSession is the part of a session shown in another board's browser.
type HostSession struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Running bool   `json:"running"`
	// The clocks the other board's rail sorts by, so a hosted row takes its
	// place among the local ones in the same order. An older worker sends
	// none of them, and its rows sort as if never touched.
	CreatedAt    time.Time `json:"created_at,omitzero"`
	LastStatusAt time.Time `json:"last_status_at,omitzero"`
	OperatorAt   time.Time `json:"operator_at,omitzero"`
	// Warning is a launch's Session.AccountNote, such as a fallback to the
	// CLI's own login. Only LaunchHost's reply sets it, never a snapshot,
	// and an older worker sends none.
	Warning string `json:"warning,omitempty"`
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
	// The list leaves out the clocks the other board sorts by, so they are
	// read off the rows themselves: one more read-only query per pass.
	stored, err := worker.store.ListSessionsWithoutInputs(false)
	if err != nil {
		return HostSnapshot{}, err
	}
	rows := make(map[string]store.Session, len(stored))
	for _, row := range stored {
		rows[row.ID] = row
	}
	items := make([]HostSession, 0, len(list.Sessions))
	for _, session := range list.Sessions {
		row := rows[session.ID]
		items = append(items, HostSession{
			ID: session.ID, Name: session.Name, Status: session.Status, Running: session.Running,
			CreatedAt: session.CreatedAt, LastStatusAt: row.LastStatusAt, OperatorAt: row.OperatorAt,
		})
	}
	return HostSnapshot{Sessions: items, Matched: list.Matched, StatusesStale: new(!awake)}, nil
}

func (s *Sessions) openHost() (*runtime, error) {
	// Check for a board before LoadDir, which would create a store when SSH
	// reached the wrong Gate Inbox home.
	if _, err := os.Stat(s.statePath()); err != nil {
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
	// Parent and ParentName are the controller's session that asked for the
	// launch, so the child takes that session's messages as its parent's.
	// A controller sends them only to a worker whose options report
	// Steering: an older worker refuses a request with fields it does not
	// know.
	Parent     string `json:"parent,omitempty"`
	ParentName string `json:"parent_name,omitempty"`
	// Provider is the [providers.<name>] profile the child runs on, one of
	// those the worker's options list for Tool. A controller sends it only
	// to a worker whose options list it, for the same reason as Parent.
	Provider string `json:"provider,omitempty"`
}

type HostLaunchOptions struct {
	Directory  string   `json:"directory"`
	Tools      []string `json:"tools"`
	LiveAgents *int     `json:"live_agents,omitempty"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	// Steering is set by a worker that records a launch's parent and
	// answers child-read, child-send and child-status for the sessions a
	// grant launched. An older worker leaves it unset.
	Steering bool `json:"steering,omitempty"`
	// Providers are the providers a launch of each of Tools may name, by
	// tool; a tool that can run on none is left out. A worker too old to
	// take a launch's Provider lists none.
	Providers map[string][]string `json:"providers,omitempty"`
}

func (s *Sessions) HostLaunchOptions(token string) (HostLaunchOptions, error) {
	worker, err := s.openHost()
	if err != nil {
		return HostLaunchOptions{}, err
	}
	defer worker.store.Close()

	_, options, err := worker.hostLaunchOptions(token)
	if err != nil {
		return HostLaunchOptions{}, err
	}
	if live, ok := worker.liveAgents(); ok {
		options.LiveAgents = &live
	}
	if percent, ok := cpuPercent(); ok {
		options.CPUPercent = &percent
	}
	return options, nil
}

func (worker *runtime) hostLaunchOptions(token string) (string, HostLaunchOptions, error) {
	grant, directory, authorized := remoteLaunchGrant(worker.cfg.RemoteLaunch, token)
	if !authorized {
		return "", HostLaunchOptions{}, errNotGranted
	}
	awake, err := worker.managerAwake(time.Now())
	if err != nil {
		return "", HostLaunchOptions{}, err
	}
	if !awake {
		return "", HostLaunchOptions{}, fmt.Errorf("the worker board is not running")
	}

	tools := make([]string, 0, len(worker.cfg.Tools))
	runnable := map[string][]string{}
	for _, name := range agentToolNames(worker) {
		tool := worker.cfg.Tools[name]
		if config.CheckInstalled(tool.Command) != nil {
			continue
		}
		tools = append(tools, name)
		if names := providers.Runnable(worker.cfg, name, tool); len(names) > 0 {
			runnable[name] = names
		}
	}
	return grant, HostLaunchOptions{Directory: directory, Tools: tools, Steering: true, Providers: runnable}, nil
}

var errNotGranted = errors.New("this worker has not granted remote launch permission to the controller")

// remoteLaunchGrant is the grant token unlocks and the directory it launches
// in. Every grant is compared, in name order, so two grants that share a
// token resolve to the same one each time: the name is recorded on each
// launch and is what later decides who may steer it.
func remoteLaunchGrant(grants map[string]config.RemoteLaunchGrant, token string) (name, directory string, ok bool) {
	for _, candidate := range slices.Sorted(maps.Keys(grants)) {
		grant := grants[candidate]
		if tokenOpens(grant, token) && name == "" && grant.Directory != "" {
			name, directory = candidate, grant.Directory
		}
	}
	return name, directory, name != ""
}

// tokenOpens reports whether token is the one grant holds the digest of.
func tokenOpens(grant config.RemoteLaunchGrant, token string) bool {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	expected, err := hex.DecodeString(grant.TokenSHA256)
	return err == nil && subtle.ConstantTimeCompare(digest[:], expected) == 1
}

func (s *Sessions) LaunchHost(request HostLaunchRequest) (HostSession, error) {
	parentName, err := checkRemoteParent(request.Parent, request.ParentName)
	if err != nil {
		return HostSession{}, err
	}
	worker, err := s.openHost()
	if err != nil {
		return HostSession{}, err
	}
	grant, options, err := worker.hostLaunchOptions(request.Token)
	worker.store.Close()
	if err != nil {
		return HostSession{}, err
	}
	if !slices.Contains(options.Tools, request.Tool) {
		return HostSession{}, fmt.Errorf("the selected agent is unavailable on this worker")
	}
	if request.Provider != "" && !slices.Contains(options.Providers[request.Tool], request.Provider) {
		return HostSession{}, fmt.Errorf("%s cannot run on provider %q on this worker", request.Tool, request.Provider)
	}
	nest := false
	created, err := s.Create("", CreateSessionOptions{
		Nest: &nest, Directory: options.Directory, Tool: request.Tool, Provider: request.Provider,
		Model: request.Model, Name: request.Name, Prompt: request.Prompt,
		RemoteLaunch: &store.RemoteLaunch{Grant: grant, ParentID: request.Parent, ParentName: parentName},
	})
	if err != nil {
		return HostSession{}, err
	}
	return HostSession{ID: created.ID, Name: created.Name, Status: created.Status, Running: created.Running, Warning: created.AccountNote}, nil
}

// maxRemoteParentName bounds the controller session's name, which this
// board prints in the child's hook notes and message headers.
const maxRemoteParentName = 80

// checkRemoteParent validates the controller's session a launch names as its
// parent and returns the name to show for it. The id goes into a sender id
// on this board, so it is held to the shape every session id has.
func checkRemoteParent(id, name string) (string, error) {
	if id == "" {
		if name != "" {
			return "", errors.New("parent_name without parent")
		}
		return "", nil
	}
	if !sessionIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid parent session id %q", id)
	}
	return textfmt.FirstLine(textfmt.StripControl(name), maxRemoteParentName), nil
}

// HostChildRequest is a controller's request about sessions its grant
// launched on this board, sent over SSH stdin like a launch so the token
// stays off the command line.
type HostChildRequest struct {
	Token string `json:"token"`
	// Session is the one child-read reads, child-send messages and
	// child-kill or child-archive ends.
	Session string `json:"session,omitempty"`
	// Sessions are the ones child-status reports on.
	Sessions []string `json:"sessions,omitempty"`
	// View and Since are read_session's.
	View  string `json:"view,omitempty"`
	Since string `json:"since,omitempty"`
	// Parent is the controller's session sending child-send's message, or
	// asking for child-kill or child-archive. It must be the session that
	// asked for the launch: only that one acts on the child as its parent.
	Parent    string `json:"parent,omitempty"`
	Message   string `json:"message,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Interrupt bool   `json:"interrupt,omitempty"`
}

// errNotLaunched answers every request about a session the token's grant did
// not launch, the same way whether the session exists or not, so a
// controller learns nothing of the sessions it was not given.
func errNotLaunched(id string) error {
	return fmt.Errorf("session %s was %w", id, errUnlaunched)
}

var errUnlaunched = errors.New("not launched here by this controller")

// childLaunch is the record of id's launch, if the grant whose token this is
// made it. A grant since removed from this board's config steers nothing,
// including what it launched.
func (worker *runtime) childLaunch(token, id string) (store.RemoteLaunch, error) {
	if !sessionIDPattern.MatchString(id) {
		return store.RemoteLaunch{}, errNotLaunched(id)
	}
	launch, ok, err := worker.store.RemoteLaunchOf(id)
	if err != nil {
		return store.RemoteLaunch{}, err
	}
	grant, granted := worker.cfg.RemoteLaunch[launch.Grant]
	if !ok || !granted || !tokenOpens(grant, token) {
		return store.RemoteLaunch{}, errNotLaunched(id)
	}
	return launch, nil
}

// openHostWritable opens the board the way a session's own command does,
// after the same check openHost makes that SSH reached a board at all.
func (s *Sessions) openHostWritable() (*runtime, error) {
	if _, err := os.Stat(s.statePath()); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.configDir, "config.toml")); err != nil {
		return nil, err
	}
	return s.open()
}

// HostChildRead is read_session for a controller, on a session its grant
// launched. It reads as no session on this board: the reader is on another.
func (s *Sessions) HostChildRead(request HostChildRequest) (SessionScreen, error) {
	opts, err := readView(ReadOptions{View: request.View, Since: request.Since})
	if err != nil {
		return SessionScreen{}, err
	}
	worker, err := s.openHostWritable()
	if err != nil {
		return SessionScreen{}, err
	}
	defer worker.store.Close()
	launch, err := worker.childLaunch(request.Token, request.Session)
	if err != nil {
		return SessionScreen{}, err
	}
	target, err := worker.agent(launch.SessionID)
	if err != nil {
		return SessionScreen{}, err
	}
	if err := worker.reach(target); err != nil {
		return SessionScreen{}, err
	}
	info := worker.sessionInfo(target, worker.driver.Exists(target.ID), false)
	info.Status = worker.restingStatus(target.ID, target.Status)
	return s.readScreen(worker, store.Session{}, target, info, opts)
}

// HostChildSend queues a message from the controller's session that asked
// for a launch to the child it got. The message goes under that session's
// remote sender id, which the child's hook and this board's envelope treat
// as its parent's: see store.RemoteParentOf.
func (s *Sessions) HostChildSend(request HostChildRequest) (SendResult, error) {
	message, subject, err := checkMessage(request.Message, request.Subject, maxMessageBytes)
	if err != nil {
		return SendResult{}, err
	}
	worker, err := s.openHostWritable()
	if err != nil {
		return SendResult{}, err
	}
	defer worker.store.Close()
	launch, err := worker.parentLaunch(request, "message")
	if err != nil {
		return SendResult{}, err
	}
	restored, err := s.wakeForSend(worker, launch.SessionID)
	if err != nil {
		return SendResult{}, err
	}
	from := sender{
		id:   store.RemoteParentSenderID(launch.Grant, launch.ParentID),
		name: remoteParentName(launch),
	}
	result, err := worker.enqueue(from, launch.SessionID, message, subject, request.Interrupt, 0)
	if err != nil {
		return SendResult{}, err
	}
	result.Restored = restored
	return result, nil
}

// parentLaunch is the launch record of the child request names, for a
// request only the controller's session that asked for that launch may
// make; act words the refusal.
func (worker *runtime) parentLaunch(request HostChildRequest, act string) (store.RemoteLaunch, error) {
	launch, err := worker.childLaunch(request.Token, request.Session)
	if err != nil {
		return store.RemoteLaunch{}, err
	}
	if launch.ParentID == "" || request.Parent != launch.ParentID {
		return store.RemoteLaunch{}, fmt.Errorf("only the session that launched %s can %s it from the controller", launch.SessionID, act)
	}
	return launch, nil
}

// parentChild is parentLaunch's child, reached so that an adopted pane ends
// as a started one does.
func (worker *runtime) parentChild(request HostChildRequest, act string) (store.Session, error) {
	launch, err := worker.parentLaunch(request, act)
	if err != nil {
		return store.Session{}, err
	}
	target, err := worker.agent(launch.SessionID)
	if err != nil {
		return store.Session{}, err
	}
	return target, worker.reach(target)
}

// HostChildKill is kill_session for a controller: the session that asked for
// a launch stops the child it got, as a kill here would, leaving the row and
// its last screen for a revive on this board. No session here asked, so the
// kill observers hear of it with no By.
func (s *Sessions) HostChildKill(request HostChildRequest) (Session, error) {
	worker, err := s.openHostWritable()
	if err != nil {
		return Session{}, err
	}
	defer worker.store.Close()
	target, err := worker.parentChild(request, "kill")
	if err != nil {
		return Session{}, err
	}
	return s.stopSession(worker, target, extension.KillByMCP, "", killFor(worker, target.ID))
}

// HostChildArchive is archive_session for a controller: the session that
// asked for a launch files the child it got away, ending it and every
// session it spawned here, as an archive here would. Restoring one is left
// to this board's operator, who can see what it would bring back.
func (s *Sessions) HostChildArchive(request HostChildRequest) (Session, error) {
	worker, err := s.openHostWritable()
	if err != nil {
		return Session{}, err
	}
	defer worker.store.Close()
	target, err := worker.parentChild(request, "archive")
	if err != nil {
		return Session{}, err
	}
	worker.archiveWhy = "archived through archive_session by the session on another host that launched it"
	below, err := s.fileDescendants(worker, target, "")
	if err != nil {
		return Session{}, err
	}
	filed, err := s.file(worker, target, true)
	if err != nil {
		return Session{}, err
	}
	filed.ReleasedTasks += below
	return filed, nil
}

// remoteParentName is how the child's board names a controller's session:
// its name there, and the grant it reached this board through.
func remoteParentName(launch store.RemoteLaunch) string {
	if launch.ParentName == "" {
		return "a session on " + launch.Grant
	}
	return launch.ParentName + " on " + launch.Grant
}

// HostChildStatus reports the sessions among request.Sessions that the
// token's grant launched, for a controller waiting on them or listing them.
// One the grant did not launch is left out rather than refused, so a list
// of a parent's children survives one of them being forgotten here.
func (s *Sessions) HostChildStatus(request HostChildRequest) (HostSnapshot, error) {
	if len(request.Sessions) > MaxSessionLimit {
		return HostSnapshot{}, fmt.Errorf("at most %d sessions per status request", MaxSessionLimit)
	}
	worker, err := s.openHost()
	if err != nil {
		return HostSnapshot{}, err
	}
	defer worker.store.Close()
	awake, _ := worker.managerAwake(time.Now())
	snapshot := HostSnapshot{Sessions: []HostSession{}, StatusesStale: new(!awake)}
	for _, id := range request.Sessions {
		launch, err := worker.childLaunch(request.Token, id)
		if errors.Is(err, errUnlaunched) {
			continue
		} else if err != nil {
			return HostSnapshot{}, err
		}
		target, err := worker.agent(id)
		if err != nil {
			continue
		}
		if err := worker.reach(target); err != nil {
			return HostSnapshot{}, err
		}
		running := !target.Archived && worker.driver.Exists(target.ID)
		state := worker.restingStatus(target.ID, worker.shownStatus(target))
		if running && (state == status.Idle || state == status.Finished) {
			owed, err := worker.owesChild(target, launch)
			if err != nil {
				return HostSnapshot{}, err
			}
			if owed {
				state = status.Pending
			}
		}
		snapshot.Sessions = append(snapshot.Sessions, HostSession{
			ID: target.ID, Name: target.Name, Running: running, Status: state,
		})
	}
	snapshot.Matched = len(snapshot.Sessions)
	return snapshot, nil
}

// owesChild reports a send this board has not yet typed into target, whose
// resting status therefore predates it: a launch prompt or directive, or a
// message from the controller session that launched it. A wait here skips
// such a status with awaitsDelivery; a controller sees only the status, so
// the worker reports it pending, or a wait on a child that had booted but
// not yet been given its task would return at once.
func (worker *runtime) owesChild(target store.Session, launch store.RemoteLaunch) (bool, error) {
	if len(target.PendingInputs) > 0 && !target.PendingInputClaimed {
		return true, nil
	}
	if launch.ParentID == "" {
		return false, nil
	}
	return worker.awaitsDelivery(store.RemoteParentSenderID(launch.Grant, launch.ParentID), target)
}
