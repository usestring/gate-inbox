package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/remotehost"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// An agent's create_session may start its child on a worker this board holds
// a launch grant for: explicitly naming the worker, or, when the Auto
// placement experiment is on (store.AutoPlacementSetting), automatically
// when this machine is the busier one. The child is then
// a top-level session on the worker's board that takes this caller's
// messages as its parent's, and these handlers send the caller's read,
// message, wait and list for it over SSH. See docs/configuration.md.

const (
	hostAuto  = "auto"
	hostLocal = "local"
	// remoteWaitPoll is how often a wait asks a worker for its children's
	// statuses: each ask is an SSH round trip, so this is slower than the
	// board's own poll.
	remoteWaitPoll = 5 * time.Second
	// remoteSettledGrace is how long a child seen finished or dead stays in
	// its parent's children waits and list, the way a finished child here
	// stays until it is archived. A worker never archives one on its own;
	// archive_session from its parent ends the grace at once.
	remoteSettledGrace = 10 * time.Minute
)

// unsettled is children less those settled longer than the grace period,
// which a children wait or list leaves out; one named by id is still read,
// messaged and waited on.
func unsettled(children []store.RemoteChild, now time.Time) []store.RemoteChild {
	return slices.DeleteFunc(slices.Clone(children), func(child store.RemoteChild) bool {
		return !child.SettledAt.IsZero() && now.Sub(child.SettledAt) > remoteSettledGrace
	})
}

// remoteCommands are the sessioncmd calls that file and find a caller's
// sessions on workers. A sessionCommands without them, such as a test's,
// keeps every session on this board.
type remoteCommands interface {
	PlanRemoteSpawn(callerID string, opts sessioncmd.CreateSessionOptions) (sessioncmd.RemoteSpawn, error)
	ConfirmRemoteLaunch(callerID string, opts sessioncmd.CreateSessionOptions) (release func(), err error)
	RecordRemoteChild(child store.RemoteChild) error
	RemoteChildren(callerID string) ([]store.RemoteChild, error)
	SettleRemoteChild(child store.RemoteChild, at time.Time) error
}

// remoteChildrenOf is callerID's sessions on workers, or none when sessions
// cannot file any.
func remoteChildrenOf(sessions sessionCommands, callerID string) ([]store.RemoteChild, error) {
	remote, ok := sessions.(remoteCommands)
	if !ok || callerID == "" {
		return nil, nil
	}
	return remote.RemoteChildren(callerID)
}

// spawnLocalReason is why a spawn with these arguments must start on this
// board, or "": each names something only this board can give the child.
// A provider is not one: a worker that offers it runs the child on it (see
// spawnRoute). Provider none is, as it names this machine's own login.
func spawnLocalReason(args createSessionArgs) string {
	switch {
	case args.Account != "":
		return "it names an account"
	case strings.TrimSpace(args.Provider) == providers.None:
		return "it names provider none"
	case args.Group != nil:
		return "it names a group"
	case args.DirectoryReason != "":
		return "it overrides a group's pinned directory"
	case args.Nest != nil && !*args.Nest:
		return "it is detached"
	case args.SkipPermissions != nil:
		return "it sets skip_permissions"
	case len(args.Tasks) > 0:
		return "it assigns tasks"
	case args.TrackUsageAs != nil && strings.TrimSpace(*args.TrackUsageAs) != "":
		return "its usage is tracked"
	}
	return ""
}

// startsInRepo reports whether a child asked to start in asked, or in
// callerDir when asked is empty, would do its work in the worker's checkout
// of repo. A worker starts every session in its grant's directory, so a
// directory named for the child must be repo itself; one the child only
// inherits may be anywhere inside it.
func startsInRepo(asked, callerDir, repo string) bool {
	if repo == "" {
		return false
	}
	repo = filepath.Clean(repo)
	if asked != "" {
		return filepath.Clean(asked) == repo
	}
	if callerDir == "" {
		return false
	}
	rel, err := filepath.Rel(repo, filepath.Clean(callerDir))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// createdSession is create_session's result: the session and its warning,
// and where it was placed and why.
type createdSession struct {
	sessioncmd.SpawnResult
	// Placed is "local" for this machine or the worker's name; FormatSession
	// and Host name only a worker.
	Placed string `json:"placed" jsonschema:"local for this machine, or the worker the session runs on"`
	// PlacedBecause is why auto placement put it there, or why a worker
	// refused it and it started here; for a worker's child it also says
	// when the worker could not take this session's provider.
	PlacedBecause string `json:"placed_because,omitempty" jsonschema:"why host auto placed it there, or why it started here after a worker refused it; also when a worker runs it on its own default provider instead of this session's"`
}

// remoteChildNote follows a worker child's create result: its worker
// relays nothing back, so a parent waiting for a relayed finish would wait
// forever.
const remoteChildNote = ". Its questions, rests and finishes are not relayed from the worker: follow it with wait_for_session or read_session"

// remoteSpawn is a worker launch create_session settled on. explicit is set
// when the caller named the worker, so a refused launch is its error rather
// than a start here.
type remoteSpawn struct {
	name     string
	explicit bool
	host     config.Host
	load     placement.Load
	plan     sessioncmd.RemoteSpawn
	// provider and model are what the worker's launch names; see
	// spawnRoute.
	provider, model string
}

// spawnRoute is the provider and model the launch on load's worker names:
// those args name, or, for a spawn that names neither, the caller's that it
// would inherit here, when the worker offers that provider. note says when
// the worker does not, and its own default decides instead.
func spawnRoute(args createSessionArgs, plan sessioncmd.RemoteSpawn, load placement.Load) (provider, model, note string) {
	provider = strings.TrimSpace(args.Provider)
	switch {
	case provider != "" || strings.TrimSpace(args.Model) != "" || plan.Provider == "":
		return provider, args.Model, ""
	case load.Offers(plan.Provider):
		return plan.Provider, plan.Model, ""
	}
	return "", "", fmt.Sprintf("it does not offer this session's provider %s for %s, so the child runs on its default", plan.Provider, plan.Tool)
}

// placeSpawn picks the worker args' spawn starts on, or nil for this board.
// An explicit host is refused, not moved here, when the worker cannot take
// it; auto keeps the spawn here whenever anything is in doubt. because is
// why auto put the spawn where it did, and each auto decision is logged with
// the readings it was made on.
func placeSpawn(configDir, callerID string, args createSessionArgs, sessions sessionCommands) (spawn *remoteSpawn, because string, err error) {
	mode := strings.TrimSpace(args.Host)
	if mode == "" {
		mode = hostAuto
	}
	if mode == hostLocal {
		return nil, "", nil
	}
	explicit := mode != hostAuto
	read := placementReading{caller: callerID, tool: strings.TrimSpace(args.Tool), provider: strings.TrimSpace(args.Provider)}
	if !explicit {
		defer func() { read.log(spawn, because, err) }()
	}
	refuse := func(format string, a ...any) (*remoteSpawn, string, error) {
		reason := fmt.Sprintf(format, a...)
		if !explicit {
			return nil, reason, nil
		}
		return nil, "", fmt.Errorf("host %s cannot take this session: %s; omit host to start it here", mode, reason)
	}
	remote, ok := sessions.(remoteCommands)
	if !ok {
		return refuse("this server cannot launch on workers")
	}
	if callerID == "" {
		return refuse("a spawn from outside any session has no parent there")
	}
	if reason := spawnLocalReason(args); reason != "" {
		return refuse("%s, which only this machine applies", reason)
	}
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		if explicit {
			return nil, "", err
		}
		return nil, "this board's config is unreadable: " + err.Error(), nil
	}
	names := placement.LaunchHosts(cfg.Hosts)
	if explicit {
		if !slices.Contains(names, mode) {
			return nil, "", fmt.Errorf("host %q holds no launch grant in this board's config; launch hosts are %q", mode, names)
		}
		names = []string{mode}
	} else {
		if len(names) == 0 {
			return nil, "no worker holds a launch grant", nil
		}
		// Automatic placement is an experiment that ships off: an auto
		// spawn starts here unless the operator turned it on. Naming the
		// worker explicitly (above) still launches there. Leave before
		// planning or asking a worker anything.
		if !store.AutoPlacementOn(configDir) {
			return nil, "auto placement on a worker is off; turn on Auto placement in Settings → Experimental features to allow it, or name a host explicitly", nil
		}
		// A worker with no repo of this machine's to map takes no auto
		// spawn, so leave before the plan's CPU reading costs anything.
		names = slices.DeleteFunc(names, func(name string) bool { return cfg.Hosts[name].Repo == "" })
		if len(names) == 0 {
			return nil, "no worker with a launch grant has repo set", nil
		}
	}
	plan, err := remote.PlanRemoteSpawn(callerID, sessioncmd.CreateSessionOptions{
		Tool: args.Tool, Nest: args.Nest, Provider: args.Provider, Model: args.Model, Account: args.Account,
		TrackUsageAs: args.TrackUsageAs,
	})
	if err != nil {
		return nil, "", err
	}
	read.tool, read.planned, read.plan = plan.Tool, true, plan
	if plan.Local != "" {
		return refuse("%s starts here", plan.Local)
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		host := cfg.Hosts[name]
		if explicit && args.Directory == "" {
			return false
		}
		return !startsInRepo(args.Directory, plan.CallerDirectory, host.Repo)
	})
	if len(names) == 0 {
		if !explicit {
			return nil, "its directory is outside every worker's repo", nil
		}
		return refuse("it starts sessions only in its own checkout; set repo for it in [hosts.%s] and name that directory, or omit directory", mode)
	}
	// An explicit host is asked synchronously: the launch goes there or
	// is refused, so no last-known reading decides it. Auto decides from
	// last-known loads (see placement.ReadLoads).
	var loads []placement.Load
	var readErrs []error
	if explicit {
		load, err := placement.ReadLoad(configDir, mode, cfg.Hosts[mode], plan.Tool)
		loads, readErrs = []placement.Load{load}, []error{err}
	} else {
		loads, readErrs = placement.ReadLoadsExplained(configDir, cfg.Hosts, names, plan.Tool)
	}
	read.names, read.loads, read.errs = names, loads, readErrs
	if explicit {
		switch load := loads[0]; {
		case load.Name == "":
			return refuse("%v", readErrs[0])
		case !load.Steering:
			return refuse("its Gate Inbox is too old for this session to read or message the child")
		case read.provider != "" && !load.Offers(read.provider):
			return refuse("it does not offer provider %s for %s, or is too old to take a provider", read.provider, plan.Tool)
		default:
			spawn = &remoteSpawn{name: mode, explicit: true, host: cfg.Hosts[mode], load: load, plan: plan}
			var note string
			spawn.provider, spawn.model, note = spawnRoute(args, plan, load)
			return spawn, note, nil
		}
	}
	eligible := map[string]placement.Load{}
	for _, load := range loads {
		if load.Name != "" && read.declines(load) == "" {
			eligible[load.Name] = load
		}
	}
	local := read.local()
	chosen := placement.Choose(local, loads, func(name string) bool {
		_, ok := eligible[name]
		return ok
	})
	compared := "(here: " + local.String() + "; " + strings.Join(read.workers(), "; ") + ")"
	switch {
	case chosen != "":
		spawn = &remoteSpawn{name: chosen, host: cfg.Hosts[chosen], load: eligible[chosen], plan: plan}
		var note string
		spawn.provider, spawn.model, note = spawnRoute(args, plan, spawn.load)
		because = chosen + " is less busy than this machine " + compared
		if note != "" {
			because += "; " + note
		}
		return spawn, because, nil
	case len(eligible) == 0:
		return nil, "no worker could take it " + compared, nil
	default:
		return nil, "no worker is less busy than this machine " + compared, nil
	}
}

// placementReading is what an auto placement read on its way to a
// decision, for the line that logs it.
type placementReading struct {
	caller, tool string
	// provider is the one the spawn names, which a worker must offer.
	provider string
	planned  bool
	plan     sessioncmd.RemoteSpawn
	names    []string
	loads    []placement.Load
	errs     []error
}

func (r placementReading) local() placement.Load {
	return placement.Local(r.plan.LiveAgents, r.plan.CPUPercent, r.plan.CPUKnown)
}

// workers words each worker's reading, or why it could not take the spawn.
func (r placementReading) workers() []string {
	out := make([]string, len(r.names))
	for i, name := range r.names {
		switch load := r.loads[i]; {
		case load.Name == "":
			out[i] = fmt.Sprintf("%s: %v", name, r.errs[i])
		case r.declines(load) != "":
			out[i] = fmt.Sprintf("%s: %s, %s", name, load, r.declines(load))
		default:
			out[i] = fmt.Sprintf("%s: %s", name, load)
		}
	}
	return out
}

// declines is why a worker that answered cannot take the spawn, or "".
func (r placementReading) declines(load placement.Load) string {
	switch {
	case !load.Steering:
		return "too old to steer"
	case r.provider != "" && !load.Offers(r.provider):
		return fmt.Sprintf("does not offer provider %s for %s", r.provider, r.tool)
	}
	return ""
}

func (r placementReading) log(spawn *remoteSpawn, because string, err error) {
	placed := hostLocal
	if spawn != nil {
		placed = spawn.name
	}
	attrs := []any{"caller", r.caller, "tool", r.tool, "placed", placed, "because", because}
	if r.planned {
		attrs = append(attrs, "local", r.local().String(), "local_live_known", r.plan.LiveKnown)
	}
	if len(r.names) > 0 {
		attrs = append(attrs, "workers", strings.Join(r.workers(), "; "))
	}
	logging.Info("auto placement", append(attrs, logging.Err(err))...)
}

// launchRemote starts spawn's child on its worker and files it under
// callerID. fallback is set when the worker refused the launch outright, so
// the spawn may start here instead; after any failure that leaves the
// launch unconfirmed it is not, or the child could run twice.
func launchRemote(configDir, callerID, prompt string, args createSessionArgs, spawn *remoteSpawn, sessions sessionCommands) (created sessioncmd.Session, fallback bool, err error) {
	remote, ok := sessions.(remoteCommands)
	if !ok {
		return sessioncmd.Session{}, false, errors.New("this server cannot launch on workers")
	}
	// A worker's board asks nothing before it launches, so this board's
	// launch gate asks here, the question a spawn here would put.
	release, err := remote.ConfirmRemoteLaunch(callerID, sessioncmd.CreateSessionOptions{
		Tool: spawn.plan.Tool, Name: args.Name, Prompt: prompt, Nest: args.Nest,
	})
	if err != nil {
		return sessioncmd.Session{}, false, err
	}
	launched, err := remotehost.Launch(configDir, spawn.host, sessioncmd.HostLaunchRequest{
		Tool: spawn.plan.Tool, Model: spawn.model, Provider: spawn.provider, Name: args.Name, Prompt: prompt,
		Parent: callerID, ParentName: spawn.plan.CallerName,
	})
	if err != nil {
		if errors.Is(err, remotehost.ErrUnconfirmed) {
			return sessioncmd.Session{}, false, fmt.Errorf("on worker %s: %w", spawn.name, err)
		}
		// Nothing started, so the user's confirmation stays theirs for the
		// spawn here or a retry. The load that sent the launch there is
		// disproved besides: forget it, so the next auto placement asks
		// again instead of trusting it.
		placement.Invalidate(spawn.name)
		release()
		return sessioncmd.Session{}, true, fmt.Errorf("worker %s refused the launch: %w", spawn.name, err)
	}
	if err := remote.RecordRemoteChild(store.RemoteChild{
		ParentID: callerID, Host: spawn.name, SessionID: launched.ID, Name: launched.Name,
		Tool: spawn.plan.Tool, Directory: spawn.load.Directory, CreatedAt: time.Now(),
	}); err != nil {
		return sessioncmd.Session{}, false, fmt.Errorf("session %s started on worker %s, but this board could not file it as yours, "+
			"so read and message it from Remote sessions: %w", launched.ID, spawn.name, err)
	}
	return sessioncmd.Session{
		ID: launched.ID, Name: launched.Name, Tool: spawn.plan.Tool, Model: spawn.model, Provider: spawn.provider,
		Directory: spawn.load.Directory, Host: spawn.name, Status: launched.Status, Running: launched.Running,
		SpawnedBy: callerID, AccountNote: launched.Warning,
	}, false, nil
}

// remoteChild is the session id names among those workers launched for
// callerID, if it is one.
func remoteChild(sessions sessionCommands, callerID, id string) (store.RemoteChild, bool) {
	id = strings.TrimSpace(id)
	if callerID == "" || id == "" {
		return store.RemoteChild{}, false
	}
	children, err := remoteChildrenOf(sessions, callerID)
	if err != nil {
		logging.Info("remote children unreadable", "caller", callerID, logging.Err(err))
		return store.RemoteChild{}, false
	}
	for _, child := range children {
		if child.SessionID == id {
			return child, true
		}
	}
	return store.RemoteChild{}, false
}

// launchHost is the config of the worker child runs on.
func launchHost(configDir string, child store.RemoteChild) (config.Host, error) {
	cfg, err := config.LoadDir(configDir)
	if err != nil {
		return config.Host{}, err
	}
	host, ok := cfg.Hosts[child.Host]
	if !ok || host.LaunchTokenFile == "" {
		return config.Host{}, fmt.Errorf("session %s runs on worker %s, which this board no longer holds a launch grant for", child.SessionID, child.Host)
	}
	return host, nil
}

func readRemote(configDir string, child store.RemoteChild, args readSessionArgs) (sessioncmd.ModelScreen, string, error) {
	if args.ApprovalRef != "" {
		return sessioncmd.ModelScreen{}, "", fmt.Errorf("approval_ref reaches only sessions on this machine; %s runs on worker %s", child.SessionID, child.Host)
	}
	host, err := launchHost(configDir, child)
	if err != nil {
		return sessioncmd.ModelScreen{}, "", err
	}
	screen, err := remotehost.ChildRead(configDir, host, sessioncmd.HostChildRequest{Session: child.SessionID, View: args.View, Since: args.Since})
	if err != nil {
		return sessioncmd.ModelScreen{}, "", fmt.Errorf("worker %s: %w", child.Host, err)
	}
	screen.Session.Host = child.Host
	reply := screen.ForModel()
	if args.View == "" {
		reply = reply.Capped(args.Since)
	}
	return reply, "on worker " + child.Host + ": " + sessioncmd.FormatSessionScreen(reply.Screen()), nil
}

// sendRemote queues message for child on its worker. The message id is the
// worker's, which no tool here can look up, so the structured result leaves
// it out rather than hand message_status an id it would match to another
// message.
func sendRemote(configDir, callerID string, child store.RemoteChild, args sendSessionArgs, message string) (sessioncmd.SendResult, string, error) {
	if args.RelayQuestion != "" || args.InReplyToMessageID != nil {
		return sessioncmd.SendResult{}, "", fmt.Errorf("relay_question and in_reply_to_message_id reach only sessions on this machine; %s runs on worker %s", child.SessionID, child.Host)
	}
	host, err := launchHost(configDir, child)
	if err != nil {
		return sessioncmd.SendResult{}, "", err
	}
	result, err := remotehost.ChildSend(configDir, host, sessioncmd.HostChildRequest{
		Session: child.SessionID, Parent: callerID, Message: message, Subject: args.Subject, Interrupt: args.Interrupt,
	})
	if err != nil {
		return sessioncmd.SendResult{}, "", fmt.Errorf("worker %s: %w", child.Host, err)
	}
	text := fmt.Sprintf("queued for session %s on worker %s at position %d", child.SessionID, child.Host, result.QueuePosition)
	if result.Interrupt {
		text += "; its current turn is interrupted first unless a dialog is showing"
	}
	if result.Held != "" {
		text += ". Held: " + result.Held
	}
	text += ". It has not reached the agent yet, and message_status cannot follow a message on a worker: read_session shows what the agent did with it"
	result.MessageID = 0
	return result, text, nil
}

// killRemote stops child on its worker, which keeps its row for a revive
// there. Its parent's list goes on showing it, dead, as this board shows a
// killed child of its own.
func killRemote(configDir, callerID string, child store.RemoteChild) (sessioncmd.Session, string, error) {
	host, err := launchHost(configDir, child)
	if err != nil {
		return sessioncmd.Session{}, "", err
	}
	killed, err := remotehost.ChildKill(configDir, host, sessioncmd.HostChildRequest{Session: child.SessionID, Parent: callerID})
	if err != nil {
		return sessioncmd.Session{}, "", fmt.Errorf("worker %s: %w", child.Host, err)
	}
	killed.Host = child.Host
	return killed, "on worker " + child.Host + ": " + sessioncmd.FormatKilled(killed), nil
}

// archiveRemote files child away on its worker, ending it and what it
// spawned there, and drops it from its parent's children list and waits at
// once. Restoring one is for the worker's operator, so archived false is
// refused.
func archiveRemote(configDir, callerID string, child store.RemoteChild, sessions sessionCommands, archived bool) (sessioncmd.Session, string, error) {
	if !archived {
		return sessioncmd.Session{}, "", fmt.Errorf("%s runs on worker %s, where only that board can restore it", child.SessionID, child.Host)
	}
	host, err := launchHost(configDir, child)
	if err != nil {
		return sessioncmd.Session{}, "", err
	}
	filed, err := remotehost.ChildArchive(configDir, host, sessioncmd.HostChildRequest{Session: child.SessionID, Parent: callerID})
	if err != nil {
		return sessioncmd.Session{}, "", fmt.Errorf("worker %s: %w", child.Host, err)
	}
	filed.Host = child.Host
	settleArchived(sessions, child)
	return filed, "on worker " + child.Host + ": " + sessioncmd.FormatArchiveState(filed), nil
}

// settleArchived ends child's settled grace now. The grace stands in for an
// archive a worker never makes on its own, so once the parent has archived
// the child it is over: the row is dated as settled one grace ago. A row
// settled already is cleared first, since a settle keeps the first date.
func settleArchived(sessions sessionCommands, child store.RemoteChild) {
	remote, ok := sessions.(remoteCommands)
	if !ok {
		return
	}
	var err error
	if !child.SettledAt.IsZero() {
		err = remote.SettleRemoteChild(child, time.Time{})
	}
	if err == nil {
		err = remote.SettleRemoteChild(child, time.Now().Add(-remoteSettledGrace-time.Second))
	}
	if err != nil {
		logging.Info("remote child archive not recorded", "session", child.SessionID, logging.Err(err))
	}
}

// remoteRows are the sessions workers launched for callerID, as
// list_sessions rows that pass args' filters, and a notice for each worker
// that did not answer.
func remoteRows(configDir, callerID string, args listSessionsArgs, sessions sessionCommands) ([]sessioncmd.Session, string) {
	parent := strings.TrimSpace(args.Parent)
	// Without parent "me" only a lookup by id or name reaches the workers:
	// listing every session on this board need not wait on SSH.
	lookup := parent == "" && (args.ID != "" || args.Name != "")
	if callerID == "" || args.After != "" || (parent != "me" && !lookup) {
		return nil, ""
	}
	children, err := remoteChildrenOf(sessions, callerID)
	if err != nil || len(children) == 0 {
		return nil, ""
	}
	// One named by id is found however long ago it settled, as it is still
	// read and waited on, and only its worker is asked.
	if id := strings.TrimSpace(args.ID); id != "" {
		i := slices.IndexFunc(children, func(child store.RemoteChild) bool { return child.SessionID == id })
		if i < 0 {
			return nil, ""
		}
		children = []store.RemoteChild{children[i]}
	} else if children = unsettled(children, time.Now()); len(children) == 0 {
		return nil, ""
	}
	statuses, notice := remoteStatuses(configDir, sessions, children)
	var rows []sessioncmd.Session
	for _, child := range children {
		row, ok := statuses[child.SessionID]
		if !ok {
			continue
		}
		switch {
		case args.Name != "" && args.Name != row.Name,
			args.Directory != "" && args.Directory != row.Directory,
			len(args.Status) > 0 && !slices.Contains(args.Status, row.Status):
			continue
		}
		rows = append(rows, row)
	}
	return rows, notice
}

// remoteStatuses asks each worker once for the statuses of its sessions
// among children, and keeps each child's SettledAt current. A child its
// worker no longer reports is dead; one whose worker did not answer is left
// out, and the notice names the worker.
func remoteStatuses(configDir string, sessions sessionCommands, children []store.RemoteChild) (map[string]sessioncmd.Session, string) {
	byHost := map[string][]*store.RemoteChild{}
	var hosts []string
	for i := range children {
		child := &children[i]
		if _, seen := byHost[child.Host]; !seen {
			hosts = append(hosts, child.Host)
		}
		byHost[child.Host] = append(byHost[child.Host], child)
	}
	rows := map[string]sessioncmd.Session{}
	var notice strings.Builder
	for _, name := range hosts {
		group := byHost[name]
		ids := make([]string, len(group))
		for i, child := range group {
			ids[i] = child.SessionID
		}
		reported := map[string]sessioncmd.HostSession{}
		host, err := launchHost(configDir, *group[0])
		if err == nil {
			var snapshot sessioncmd.HostSnapshot
			snapshot, err = remotehost.ChildStatus(configDir, host, sessioncmd.HostChildRequest{Sessions: ids})
			for _, session := range snapshot.Sessions {
				reported[session.ID] = session
			}
		}
		if err != nil {
			fmt.Fprintf(&notice, "Worker %s did not answer for your sessions there (%v).\n", name, err)
			continue
		}
		for _, child := range group {
			row := sessioncmd.Session{
				ID: child.SessionID, Name: child.Name, Tool: child.Tool, Directory: child.Directory,
				Host: name, Status: status.Dead,
			}
			if session, ok := reported[child.SessionID]; ok {
				row.Name, row.Status, row.Running = session.Name, session.Status, session.Running
			}
			rows[child.SessionID] = row
			settle(sessions, child, row)
		}
	}
	return rows, notice.String()
}

// settle notes the first time child is seen finished or dead, and forgets
// that once it moves again.
func settle(sessions sessionCommands, child *store.RemoteChild, row sessioncmd.Session) {
	remote, ok := sessions.(remoteCommands)
	if !ok {
		return
	}
	settled := row.Status == status.Finished || row.Status == status.Dead
	at := child.SettledAt
	switch {
	case settled && at.IsZero():
		at = time.Now()
	case !settled:
		at = time.Time{}
	}
	if at.Equal(child.SettledAt) {
		return
	}
	if err := remote.SettleRemoteChild(*child, at); err == nil {
		child.SettledAt = at
	} else {
		logging.Info("remote child settle not recorded", "session", child.SessionID, logging.Err(err))
	}
}

// waitRemote is wait_for_session over a set that includes sessions workers
// launched for callerID. handled is false when it does not, and the board's
// own wait answers. Workers are polled every remoteWaitPoll; the sessions
// here are waited on in slices of that length between polls, so an arrival
// on either side ends the call within one poll.
func waitRemote(ctx context.Context, configDir, callerID string, args waitSessionArgs, ids []string, sessions sessionCommands) (result sessioncmd.WaitResult, handled bool, err error) {
	if args.MessageID != nil || callerID == "" {
		return sessioncmd.WaitResult{}, false, nil
	}
	children, err := remoteChildrenOf(sessions, callerID)
	if err != nil || len(children) == 0 {
		return sessioncmd.WaitResult{}, false, nil
	}
	var remote []store.RemoteChild
	var local []string
	if args.Children {
		if len(ids) > 0 {
			return sessioncmd.WaitResult{}, true, errors.New("wait on children or on named sessions, not both; children is every session you spawned")
		}
		remote = unsettled(children, time.Now())
		if len(remote) == 0 {
			return sessioncmd.WaitResult{}, false, nil
		}
	} else {
		for _, id := range ids {
			index := slices.IndexFunc(children, func(child store.RemoteChild) bool { return child.SessionID == strings.TrimSpace(id) })
			if index < 0 {
				local = append(local, id)
			} else if !slices.ContainsFunc(remote, func(child store.RemoteChild) bool { return child.SessionID == children[index].SessionID }) {
				remote = append(remote, children[index])
			}
		}
		if len(remote) == 0 {
			return sessioncmd.WaitResult{}, false, nil
		}
	}
	states, err := sessioncmd.WaitStates(args.Until)
	if err != nil {
		return sessioncmd.WaitResult{}, true, err
	}
	timeout, err := sessioncmd.WaitTimeout(time.Duration(args.TimeoutS) * time.Second)
	if err != nil {
		return sessioncmd.WaitResult{}, true, err
	}
	started := time.Now()
	deadline := started.Add(timeout)
	localChildren, localSettled := args.Children, !args.Children && len(local) == 0
	var localStanding []sessioncmd.WaitStanding
	// Whether this board is running is known only from a wait on its own
	// sessions; a worker's children move without it.
	awake := true
	remoteStanding := map[string]sessioncmd.WaitStanding{}
	finish := func(result sessioncmd.WaitResult) (sessioncmd.WaitResult, bool, error) {
		result.Waited = time.Since(started).Round(time.Second).String()
		result.Standing = append(slices.Clone(localStanding), orderedStanding(remote, remoteStanding)...)
		if result.Session.ID == "" && len(result.Standing) == 1 {
			result.Session = result.Standing[0].Session
		}
		return result, true, nil
	}
	for {
		reached := pollRemote(configDir, sessions, remote, states, remoteStanding)
		if reached != nil {
			result := sessioncmd.WaitResult{Session: reached.Session, Reached: true, Outcome: "reached", ManagerAwake: awake}
			if args.IncludeDigest {
				addRemoteDigest(configDir, reached.Session, &result)
			}
			return finish(result)
		}
		remaining := time.Until(deadline)
		if !localSettled && remaining > 0 {
			opts := sessioncmd.WaitOptions{SessionIDs: local, Children: localChildren, Until: args.Until,
				Timeout: max(time.Second, min(remaining, remoteWaitPoll)), IncludeDigest: args.IncludeDigest}
			slice, err := sessions.Wait(ctx, callerID, opts)
			switch {
			case errors.Is(err, sessioncmd.ErrNoChildren):
				localSettled = true
			case err != nil:
				return sessioncmd.WaitResult{}, true, err
			default:
				localStanding, awake = slice.Standing, slice.ManagerAwake
				if slice.Reached {
					return finish(slice)
				}
				localSettled = slice.Outcome == "died"
			}
		} else if err := sleepContext(ctx, min(remaining, remoteWaitPoll)); err != nil {
			return sessioncmd.WaitResult{}, true, err
		}
		if localSettled && allDied(remote, remoteStanding) {
			result := sessioncmd.WaitResult{Outcome: "died", ManagerAwake: awake}
			if standing, ok := remoteStanding[remote[0].SessionID]; ok {
				result.Session = standing.Session
			}
			return finish(result)
		}
		if !time.Now().Before(deadline) {
			return finish(sessioncmd.WaitResult{Outcome: "timed_out", ManagerAwake: awake})
		}
	}
}

// pollRemote reads remote's statuses into standing and returns the first
// that is in one of states. A worker that does not answer leaves its
// sessions' standing as it was: a wait is late on a dropped poll rather
// than wrong.
func pollRemote(configDir string, sessions sessionCommands, remote []store.RemoteChild, states []string, standing map[string]sessioncmd.WaitStanding) *sessioncmd.WaitStanding {
	rows, _ := remoteStatuses(configDir, sessions, remote)
	var reached *sessioncmd.WaitStanding
	for _, child := range remote {
		row, ok := rows[child.SessionID]
		if !ok {
			if _, known := standing[child.SessionID]; !known {
				standing[child.SessionID] = sessioncmd.WaitStanding{Session: sessioncmd.Session{
					ID: child.SessionID, Name: child.Name, Tool: child.Tool, Directory: child.Directory, Host: child.Host,
				}, Outcome: "timed_out"}
			}
			continue
		}
		outcome := "timed_out"
		switch {
		case slices.Contains(states, row.Status):
			outcome = "reached"
		case !row.Running && row.Status != status.Hibernating:
			outcome = "died"
		}
		entry := sessioncmd.WaitStanding{Session: row, Outcome: outcome}
		standing[child.SessionID] = entry
		if outcome == "reached" && reached == nil {
			reached = &entry
		}
	}
	return reached
}

func allDied(remote []store.RemoteChild, standing map[string]sessioncmd.WaitStanding) bool {
	for _, child := range remote {
		if standing[child.SessionID].Outcome != "died" {
			return false
		}
	}
	return true
}

func orderedStanding(remote []store.RemoteChild, standing map[string]sessioncmd.WaitStanding) []sessioncmd.WaitStanding {
	ordered := make([]sessioncmd.WaitStanding, 0, len(remote))
	for _, child := range remote {
		if entry, ok := standing[child.SessionID]; ok {
			ordered = append(ordered, entry)
		}
	}
	return ordered
}

func addRemoteDigest(configDir string, session sessioncmd.Session, result *sessioncmd.WaitResult) {
	host, err := launchHost(configDir, store.RemoteChild{SessionID: session.ID, Host: session.Host})
	if err == nil {
		var screen sessioncmd.SessionScreen
		screen, err = remotehost.ChildRead(configDir, host, sessioncmd.HostChildRequest{Session: session.ID, View: sessioncmd.ReadDigestView})
		if err == nil {
			result.Digest, result.Cursor, result.Degraded = &screen.Digest, screen.Cursor, screen.Degraded
			return
		}
	}
	result.Degraded = fmt.Sprintf("the digest could not be read from worker %s: %v", session.Host, err)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
