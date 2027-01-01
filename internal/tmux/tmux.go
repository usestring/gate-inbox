// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/usestring/gate-inbox/internal/deps"
	"github.com/usestring/gate-inbox/internal/envname"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/tmuxguard"
)

const prefix = "gi_"

// DefaultSocket is tmux's own default server, the one a bare `tmux attach`
// reaches. The manager runs its sessions there so they can be attached and
// driven by hand like any other session.
const DefaultSocket = "default"

// SocketEnv names a different tmux server to run the sessions on, for putting
// the manager back on a private socket of its own.
const SocketEnv = "GATE_INBOX_TMUX_SOCKET"

// requestOption is the global tmux user option the in-session bindings set
// on their way out, naming what the manager should do with the session they
// just detached from. No binding sets it any more, but a server that
// outlived an update can still carry one that does, so the manager reads
// and clears it on every detach.
const requestOption = "@gi_request"

type Driver struct {
	bin    string
	socket string
	// owned is false on tmux's default server, which belongs to whoever is
	// at the keyboard: their sessions sit beside the managed ones, so every
	// server-scoped command the manager issues would reconfigure or tear
	// down work it never started. Server-scoped work is suppressed or
	// re-scoped to a single session when this is false.
	owned bool

	// adopted holds a Target for every session the manager took over rather
	// than created. The poll loop and the UI drive the same driver, so every
	// command resolves its target through this map under a lock.
	adoptedMu sync.RWMutex
	adopted   map[string]Target
	// backKeysOn is the foreign servers the back-to-board keys have been
	// offered to, so marking every adopted pane on one costs one list-keys.
	backKeysOn map[string]bool

	// launchNice is the nice increment a launched agent's pane runs at; see
	// SetLaunchNice. Zero runs it at the server's own priority.
	launchNice int

	// controls is the per-socket budget that caps how many control-mode
	// clients this driver may hold on any one tmux server.
	controls controlPool

	// echoWaitOverride replaces echoWait when non-zero. It exists for the
	// test that asserts the paste window is waited out: read it through
	// pasteWindow, never directly, so zero keeps production behaviour.
	echoWaitOverride time.Duration

	// forkTimeoutOverride replaces forkTimeout when non-zero, for the tests
	// that hold a tmux call on purpose: read it through forkBudget, never
	// directly, so zero keeps production behaviour.
	forkTimeoutOverride time.Duration

	// sending holds, per session, a channel closed once the paste in that
	// pane has been submitted. A submit deferred off the caller's goroutine
	// leaves the pane mid-send, and a second paste arriving before the
	// Enter would be swept up by it and submitted as one message, so every
	// paste claims the pane through this and waits its turn. See claimPane.
	sendingMu sync.Mutex
	sending   map[string]chan struct{}

	// captures is the poll loop's control-mode client per tmux server,
	// held open across passes so a board of panes costs no process forks.
	captures captureClients

	// anchors is the tmux servers this manager has put an anchor session on,
	// so exit can take them down again rather than leaving one behind per
	// server per run.
	anchorsMu sync.Mutex
	anchors   map[string]bool

	// pins is every window Resize took over, keyed by server and window id,
	// carrying the window-size each had before it did; pinBySession points a
	// session at the window it is previewed through. See pin.go.
	pinsMu       sync.Mutex
	pins         map[string]*windowPin
	pinBySession map[string]string
	// uses is the last real use seen of each client, by server and client
	// name, which decides who a previewed window is sized for. See owner.go.
	usesMu sync.Mutex
	uses   map[string]map[string]clientUse
	// journalPath is where the live pin set is written so a manager that is
	// killed outright leaves the next run something to restore from. See
	// pinjournal.go.
	journalPath string

	attachSizeLargest atomic.Bool
	paneTheme         atomic.Pointer[PaneTheme]
	paneThemePush     sync.Mutex
}

// PaneTheme is the background agent panes are rendered on. The manager
// knows that color — it paints every capture on it and repaints the
// terminal to it for a full-screen attach — but an agent inside a pane
// cannot discover it: a session nobody has attached to has only a
// control-mode client, so there is no terminal to answer an OSC 11
// background query, and the environment carries no COLORFGBG either.
// Declaring both hands an auto-detecting agent the answer the manager
// already renders, instead of leaving it to guess.
type PaneTheme struct {
	Background string // "#rrggbb"; tmux answers pane OSC 11 queries with it
	ColorFgBg  string // "fg;bg" color indexes for agents reading COLORFGBG
}

// paneThemeArgs is the option pair as a tmux command list, written at the
// scope its flags name. Both options are server-global under "-g", which is
// right only on the manager's own socket, where every session wants the same
// answer and a global option also reaches windows opened inside a session
// later. On a shared server the scope is one session instead: "-g" there
// would repaint and re-env every pane the operator has open. A session scope
// reaches that session's current window only, so a window opened inside a
// managed session afterwards keeps the server's own colours.
//
// An empty Background is the manager drawing on the terminal's own backdrop:
// the panes must carry no background of ours either. That unsets the option
// rather than merely skipping it, because window-style outlives the process
// that wrote it -- a session left painted by an earlier run would otherwise
// keep that backdrop for as long as it lives. COLORFGBG still goes out: an
// agent in a session nobody has attached to has nothing else to read.
func paneThemeArgs(t PaneTheme, scope ...string) []string {
	args := append([]string{"set-option"}, scope...)
	if t.Background == "" {
		args = append(args, "-u", "window-style")
	} else {
		args = append(args, "window-style", "bg="+t.Background)
	}
	args = append(args, ";", "set-environment")
	args = append(args, scope...)
	return append(args, "COLORFGBG", t.ColorFgBg)
}

func (d *Driver) themeScope(session string) []string {
	if d.owned {
		return []string{"-g"}
	}
	return []string{"-t", session}
}

// PublishPaneTheme records the pane colors so Create hands them to new
// sessions. It only stores the value; PushPaneTheme sends it to a running
// server. Recording is synchronous so a session created right after a theme
// change still opens on the chosen background.
func (d *Driver) PublishPaneTheme(t PaneTheme) {
	d.paneTheme.Store(&t)
}

// PushPaneTheme sends the recorded pane theme to a running server. It always
// pushes the latest published value under a lock, so concurrent pushes are
// latest-wins: whichever runs last writes the current theme rather than an
// older one it was spawned for. A server with no sessions exits immediately,
// so there is nothing to push to before the first session exists; Create
// re-applies the recorded theme in the same command list as its new-session,
// which is also what keeps the option set before the agent process can query
// it.
func (d *Driver) PushPaneTheme() error {
	d.paneThemePush.Lock()
	defer d.paneThemePush.Unlock()
	theme := d.paneTheme.Load()
	if theme == nil {
		return nil
	}
	if d.owned {
		return d.pushPaneTheme(*theme, d.themeScope(""))
	}
	// A shared server has no scope that means "the manager's sessions", so
	// the theme is written to each of them by name.
	names, err := d.managedSessions()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := d.pushPaneTheme(*theme, d.themeScope(name)); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) pushPaneTheme(theme PaneTheme, scope []string) error {
	out, err := d.combined(d.args(paneThemeArgs(theme, scope...)...))
	if err != nil {
		if noServer(string(out)) {
			return nil
		}
		return fmt.Errorf("tmux set pane theme: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// managedSessions is the live sessions the manager created, by tmux name. A
// server that is not running holds none rather than failing: the manager
// outlives the sessions it opens.
func (d *Driver) managedSessions() ([]string, error) {
	out, err := d.combined(d.args("list-sessions", "-F", "#{session_name}"))
	if err != nil {
		if noServer(string(out)) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmux list-sessions: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if name := strings.TrimSpace(line); managedName(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// NewWithSocket builds a driver bound to a named tmux server. An empty name
// takes the socket from the environment and then falls back to tmux's own
// default server. Tests pass an explicit private socket so their sessions
// never collide with the sessions already running on that server.
func NewWithSocket(socket string) (*Driver, error) {
	bin, err := exec.LookPath("tmux")
	if err != nil {
		return nil, fmt.Errorf("tmux not found on PATH: %w\n%s", err, deps.Hint("tmux"))
	}
	socket = resolveSocket(socket)
	if err := tmuxguard.SocketDirErr(); err != nil {
		return nil, err
	}
	if err := tmuxguard.Err([]string{"-L", socket}); err != nil {
		return nil, err
	}
	return &Driver{bin: bin, socket: socket, owned: OwnsSocket(socket)}, nil
}

// socketPathFromEnv rebuilds what tmux resolves -L to, without asking a
// server that may not be running. tmux reports the path with its symlinks
// resolved, so this does too and the two agree once a server exists.
func socketPathFromEnv(socket string) string {
	dir := "/tmp"
	// tmux skips a TMUX_TMPDIR it cannot resolve and falls back to /tmp. This
	// does not: a path under the missing directory finds no socket and no
	// lock, and the command itself is refused (see commandContext).
	if custom := os.Getenv("TMUX_TMPDIR"); custom != "" {
		dir = custom
	}
	// tmux takes a relative TMUX_TMPDIR from its own working directory.
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), socket)
}

// resolveSocket is the tmux server a configured value names: the value
// itself, then the environment override, then tmux's own default server.
func resolveSocket(configured string) string {
	if socket := strings.TrimSpace(configured); socket != "" {
		return socket
	}
	if socket := strings.TrimSpace(os.Getenv(SocketEnv)); socket != "" {
		return socket
	}
	return DefaultSocket
}

// OwnsSocket reports whether a socket is a server the manager may configure
// and tear down as a whole. Only a server it put itself on: tmux's default
// one is the operator's, and everything on it that the manager did not start
// has to survive the manager exactly as it was.
func OwnsSocket(socket string) bool {
	return resolveSocket(socket) != DefaultSocket
}

func (d *Driver) SocketName() string {
	return d.socket
}

// managedName reports whether a tmux session name is one of the manager's
// agent sessions, which on a shared server is the only thing separating its
// own sessions from everything else running there.
//
// The control-client anchor carries the prefix and is not one of them: it
// holds no agent, belongs on no board, and wants none of the chrome, theme or
// liveness a session gets.
func managedName(name string) bool {
	return strings.HasPrefix(name, prefix) && name != anchorSession
}

// Managed is managedName for callers outside this package. Adoption needs it:
// the manager shares tmux's default server with the operator, and whether a
// scanned pane sits in a session the manager created is what decides whether
// that session or that pane is the unit of an agent.
func Managed(name string) bool {
	return managedName(name)
}

// SessionID excludes the poll anchor, which has no session row to recover.
func SessionID(name string) (string, bool) {
	if !managedName(name) {
		return "", false
	}
	id := strings.TrimPrefix(name, prefix)
	return id, id != ""
}

func sessionName(id string) string {
	return prefix + id
}

func SessionName(id string) string {
	return sessionName(id)
}

// Target is where a session's pane actually lives: which tmux server to talk
// to, and what to write after -t once there. A managed session is the session
// named gi_<id> on the manager's own socket. An adopted session is a pane the
// manager never created, named by its pane id ("%12") on whichever server
// owns it; that id is stable for the life of the pane and is a valid -t
// target for send-keys, capture-pane, display and resize alike.
type Target struct {
	// Socket is the -L server name. Adopt fills an empty one in with the
	// manager's own socket.
	Socket string
	// Name is the -t target: "gi_<id>" for a managed session, a pane id for
	// an adopted one.
	Name string
}

// ErrAdopted marks every refusal that exists because the manager did not
// create the pane, so a caller can tell "not allowed here" from a tmux
// failure.
var ErrAdopted = errors.New("session is adopted, not managed")

// Adopt records where a session the manager did not create lives, so every
// id-taking method reaches that pane on that server instead of gi_<id> here.
// Managed sessions are never registered: they keep resolving by name, which
// is what keeps their behaviour identical to before any adoption existed.
func (d *Driver) Adopt(id string, target Target) error {
	if id == "" {
		return errors.New("adopt: empty session id")
	}
	if target.Name == "" {
		return fmt.Errorf("adopt %s: empty tmux target", id)
	}
	if target.Socket == "" {
		target.Socket = d.socket
	}
	d.adoptedMu.Lock()
	defer d.adoptedMu.Unlock()
	if d.adopted == nil {
		d.adopted = map[string]Target{}
	}
	d.adopted[id] = target
	return nil
}

// Release stops driving an adopted session. The pane keeps running: the
// manager never owned it, so letting go is the only way to end the
// relationship.
//
// Letting go includes the window sizing. A pane the manager has stopped
// previewing has no reason to stay pinned to the size of a preview panel,
// and the operator whose window it is has no way to tell that it is.
func (d *Driver) Release(id string) {
	d.unpinSession(id)
	d.unmarkAdopted(id)
	d.adoptedMu.Lock()
	defer d.adoptedMu.Unlock()
	delete(d.adopted, id)
}

// AdoptedTarget reports the recorded target for an adopted session. A managed
// session has no entry, which is the test every refusal below makes.
func (d *Driver) AdoptedTarget(id string) (Target, bool) {
	d.adoptedMu.RLock()
	defer d.adoptedMu.RUnlock()
	target, ok := d.adopted[id]
	return target, ok
}

// TargetFor resolves a session id to the server and target that reach it.
func (d *Driver) TargetFor(id string) Target {
	if target, ok := d.AdoptedTarget(id); ok {
		return target
	}
	return Target{Socket: d.socket, Name: sessionName(id)}
}

// TargetName is what a caller assembling its own tmux command line writes
// after -t. Prefer it to SessionName, which cannot know about an adopted
// pane and would aim the command at a session that does not exist.
func (d *Driver) TargetName(id string) string {
	return d.TargetFor(id).Name
}

// refuseAdopted guards everything the manager may only do to a session it
// created itself.
func (d *Driver) refuseAdopted(id, operation string) error {
	target, ok := d.AdoptedTarget(id)
	if !ok {
		return nil
	}
	return fmt.Errorf("%s: refusing to %s %s on tmux server %q: %w", id, operation, target.Name, target.Socket, ErrAdopted)
}

// tmux requires -L <socket> before the command word, and it is always named
// rather than left to tmux to infer: a bare command takes its server from
// $TMUX, so the manager -- which runs inside a pane itself -- would aim at
// whatever server it is sitting in. args names the manager's own server and
// never an adopted one, because what rides on it is server-wide: the same
// bind-key -n that gives a managed session C-q and C-\ would seize those
// keys across every session on the server. That server is now the
// operator's own by default, so the server-wide work is filtered before it
// gets here -- see owned. Work scoped to one session goes through argsAt.
func (d *Driver) args(a ...string) []string {
	return append([]string{"-L", d.socket}, a...)
}

// argsAt aims one session's command at the server that actually holds it.
func (d *Driver) argsAt(id string, a ...string) []string {
	return append([]string{"-L", d.TargetFor(id).Socket}, a...)
}

func (d *Driver) run(args ...string) (string, error) {
	out, err := d.combined(d.args(args...))
	if err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// runAt is run against a session's own server.
func (d *Driver) runAt(id string, args ...string) (string, error) {
	out, err := d.combined(d.argsAt(id, args...))
	if err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// commandListBudget is how many bytes of arguments one tmux invocation may
// carry. tmux answers a longer one with "command too long" and runs none of
// it, and the ceiling is the whole list's bytes rather than a count of the
// commands in it: measured on tmux 3.4, 150 chained set-options totalling
// 15,040 bytes are accepted where 180 totalling 18,070 are refused, and 400
// short ones pass where 250 long ones do not. The budget sits under that so
// a caller that measures before it sends is never the one that finds the
// edge.
const commandListBudget = 12 << 10

// splitCommandList cuts commands into lists small enough for tmux to accept,
// keeping their order.
//
// A caller that bounds a batch by how many ITEMS it covers is guessing, because
// the bytes each item contributes are not its to know: a session's chrome
// carries its label, and a label is whatever someone named a run. Thirty-two
// sessions of eleven commands were within the ceiling for two years of short
// names and over it the day a fleet ran a long label, which is how a working
// batch size becomes a failing one with no code change at all.
//
// A single command over the budget is returned in a list of its own: it will
// fail, and failing as itself is what lets the caller's per-item retry say
// which one.
func splitCommandList(commands [][]string) [][][]string {
	var lists [][][]string
	var current [][]string
	size := 0
	for _, command := range commands {
		cost := len(command) + 1 // the ";" that joins it to the one before
		for _, arg := range command {
			cost += len(arg)
		}
		if len(current) > 0 && size+cost > commandListBudget {
			lists = append(lists, current)
			current, size = nil, 0
		}
		current = append(current, command)
		size += cost
	}
	if len(current) > 0 {
		lists = append(lists, current)
	}
	return lists
}

// commandList joins commands into the single invocation tmux takes for a
// whole list, where any argument ending in ";" ends one command and starts
// the next, losing that character: a value that has to keep a trailing
// semicolon writes it as \;. tmux stops at the first command that fails and
// exits non-zero, so the list reports a failure the way a run per command
// did.
func commandList(commands ...[]string) []string {
	var args []string
	for _, command := range commands {
		if len(args) > 0 {
			args = append(args, ";")
		}
		args = append(args, command...)
	}
	return args
}

// afterCreateThemeLoad runs between Create loading the pane theme and writing
// it, while Create holds the push lock. Nil in production; a test sets it to
// drive a push against the held lock and prove the write ordering.
var afterCreateThemeLoad func()

func (d *Driver) Create(id, cwd, command string, env map[string]string, width, height int) error {
	// An adopted id already names a running pane. Creating gi_<id> beside it
	// would leave the manager driving one pane and reviving into another.
	if err := d.refuseAdopted(id, "create a session for"); err != nil {
		return err
	}
	d.forgetPin(id)
	if err := d.create(id, sessionName(id), cwd, command, env, width, height); err != nil {
		return err
	}
	if err := d.installSessionUX(id); err != nil {
		_ = d.Kill(id)
		return err
	}
	return nil
}

// create opens the pane Create and CreateReady both open, under name, with
// the launch script written where RunsLaunchScript looks for id's.
func (d *Driver) create(id, name, cwd, command string, env map[string]string, width, height int) error {
	var args []string
	// Ahead of the push lock: the first session opened under a shell starts it
	// once to see what it can do, and a theme write must not queue behind that.
	var shell launchShell
	if command != "" {
		shell = resolveLaunchShell()
	}
	// Hold the push lock across loading the theme and the command list that
	// writes it, so a concurrent PushPaneTheme cannot land a newer theme
	// between the load and the write and be clobbered by this stale one.
	d.paneThemePush.Lock()
	// Ahead of new-session in the same command list, so the options are in
	// place before the pane process exists and can query its background. A
	// session-scoped theme cannot go first -- its target does not exist until
	// new-session has run -- so it trails in the same list instead, which
	// still lands before the shell in the pane has drawn anything.
	var colorFgBg string
	var trailingTheme []string
	if theme := d.paneTheme.Load(); theme != nil {
		colorFgBg = theme.ColorFgBg
		scope := d.themeScope(name)
		if d.owned {
			args = append(paneThemeArgs(*theme, scope...), ";")
		} else {
			trailingTheme = append([]string{";"}, paneThemeArgs(*theme, scope...)...)
		}
	}
	if afterCreateThemeLoad != nil {
		afterCreateThemeLoad()
	}
	// The board's own credentials (envname.BoardSecrets) are used from the
	// board's process and no agent needs them, so no pane gets them: an
	// agent's model can read anything in its pane's environment. On the
	// board's own server they also leave the global environment the server
	// copied from whoever started it, so a pane opened any other way, or a
	// show-environment from inside one, finds none. tmux's default server is
	// the operator's, and its environment stays theirs to keep.
	env = withBoardSecretsWithheld(env)
	if d.owned {
		for _, key := range envname.BoardSecrets {
			args = append(args, "set-environment", "-g", "-u", key, ";")
		}
	}
	args = append(args, "new-session", "-d", "-s", name, "-c", tmuxLiteral(cwd))
	// A detached session sizes to tmux's 80x24 default and holds it until a
	// client attaches, so its pane preview renders narrow. Booting at the
	// preview panel's size makes the preview fit from the first frame.
	if width > 0 && height > 0 {
		args = append(args, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
	}
	// Launch by handing a script to a shell in a short window command.
	// Typing the full line with send-keys truncates around 1024 bytes, which
	// breaks long first prompts mid-path. A script has no practical length
	// limit, and exec'ing the user shell afterwards matches "type into a
	// shell" (pane stays up).
	var scriptPath string
	if command != "" {
		var err error
		scriptPath, err = writeLaunchScript(d.launchScriptPath(id), env, command, colorFgBg, shell)
		if err != nil {
			d.paneThemePush.Unlock()
			return err
		}
		args = append(args, withholding(env, niced(d.launchNice, shell.runScript(scriptPath))))
	}
	args = append(args, trailingTheme...)
	_, runErr := d.run(args...)
	d.paneThemePush.Unlock()
	if runErr != nil {
		if scriptPath != "" {
			os.Remove(scriptPath)
		}
		return runErr
	}
	return nil
}

// SetLaunchNice sets how much lower than the tmux server's own CPU priority
// the panes Create launches an agent in run (config.LaunchNice). The pane's
// first process takes it, so the agent and everything it spawns inherit it,
// and so does the shell the pane drops to once the agent exits. A pane made
// with no command, a terminal, is left at the server's priority. Negative
// values count as zero: an agent never runs above the server.
func (d *Driver) SetLaunchNice(increment int) {
	d.launchNice = max(increment, 0)
}

// niceBinary is the nice(1) the launch runs through, "" when there is none.
var niceBinary = sync.OnceValue(func() string {
	path, err := exec.LookPath("nice")
	if err != nil {
		logging.Info("nice not found on PATH; agents launch at the server's priority", "error", err)
		return ""
	}
	return path
})

// niced is the window command run increment lower in priority through
// nice(1), whose -n is an increment on every platform (renice's is absolute
// on util-linux and relative on BSD). nice execs the command, so the pane pid
// stays the launch shell. command is returned as it was for a zero
// increment, or when nice cannot be found: a pane that fails to start would
// cost more than one that runs at full priority.
func niced(increment int, command string) string {
	if increment <= 0 {
		return command
	}
	bin := niceBinary()
	if bin == "" {
		return command
	}
	return "exec " + ShellQuote(bin) + " -n " + strconv.Itoa(increment) + " " + strings.TrimPrefix(command, "exec ")
}

// ShellQuote wraps a string in single quotes for POSIX sh; the config
// dir on macOS contains a space, so paths sent into panes must be quoted.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// launchScriptPath names the socket as well as the session: two servers can
// hold sessions with the same id (a test run beside the live inbox, or the
// concurrent shards of one test run), and a shared path let one server's
// Kill delete the script another's pane was about to run.
func (d *Driver) launchScriptPath(id string) string {
	h := fnv.New32a()
	h.Write([]byte(d.socket))
	return filepath.Join(os.TempDir(), fmt.Sprintf("gi-launch-%08x-%s.sh", h.Sum32(), id))
}

// RunsLaunchScript reports whether a pane's start command runs the launch
// script of session id, which marks the window that session was made with. It
// matches the file name alone, so it holds whichever server wrote the script.
func RunsLaunchScript(startCommand, id string) bool {
	if id == "" {
		return false
	}
	suffix := "-" + id + ".sh"
	for _, field := range strings.FieldsFunc(startCommand, func(r rune) bool {
		return r == ' ' || r == '\'' || r == '"' || r == '\\'
	}) {
		base := filepath.Base(field)
		if strings.HasPrefix(base, "gi-launch-") && strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}

// exitStatusVar holds the agent's exit status until the script records it.
const exitStatusVar = "gi_agent_exit"

// exitFileClear drops the previous agent's record before this one starts, and
// exitFileWrite leaves this one's. Both are no-ops for a session launched
// without the variable naming the file. The write never creates the directory
// (the launch does): a pane outliving its board's home must not put it back.
const (
	exitFileClear = `[ -z "$` + envname.ExitFile + `" ] || rm -f "$` + envname.ExitFile + `"` + "\n"
	exitFileWrite = `[ -z "$` + envname.ExitFile + `" ] || printf '%s\n' "$` + exitStatusVar + `" > "$` + envname.ExitFile + `" 2>/dev/null` + "\n"
)

// Withheld is the env value that keeps a variable out of the pane entirely.
// An export of "" is not enough: the pane's first process inherits the tmux
// server's environment, fixed when the server started, and keeps it in its
// own environ for its children to read whatever the script exports later.
// So a withheld variable is dropped from that first process's environment
// as well as unset in the script, after any startup file that set it again.
const Withheld = "\x00withheld"

// Lookup is env's value for key, "" when the launch withholds it: a reader
// asking whether a variable is set must not take the marker for a value.
func Lookup(env map[string]string, key string) string {
	if value := env[key]; value != Withheld {
		return value
	}
	return ""
}

// Visible is a copy of env without the variables it withholds: the
// environment the session will actually see.
func Visible(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for key, value := range env {
		if value != Withheld {
			out[key] = value
		}
	}
	return out
}

// withBoardSecretsWithheld is env with every board secret withheld, as a
// copy: the caller's map is the launch's and stays as it was.
func withBoardSecretsWithheld(env map[string]string) map[string]string {
	out := make(map[string]string, len(env)+len(envname.BoardSecrets))
	for key, value := range env {
		out[key] = value
	}
	for _, key := range envname.BoardSecrets {
		out[key] = Withheld
	}
	return out
}

// withholding is command started without the withheld variables, or command
// itself when there are none. It execs, so the shell tmux runs the window
// command under does not stay behind holding them. A command that already
// execs has that exec dropped: env runs programs, not shell builtins, and
// would fail on a literal exec with 127.
func withholding(env map[string]string, command string) string {
	var keys []string
	for key, value := range env {
		if value == Withheld {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return command
	}
	sort.Strings(keys)
	prefix := "exec env"
	for _, key := range keys {
		prefix += " -u " + ShellQuote(key)
	}
	return prefix + " " + strings.TrimPrefix(command, "exec ")
}

// filterMallocNoise runs command with its stderr through a filter dropping
// the "MallocStackLogging: can't turn off malloc stack logging" lines macOS
// libmalloc prints for every process Claude Code spawns. They land on the
// pane over the TUI, and enough of them bury it. Only stderr is filtered, and
// only while the agent runs: the shell the pane drops to gets the terminal
// back untouched. The filter is started from a subshell so it never becomes
// a job the fg loop would wait on, and absolute paths keep the operator's
// aliases out of it. When the fifo cannot be made the agent runs unfiltered.
func filterMallocNoise(command string) string {
	return `gi_stderr=$(/usr/bin/mktemp -u "${TMPDIR:-/tmp}/gi-stderr.XXXXXX") && /usr/bin/mkfifo -m 600 "$gi_stderr" && ` +
		`(/usr/bin/grep -av --line-buffered 'MallocStackLogging:' <"$gi_stderr" >&2 &) || gi_stderr=` + "\n" +
		`{ [ -z "$gi_stderr" ] || command rm -f "$gi_stderr"; ` + command + "\n" +
		`} 2>"${gi_stderr:-/dev/stderr}"`
}

// writeLaunchScript writes the script a pane runs. The body stays POSIX: the
// shell it runs under is the operator's, and runsLoginScript is what vouches
// for that shell being able to read it.
//
// The session environment rides as export lines in the script body rather
// than assignments prefixed to the command: a prefix would put every value,
// including API keys, in the process listing for anyone on the box to read,
// while the script file itself is owner-only. The exports also reach the
// shell the pane drops to once the agent exits, not just the agent process.
//
// The script removes itself first thing: the shell already has it open, and
// a key it exports (a provider's, an account's token) must not sit in
// $TMPDIR for the life of the session. It names its own path rather than $0,
// which a shell that sources it sets to the shell's name.
func writeLaunchScript(path string, env map[string]string, command, colorFgBg string, shell launchShell) (string, error) {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var body strings.Builder
	body.WriteString("#!/bin/sh\n")
	body.WriteString("command rm -f " + ShellQuote(path) + "\n")
	for _, key := range keys {
		if env[key] == Withheld {
			body.WriteString("unset " + key + "\n")
			continue
		}
		body.WriteString("export " + key + "=" + ShellQuote(env[key]) + "\n")
	}
	// Export COLORFGBG in the pane itself. The global option tmux carries in
	// its environment does not reach this first process — it inherits the
	// server's own environment, fixed when the server started, so a host
	// shell that exports COLORFGBG hands the agent that stale pair instead.
	// Exporting here lands the theme's value on the agent regardless, and it
	// comes last so it wins over anything the session environment carried.
	if colorFgBg != "" {
		body.WriteString("export COLORFGBG=" + ShellQuote(colorFgBg) + "\n")
	}
	if shell.readsStartupFiles() {
		// Startup files print: a themed prompt, a MOTD, an oh-my-zsh notice.
		// The pane's first bytes are also what decides a session has stopped
		// starting up, so the banner is wiped before the agent runs rather
		// than read as its output.
		body.WriteString("printf '\\033[2J\\033[3J\\033[H'\n")
	}
	// A stopped agent is not a finished one. Under the login shell the agent
	// is a job, and a job the terminal is taken from (SIGTTIN when another
	// process makes itself the pane's foreground group, or a stray SIGTSTP)
	// returns control here stopped rather than exited. Falling straight
	// through to the exec below orphans it: the pane drops to a prompt that
	// reads as the agent having died, every message the manager then pastes
	// lands in that prompt, and the agent sits stopped with no shell left to
	// fg it. fg hands the terminal back to the job and continues it, and
	// fails once no job is left, which is the exit the line waits for. Under
	// a shell with no job control fg fails at once and nothing changes.
	//
	// The exit status is recorded between the agent and the shell the pane
	// drops to, so the next start can tell an agent the operator quit (0)
	// from one that crashed. A stopped agent reports its stop here rather
	// than its exit, which reads as no verdict either way.
	if runtime.GOOS == "darwin" && env[envname.StatusFile] != "" {
		command = filterMallocNoise(command)
	}
	body.WriteString(exitFileClear + command + "\n" + exitStatusVar + "=$?\nwhile fg >/dev/null 2>&1; do :; done\n" + exitFileWrite + shell.execLine() + "\n")
	if err := os.WriteFile(path, []byte(body.String()), 0o700); err != nil {
		return "", fmt.Errorf("launch script: %w", err)
	}
	return path, nil
}

func (d *Driver) installSessionUX(id string) error {
	if err := d.refuseAdopted(id, "install session UX on"); err != nil {
		return err
	}
	if err := d.EnsureBindings(); err != nil {
		return err
	}
	if err := d.styleStatusBar(id); err != nil {
		return err
	}
	if _, err := d.run("set-option", "-t", sessionName(id), "status-left", ""); err != nil {
		return err
	}
	// Recorded while the session holds nothing else, so Kill can tell its
	// own window from any opened in it later. See ownWindow.
	_, err := d.run("set-option", "-F", "-t", "="+sessionName(id)+":", homeOption, "#{window_id}")
	return err
}

// homeOption is the session option naming the window a managed session was
// created with.
const homeOption = "@gi-home"

// Tmux answers an un-overridden session option with an empty string rather than the global option.
func (d *Driver) resolvedOption(name, option string) (string, error) {
	value, err := d.run("show-options", "-t", name, "-v", option)
	if err != nil {
		return "", err
	}
	if value = strings.TrimSpace(value); value != "" {
		return value, nil
	}
	global, err := d.run("show-options", "-g", "-v", option)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(global), nil
}

// styleStatusBar sets a session's status bar chrome, leaving status-left (the
// name label) untouched so re-styling a live session keeps its label. An
// adopted session is refused: these options are session-wide on a server the
// manager does not own, so they would repaint a bar somebody else set up.
func (d *Driver) styleStatusBar(id string) error {
	if err := d.refuseAdopted(id, "restyle the status bar of"); err != nil {
		return err
	}
	name := sessionName(id)
	primary, err := d.resolvedOption(name, "prefix")
	if err != nil {
		return err
	}
	secondary, err := d.resolvedOption(name, "prefix2")
	if err != nil {
		return err
	}
	options := [][]string{
		{"set-option", "-t", name, "status", "on"},
		// The default status-right-length of 40 truncates the hints, so widen it
		// to fit the whole footer, including the configured-prefix fallback.
		{"set-option", "-t", name, "status-right-length", "100"},
		{"set-option", "-t", name, "status-right", attachStatusRight(primary, secondary)},
		{"set-option", "-t", name, "status-style", "bg=colour236,fg=colour249"},
		// hide the "0:windowname*" window list; it reads as noise here
		{"set-option", "-t", name, "window-status-format", ""},
		{"set-option", "-t", name, "window-status-current-format", ""},
		// mouse on so tmux handles scrollback per-session instead of the
		// terminal emulator, whose buffer carries content from prior attaches.
		{"set-option", "-t", name, "mouse", "on"},
	}
	_, err = d.run(commandList(options...)...)
	return err
}

func attachStatusRight(primary, secondary string) string {
	exits := make([]string, 0, 2)
	if primary != "C-q" && secondary != "C-q" {
		exits = append(exits, "Ctrl+q")
	}
	for _, candidate := range []string{primary, secondary} {
		if candidate != "" && candidate != "None" {
			exits = append(exits, candidate+" d")
			break
		}
	}
	return " Gate Inbox · " + strings.Join(exits, " / ") + " = back "
}

// leaveCondition is when C-q and C-\ detach: only in the window a managed
// session was created with. Any other window the operator opened in that
// session -- the manager itself among them -- keeps the key, so a manager run
// inside a gi_ session is not detached from under its own leave keys. A
// session made before homeOption existed has no home recorded and detaches
// from every window, as it always did.
const leaveCondition = "#{&&:#{m:" + prefix + "*,#{session_name}},#{||:#{==:#{window_id},#{" + homeOption + "}},#{==:#{" + homeOption + "},}}}"

// legacyLeaveCondition is the condition earlier runs bound, which detached
// from every window of a gi_ session. sharedBindings replaces it, as it does
// every back-key binding an earlier run installed (ownBackBinding).
const legacyLeaveCondition = "#{m:" + prefix + "*,#{session_name}}"

func (d *Driver) EnsureBindings() error {
	binds := append(backBindings(), [][]string{
		// The editor key sat on C-o, then F3, then M-o until the action was
		// removed; C-r opened the review the manager no longer has. A server
		// that outlives the update still carries those bindings until they
		// are dropped.
		{"unbind-key", "-n", "M-o"},
		{"unbind-key", "-n", "C-o"},
		{"unbind-key", "-n", "C-r"},
		{"unbind-key", "-n", "F3"},
		// Restore the standard fallback when the prefix shadows a direct binding.
		{"bind-key", "-T", "prefix", "d", "detach-client"},
	}...)
	if !d.owned {
		var err error
		binds, err = d.sharedBindings(d.socket, binds)
		if err != nil || len(binds) == 0 {
			return err
		}
	}
	// Nothing needs the setup without a server: Create runs this again once a
	// session brings the server up. -N keeps bind-key from starting one, since
	// a server started with no session runs the operator's tmux.conf, and a
	// plugin there that calls back into tmux from a blocking run-shell wedges
	// it for good instead of letting it exit.
	if _, err := d.run(append([]string{"-N"}, commandList(binds...)...)...); err != nil && !noServer(err.Error()) {
		return err
	}
	return nil
}

// sharedBindings is the part of a binding list that may be installed on a
// server the manager does not own.
//
// A root-table bind-key only, and only for a key nothing has bound yet.
// Everything else in the list rewrites configuration that belongs to the
// operator -- an unbind-key drops a binding they may be using, and a binding
// in the prefix table overwrites what their own config put there -- and a key
// already bound is theirs too, however much the manager would like it. The
// one bound key that is not theirs is the back-to-board binding an earlier
// run installed, which is recognised (ownBackBinding) and replaced, so a
// changed condition reaches a shared server without waiting for the key to
// come free.
func (d *Driver) sharedBindings(socket string, binds [][]string) ([][]string, error) {
	bound, running, err := d.rootKeys(socket)
	if err != nil {
		return nil, err
	}
	// With no server up there is no session of ours to bind for, and
	// bind-key would start one just to hold the bindings.
	if !running {
		return nil, nil
	}
	var kept [][]string
	for _, bind := range binds {
		if len(bind) < 3 || bind[0] != "bind-key" || bind[1] != "-n" {
			continue
		}
		if line, taken := bound[bind[2]]; taken && !ownBackBinding(line) {
			continue
		}
		kept = append(kept, bind)
	}
	return kept, nil
}

// rootKeys is every key bound in the root table, and whether a server
// answered at all.
func (d *Driver) rootKeys(socket string) (map[string]string, bool, error) {
	// -N: asking must not start a server. One started for list-keys runs the
	// operator's tmux.conf, and a plugin calling back into tmux from a
	// blocking run-shell wedges it; three such servers were found alive after
	// 10-15 days, each holding its plugin's shell.
	out, err := d.combined([]string{"-N", "-L", socket, "list-keys", "-T", "root"})
	if err != nil {
		if noServer(string(out)) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("tmux list-keys: %w: %s", err, strings.TrimSpace(string(out)))
	}
	keys := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if key := rootKeyName(line); key != "" {
			keys[key] = line
		}
	}
	return keys, true, nil
}

// rootKeyName reads the key out of one list-keys line, which tmux prints as
// the bind-key command that would recreate the binding.
func rootKeyName(line string) string {
	fields := strings.Fields(line)
	for i := 0; i+2 < len(fields); i++ {
		if fields[i] == "-T" && fields[i+1] == "root" {
			return unquoteKey(fields[i+2])
		}
	}
	return ""
}

// unquoteKey turns a key as list-keys prints it back into the name bind-key
// takes: tmux writes it the way it would parse it again, so a backslash
// arrives escaped and a key whose name needs quoting arrives quoted.
func unquoteKey(key string) string {
	if len(key) >= 2 && strings.HasPrefix(key, "'") && strings.HasSuffix(key, "'") {
		key = key[1 : len(key)-1]
	}
	return strings.ReplaceAll(key, `\\`, `\`)
}

// RefreshChrome re-applies the status bar chrome to a live session so a
// session created before a manager update picks up the current footer,
// without disturbing its name label.
func (d *Driver) RefreshChrome(id string) error {
	return d.styleStatusBar(id)
}

// SendText delivers text into the session's pane and presses Enter, so the
// agent inside receives it as a user message. It returns once the Enter has
// gone out, so it spends whatever window the pane takes to draw the paste;
// a caller that cannot stall for a pane sends with SendTextAsync instead.
func (d *Driver) SendText(id, text string) error {
	submit, err := d.pasteHoldingSubmit(id, text, nil)
	if err != nil {
		return err
	}
	return submit()
}

// SendTextAsync delivers text the way SendText does, but hands the wait for
// the pane to draw the paste, and the Enter that follows it, to a goroutine.
// It returns as soon as the text is in the pane. submitted is called once,
// later, with whatever the submit cost; a paste that never got that far
// reports through the returned error instead and submitted is not called.
//
// A pane mid-turn is exactly the pane that will not draw a paste promptly,
// so this is how the poll pass sends; what that was costing the board is in
// internal/ui/asyncsend.go.
//
// The caller judged the pane from a capture taken before the paste, and an
// agent mid-turn can put a dialog up in between. A dialog swallows the paste
// and takes the Enter as its answer, ticking or picking whatever row its
// cursor is on. So hold, when non-nil, is shown the pane twice. The first
// look is just before the paste: reporting true pastes nothing and returns
// ErrPasteHeld. The second is just before the Enter: reporting true leaves
// the Enter unpressed and submitted gets ErrSubmitHeld.
func (d *Driver) SendTextAsync(id, text string, hold func(pane string) bool, submitted func(error)) error {
	submit, err := d.pasteHoldingSubmit(id, text, hold)
	if err != nil {
		return err
	}
	go func() { submitted(submit()) }()
	return nil
}

// SendKeys delivers exact tmux key names to a session. Keeping each key as
// its own argv entry avoids routing agent-supplied input through a shell.
func (d *Driver) SendKeys(id string, keys ...string) error {
	args := []string{"send-keys", "-t", d.TargetName(id), "--"}
	_, err := d.runAt(id, append(args, keys...)...)
	return err
}

// Paste delivers text into the session's pane without submitting it. The
// focus path uses this for clipboard pastes: sending the bytes as raw
// keystrokes would turn every newline into an Enter press and submit the
// agent's prompt mid-paste.
func (d *Driver) Paste(id, text string) error {
	done := d.claimPane(id)
	defer d.releasePane(id, done)
	return d.paste(id, text)
}

var pasteSeq atomic.Uint64

// Only a pane that draws neither the paste nor a label in its place waits out
// echoWait; an agent redraws a paste in tens of milliseconds, even mid-launch.
const (
	echoWait = time.Second
	echoPoll = 25 * time.Millisecond
)

// pasteWindow is the window a paste is actually given. Production leaves
// echoWaitOverride at zero and so gets echoWait; the override exists so a
// test can watch the window be waited out without waiting it.
func (d *Driver) pasteWindow() time.Duration {
	if d.echoWaitOverride > 0 {
		return d.echoWaitOverride
	}
	return echoWait
}

// pasteHoldingSubmit puts the text in the pane and hands back the Enter it
// is still owed: calling that gives the pane its window to draw the paste
// and then presses Enter. The two are split so the window can be waited
// somewhere other than the caller, never so that it can be skipped -- both
// writes reach one pty, and a pane too busy to read between them takes the
// carriage return as part of the bracketed paste rather than as a submit,
// stranding the message in the composer.
//
// Until the returned submit has run, the pane counts as mid-send: another
// paste landing in it before the Enter would be swept up by that Enter and
// submitted as one message, so the paste paths wait their turn here.
// Operator keystrokes deliberately do not wait -- they already race a
// synchronous send's Enter, and delivery is held off a pane someone is
// typing into by rules further up rather than by a lock down here.
// ErrSubmitHeld reports a paste left unsubmitted because the pane showed
// something the Enter would have answered.
var ErrSubmitHeld = errors.New("the pane put up a dialog before the paste was submitted, so Enter was not pressed")

// ErrPasteHeld reports a paste that never went out, because the pane was
// already showing something the paste would have landed in. Nothing reached
// the pane, so the caller can leave the text queued and try again.
//
// The check before the Enter cannot cover this case. A question dialog with a
// free-text row takes a paste as typing: Claude's AskUserQuestion moves its
// cursor to "Type something." and fills that row with the text. Holding the
// Enter afterwards leaves the dialog with a stranger's message in its answer
// field. The caller's capture predates the paste by a whole poll pass, plus
// any wait for the send ahead of it on this pane, and a session that queues
// typed input mid-turn can raise its dialog anywhere in that gap.
var ErrPasteHeld = errors.New("the pane was showing a dialog when the paste was due, so nothing was pasted")

func (d *Driver) pasteHoldingSubmit(id, text string, hold func(pane string) bool) (func() error, error) {
	done := d.claimPane(id)
	before, baseline := d.capturePlain(id)
	// Read after the claim, so the pane is checked as it is now rather than
	// as it was before an earlier send to it settled.
	if hold != nil && baseline == nil && hold(before) {
		d.releasePane(id, done)
		return nil, ErrPasteHeld
	}
	if err := d.paste(id, text); err != nil {
		d.releasePane(id, done)
		return nil, err
	}
	return func() error {
		defer d.releasePane(id, done)
		if baseline != nil {
			// Without a baseline, text already on screen reads as the new
			// paste, so the pane gets the whole window to draw it rather
			// than a match.
			time.Sleep(d.pasteWindow())
		} else {
			d.awaitPasteEcho(id, before, text)
		}
		if hold != nil {
			pane, err := d.capturePlain(id)
			if err != nil {
				return fmt.Errorf("capture pane before submitting: %w", err)
			}
			if hold(pane) {
				return ErrSubmitHeld
			}
		}
		_, err := d.runAt(id, "send-keys", "-t", d.TargetName(id), "Enter")
		return err
	}, nil
}

// claimPane waits for whatever is part way through this session's pane and
// then claims it, in one step: a two-step look-then-claim would let two
// pastes both find the pane free and interleave in it.
func (d *Driver) claimPane(id string) chan struct{} {
	for {
		d.sendingMu.Lock()
		held := d.sending[id]
		if held == nil {
			done := make(chan struct{})
			if d.sending == nil {
				d.sending = make(map[string]chan struct{})
			}
			d.sending[id] = done
			d.sendingMu.Unlock()
			return done
		}
		d.sendingMu.Unlock()
		<-held
	}
}

func (d *Driver) releasePane(id string, done chan struct{}) {
	d.sendingMu.Lock()
	if d.sending[id] == done {
		delete(d.sending, id)
	}
	d.sendingMu.Unlock()
	close(done)
}

// collapsedPasteLabels open the label an agent draws instead of a long paste:
// Claude Code's "[Pasted text #3 +5 lines]", OpenCode's "[Pasted ~6 lines]",
// Codex's "[Pasted Content 1200 chars]" and Pi's "[paste #1 +12 lines]" or
// "[paste #1 1200 chars]". Pi draws its label in lower case, for any paste
// over ten lines or a thousand characters.
var collapsedPasteLabels = []string{"[Pasted text #", "[Pasted ~", "[Pasted Content ", "[paste #"}

func countCollapsedPastes(pane string) int {
	n := 0
	for _, label := range collapsedPasteLabels {
		n += strings.Count(pane, label)
	}
	return n
}

// awaitPasteEcho returns once one more copy of the paste's opening, or one
// more collapsed-paste label, is on screen than before it. A label gives the
// paste's full size, so the agent drew it only after reading the paste to its
// end. Counting rather than matching copes with labels an earlier paste left
// in view, and with OpenCode drawing the same label for two pastes.
func (d *Driver) awaitPasteEcho(id, before, text string) {
	opening := MessageOpening(text)
	if opening == "" {
		return
	}
	was, collapsed := strings.Count(before, opening), countCollapsedPastes(before)
	deadline := time.Now().Add(d.pasteWindow())
	for {
		if pane, err := d.capturePlain(id); err == nil &&
			(strings.Count(pane, opening) > was || countCollapsedPastes(pane) > collapsed) {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(echoPoll)
	}
}

// MessageOpening is the slice of a message to look for in a pane: its first
// line with anything on it, cut short because a composer wraps a long line
// and would split any longer match. A message that opens on a blank line
// still has to be waited for, so the blank lines are skipped rather than
// answered with nothing to match.
func MessageOpening(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if runes := []rune(line); len(runes) > 16 {
			line = strings.TrimSpace(string(runes[:16]))
		}
		return line
	}
	return ""
}

// paste loads text into a tmux buffer and pastes it into the pane.
// tmux send-keys silently stops around 1024 bytes; load-buffer does not.
func (d *Driver) paste(id, text string) error {
	file, err := os.CreateTemp("", "gi-paste-*")
	if err != nil {
		return fmt.Errorf("paste temp file: %w", err)
	}
	path := file.Name()
	defer os.Remove(path)
	if _, err := file.WriteString(text); err != nil {
		file.Close()
		return fmt.Errorf("paste temp write: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("paste temp close: %w", err)
	}
	// tmux buffers are server-wide, and every agent's MCP process pastes too.
	buf := fmt.Sprintf("gi_paste_%d_%d", os.Getpid(), pasteSeq.Add(1))
	if _, err := d.runAt(id, "load-buffer", "-b", buf, path); err != nil {
		return err
	}
	// Preserve bracketed-paste boundaries when the pane application requests
	// them. Codex uses paste-burst detection without these markers and can
	// consume the immediately following Enter as part of the paste, leaving
	// the prompt in its composer instead of submitting it.
	if _, err := d.runAt(id, "paste-buffer", "-p", "-d", "-b", buf, "-t", d.TargetName(id)); err != nil {
		_, _ = d.runAt(id, "delete-buffer", "-b", buf)
		return err
	}
	return nil
}

// SendRaw runs one pre-assembled tmux command line. The focus path builds
// send-keys commands from fixed tokens and hex codes, so whitespace
// splitting is exact; nothing quoted ever rides through here.
func (d *Driver) SendRaw(command string) error {
	_, err := d.run(strings.Fields(command)...)
	return err
}

// SendRawAt runs one pre-assembled tmux command line against the server that
// owns a session. SendRaw carries no id, so it stays on the manager's own
// socket, which reaches nothing for an adopted pane; build the -t target with
// TargetName and send it here instead.
func (d *Driver) SendRawAt(id, command string) error {
	if d.PipeSend(id, command) {
		return nil
	}
	_, err := d.runAt(id, strings.Fields(command)...)
	return err
}

// SetLabel puts the session's name and group path in the status bar's
// left side, replacing the hidden window list.
func (d *Driver) SetLabel(id, label string) error {
	if err := d.refuseAdopted(id, "relabel the status bar of"); err != nil {
		return err
	}
	name := sessionName(id)
	if _, err := d.run("set-option", "-t", name, "status-left-length", "80"); err != nil {
		return err
	}
	if _, err := d.run("set-option", "-t", name, "status-left", " "+sanitizeFormat(label)+" "); err != nil {
		return err
	}
	// The window name is the tab: wherever tmux draws its own window list -- an
	// attached session, another client, the chooser -- a renamed session whose
	// tab still reads the command that started it is one session wearing two
	// names. rename-window also turns tmux's automatic renaming off for that
	// window, so the name survives the next command the pane runs.
	_, err := d.run("rename-window", "-t", name, sanitizeFormat(label))
	return err
}

// sanitizeFormat neutralizes tmux format expansion in user-supplied text.
// Status bars expand #(shell command) and friends, so a session named
// "#(cmd)" would otherwise execute when the bar renders. tmux escapes
// a literal # as ##. Control characters are dropped.
func sanitizeFormat(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return strings.ReplaceAll(s, "#", "##")
}

// A missing tmux server means no request rather than an error: the
// manager outlives the sessions it opens.
func (d *Driver) PendingRequest() (string, error) {
	out, err := d.combined(d.args("show-option", "-gqv", requestOption))
	if err != nil {
		if noServer(string(out)) {
			return "", nil
		}
		return "", fmt.Errorf("tmux show-option %s: %w: %s", requestOption, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// ClearRequest unsets the marker so a request is carried out once.
func (d *Driver) ClearRequest() error {
	_, err := d.run("set-option", "-gu", requestOption)
	return err
}

// AttachCommand hands the terminal over to a session's pane.
//
// Where the manager runs decides how. Outside tmux, or on a different server
// from the target, it is a plain attach-session with $TMUX dropped: tmux
// refuses that attach as accidental nesting ("sessions should be nested with
// care"), and here the nesting is the whole point -- the manager's screen
// already fills this terminal, and the attach replaces it until the operator
// detaches.
//
// On the target's own server a nested client is never safe, whatever session
// it lands in. Its terminal is a pane of that same server, so the one
// single-threaded process both writes the client's output into the pty and is
// the only reader that drains it. A burst bigger than the pty buffer leaves the
// server blocked in that write with nothing left to read it, and every tmux
// command on the machine hangs behind it. Measured, not reasoned: a server
// nine days old sat in writev() to its own pane's tty until the tty was
// flushed from outside, and killing the nested client did not free it. So on
// the same server the operator's existing client is moved instead
// (switchCommand), and no second client exists to feed back into it.
//
// The one attach the nesting guard was right about is the session the manager
// is running in, which would put its screen inside itself -- and that is every
// pane in the session, not just the manager's own. An adopted sibling pane
// resolves to the same session name. $TMUX stays on for any target in the
// manager's own session so tmux refuses it, and its refusal reaches the
// operator as the error it is.
//
// The -t is always an exact session name, never the pane. tmux resolves a
// pane id to its session, but attach-session given one also makes that pane's
// window the session's current window -- and every client of a session shows
// the session's current window, so attaching to an adopted pane walked the
// operator's own terminal to another window under them. Measured, not
// reasoned: a session sitting on window 0 with a real client watching it is
// on window 1 the moment the manager attaches to a pane in window 1.
//
// The "=" prefix is what keeps that a property of the code. It forces exact
// session-name matching, so a target that is a pane id cannot quietly resolve
// to the pane's session; tmux refuses it by name instead ("can't find
// session: %1"). A future caller that passes the wrong thing gets an error,
// not somebody else's window.
func (d *Driver) AttachCommand(id string) *exec.Cmd {
	target := d.TargetFor(id)
	session, window, pane := d.attachTarget(target)
	home, onServer := d.managerSession(target)
	nested := onServer && home == session
	// The client a switch moves, named before the switch rather than left to
	// tmux. See switchClient.
	client := ""
	if onServer && !nested {
		client = d.switchClient(target.Socket, home)
	}
	args := []string{"attach-session", "-t", "=" + session}
	if window != "" {
		// Landing on the pane the operator picked, but only when this attach
		// is the session's only client. Selecting a window moves it for every
		// client of the session, which is the harm above; with nobody else
		// there, there is nobody to move.
		//
		// The select runs after the attach, and the guard counts one client
		// rather than none, because that is what removes the race: by then
		// this client exists, so "1" means "and no others", decided inside
		// tmux in the same command list rather than by a count this process
		// read and then acted on. A client that attaches later arrives at the
		// window this one chose, which is what attaching to a session does
		// anyway.
		//
		// The cost when somebody else is watching: the operator lands on
		// whatever window that session is showing, not the pane they picked.
		// Giving them both means a session group (new-session -t), which
		// carries its own current window -- a new session on the operator's
		// server, and a bigger change than this one.
		selects := "select-window -t " + window
		if pane != "" {
			selects += " ; select-pane -t " + pane
		}
		args = append(args, ";", "if-shell", "-F", "-t", "="+session,
			"#{==:#{session_attached},1}", selects)
	}
	if pane != "" {
		// The client this attach makes is the board's: the back key detaches
		// it, and only it, from an adopted pane (backkey.go). Said once on
		// arrival, since the pane's own status bar is not the board's to
		// change.
		if client != "" {
			args = append(args, ";", "set-option", "-t", "="+session+":", clientOption, client)
		} else {
			args = append(args, ";", "set-option", "-t", "="+session+":", "-F", clientOption, "#{client_name}")
		}
		if key := d.backKeyOn(target.Socket); key != "" {
			hint := "Gate Inbox: " + key + " = back to the board"
			args = append(args, ";", "if-shell", "-F", "#{version}",
				"display-message -d 4000 '"+hint+"'", "display-message '"+hint+"'")
		}
	}
	tmuxguard.Enforce([]string{"-L", target.Socket})
	mode := "attach"
	var cmd *exec.Cmd
	switch {
	case nested:
		cmd = d.terminalCommand(append([]string{"-L", target.Socket}, args...)...)
	case onServer:
		mode = "switch"
		switchArgs, channel := switchCommand(home, client, args)
		cmd = d.terminalCommand(append([]string{"-L", target.Socket}, switchArgs...)...)
		cmd = boundedSwitch(cmd, target.Socket, channel, home)
	default:
		cmd = d.terminalCommand(append([]string{"-L", target.Socket}, args...)...)
		cmd.Env = envWithoutTmux(cmd.Env)
	}
	// The manager handing the terminal to tmux: without a record here, a
	// report that it "dropped out of the TUI" has nothing to check.
	logging.Info("tmux attach", "session", id, "socket", target.Socket,
		"target", "="+session, "window", window, "pane", pane, "nested", nested, "mode", mode)
	return cmd
}

// returnHook is the hook array index switchCommand borrows on the manager's
// session. tmux runs every set index of a hook, so a high one leaves the
// operator's own hooks, which start at 0, alone.
const returnHook = "[9047]"

var returnSeq atomic.Uint64

// switchCommand turns an attach-session command list into one that moves the
// operator's current client to the target and blocks until that client is
// back in home, the manager's session. The block is what keeps the caller's
// contract: the manager's screen stays released while the operator is away
// and comes back when they do, as it does after a detach.
//
// Coming back is either a switch into home (prefix-L, choose-tree) or, after
// a detach from the target, a fresh attach to it; both hooks are armed and
// whichever fires first disarms both. wait-for latches a signal sent before
// anyone waits, so a return faster than this command reaching its wait is not
// lost. The switch needs $TMUX, which is how tmux finds the client to move.
//
// With the moved client named, a switch back into home counts only for that
// client, and its detach from wherever it is -- the back key's way out, or a
// phone whose connection dropped -- returns the board too, instead of
// leaving it blank for every other terminal until one attaches. Any client
// attaching to home still returns it: a phone whose connection hangs (a dead
// ssh, mosh) never detaches, and the laptop arriving is then the only way
// back. Resize leaves the agent's window alone while the phone is still on
// it. Without a name -- the client could not be read -- the hooks are the
// unconditional pair this always had.
func switchCommand(home, client string, attach []string) ([]string, string) {
	channel := fmt.Sprintf("gi-return-%d-%d", os.Getpid(), returnSeq.Add(1))
	seat := returnSeat(home)
	var args []string
	if client == "" {
		signal := "wait-for -S " + channel +
			" ; set-hook -u -t " + seat + " client-session-changed" + returnHook +
			" ; set-hook -u -t " + seat + " client-attached" + returnHook
		args = []string{
			"set-hook", "-t", seat, "client-session-changed" + returnHook, signal, ";",
			"set-hook", "-t", seat, "client-attached" + returnHook, signal, ";",
			"switch-client",
		}
	} else {
		signal := "wait-for -S " + channel +
			" ; set-hook -u -t " + seat + " client-session-changed" + returnHook +
			" ; set-hook -u -t " + seat + " client-attached" + returnHook +
			" ; set-hook -gu client-detached" + returnHook
		// hook_client, not client_name: a detached client is gone by the
		// time its hook runs, and client_name expands empty. A tmux before
		// 3.2 has no hook_client at all, and there any client counts, as
		// it always did.
		owner := "#{||:#{==:#{hook_client}," + client + "},#{==:#{hook_client},}}"
		guarded := `if-shell -F "` + owner + `" "` + signal + `"`
		args = []string{
			"set-hook", "-t", seat, "client-session-changed" + returnHook, guarded, ";",
			"set-hook", "-t", seat, "client-attached" + returnHook, signal, ";",
			"set-hook", "-g", "client-detached" + returnHook, guarded, ";",
			"switch-client", "-c", client,
		}
	}
	args = append(args, attach[1:]...)
	return append(args, ";", "wait-for", channel), channel
}

// switchClient is the client a switch-client from the manager would move:
// the most recently active one in home, which is the terminal the keystroke
// that asked for the attach came from. tmux picks it the same way when no
// client is named, but only while the command runs; a format expanded later
// in the same list -- the @gi_client the back key checks -- is asked again
// once that client has left home, and names whichever client is still
// there. With a phone and a desktop both on the board, the back key then
// belonged to the terminal that never moved. Empty when tmux will not say.
func (d *Driver) switchClient(socket, home string) string {
	out, err := d.output([]string{"-L", socket, "list-clients", "-t", "=" + home,
		"-F", "#{client_control_mode} #{client_activity} #{client_name}"})
	if err != nil {
		return ""
	}
	name, latest := "", int64(-1)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || fields[0] == "1" || strings.ContainsAny(fields[2], "\"' ,}#") {
			continue
		}
		at, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || at <= latest {
			continue
		}
		name, latest = fields[2], at
	}
	return name
}

func returnSeat(home string) string {
	return "=" + home + ":"
}

// returnWatchInterval is how often boundedSwitch checks that its caller is
// still alive. It bounds only how long an abandoned wait lingers, never how
// fast the operator's return is noticed: that is the tmux client's own wait.
const returnWatchInterval = "5"

// returnWatch runs the switch's tmux client in the background and waits for
// it, while a watcher releases it if the process that ran the switch, or this
// shell, goes away first. The watcher polls so the main wait does not: the
// operator's return still ends the wait the moment the hook fires. $1 to
// $4 are tmux, the socket, the channel and the home session; the client's
// arguments follow. Releasing signals the channel and disarms the return hooks
// on home, the same thing a return does, so the server keeps neither a
// waiter nor a hook. stdin goes through fd 3 because sh points a background
// job's own stdin at /dev/null before any redirection of it.
const returnWatch = `bin=$1 sock=$2 ch=$3 seat=$4
shift 4
release() {
	"$bin" -L "$sock" wait-for -S "$ch" \; \
		set-hook -u -t "$seat" "client-session-changed` + returnHook + `" \; \
		set-hook -u -t "$seat" "client-attached` + returnHook + `" \; \
		set-hook -gu "client-detached` + returnHook + `" >/dev/null 2>&1
}
exec 3<&0
"$bin" "$@" <&3 3<&- &
pid=$!
exec 3<&-
board=$PPID self=$$
(
	while kill -0 "$board" 2>/dev/null && kill -0 "$self" 2>/dev/null; do
		sleep ` + returnWatchInterval + `
	done
	release
) &
watch=$!
trap 'release; kill "$pid" "$watch" 2>/dev/null; exit 129' HUP INT TERM
wait "$pid"
status=$?
kill "$watch" 2>/dev/null
exit "$status"
`

// boundedSwitch wraps a switchCommand client so its wait cannot outlive the
// process that ran it.
//
// The client blocks on a channel only the return hooks on home signal, and
// they fire only when the operator's client comes back to home. When the
// board in home dies first -- its window killed, home renamed to a gi-left-
// leftover, the board restarted -- nothing ever comes back, and the client
// waited forever under launchd. Measured, not reasoned: one sat two days
// with its hook still armed on a gi-left- leftover. The client did not take
// the pane's hangup as a reason to exit, so the bound is a watch on the
// parent, the same check the leaked test fixtures use (adopt's programpid
// fixture), plus a trap for the hangup it does get.
func boundedSwitch(client *exec.Cmd, socket, channel, home string) *exec.Cmd {
	args := append([]string{"-c", returnWatch, "gi-return-watch",
		client.Path, socket, channel, returnSeat(home)}, client.Args[1:]...)
	cmd := exec.Command("/bin/sh", args...)
	cmd.Env = client.Env
	return cmd
}

// attachTarget is the exact session name to attach to, and for an adopted
// pane the window and pane to land on.
//
// A managed session is its own answer and has nothing to select: the manager
// made it with one window. An adopted pane has to be asked which session it
// is in, because its Target names the pane.
//
// A pane that cannot be resolved -- it closed, the server will not answer --
// returns the pane id as the session. That is deliberate: "=%3" names no
// session, so tmux refuses the attach and says so, where returning the pane
// id unprefixed would attach to its session and move the window. A refusal
// the operator can read beats a side effect they cannot undo.
func (d *Driver) attachTarget(target Target) (session, window, pane string) {
	if !strings.HasPrefix(target.Name, "%") {
		return target.Name, "", ""
	}
	out, err := d.output([]string{"-L", target.Socket, "display-message", "-p",
		"-t", target.Name, "#{session_name}\t#{window_id}"})
	if err != nil {
		return target.Name, "", ""
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "\t")
	if len(fields) != 2 || fields[0] == "" || fields[1] == "" {
		return target.Name, "", ""
	}
	return fields[0], fields[1], target.Name
}

// managerSession is the session the manager runs in, and whether that
// session is on the target's server. Pane ids are only unique within a
// server, so the server is established first, by socket path, before
// $TMUX_PANE is looked up on it; asking the target's server about a pane id
// from another server can name an unrelated pane.
//
// Anything it cannot establish -- no tmux around the manager, a server that
// will not answer -- is "not on this server": the plain attach is the common
// case and has to work.
func (d *Driver) managerSession(target Target) (string, bool) {
	pane := os.Getenv("TMUX_PANE")
	socket, _, _ := strings.Cut(os.Getenv("TMUX"), ",")
	if pane == "" || socket == "" {
		return "", false
	}
	out, err := d.output([]string{"-L", target.Socket, "display-message", "-p", "-t", pane,
		"#{socket_path}\t#{session_name}"})
	if err != nil {
		return "", false
	}
	path, name, ok := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if !ok || name == "" || !samePath(path, socket) {
		return "", false
	}
	return name, true
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func envWithoutTmux(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "TMUX=") {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

// Kill refuses an adopted session. That pane belongs to whoever opened it,
// and killing it would take work the manager never started down with it.
// The refusal stays now that KillAdopted exists, because it is what keeps
// every path that merely wants a session gone — archive, restart, whatever
// is written next — from ending somebody's agent as a side effect. Reaching
// a foreign pane has to be asked for by name.
//
// The same holds inside a managed session. A `tmux new-window` typed in one
// of its panes lands in the gi_ session, and a fan-out launcher run from a
// terminal row put eleven agents there that the board then adopted as
// foreign panes. Kill ends only the session's own window; see endOwnWindow.
func (d *Driver) Kill(id string) error {
	if err := d.refuseAdopted(id, "kill"); err != nil {
		return err
	}
	// The window goes with the session, so there is nothing to hand back --
	// but the record has to go too, or a revive under this id would find the
	// dead window already pinned and never record the new one.
	d.forgetPin(id)
	if !d.Exists(id) {
		os.Remove(d.launchScriptPath(id))
		return nil
	}
	home, err := d.ownWindow(id)
	if err != nil {
		return err
	}
	target := home
	if target == "" {
		// The trailing colon makes it a window: tmux expands no format
		// against a bare =session as a pane target.
		target = "=" + sessionName(id) + ":"
	}
	var tree []treeProc
	if home != "" {
		tree = withEscaped(id, d.windowTree(home))
	}
	err = d.endOwnWindow(id, home, target, "#{==:#{session_name},"+sessionName(id)+"}")
	os.Remove(d.launchScriptPath(id))
	if err == nil {
		reapTree(tree)
	}
	return err
}

// ownWindow is the window session id's own agent runs in: the one recorded
// when the manager created the session, and "" once that window has closed,
// because every window left is then somebody else's. A session created before
// the record existed falls back to the board adoption scan's choice: the
// window whose pane runs its launch script, or failing that the oldest one.
func (d *Driver) ownWindow(id string) (string, error) {
	out, err := d.run("list-panes", "-s", "-t", "="+sessionName(id), "-F", "#{window_id}\t#{"+homeOption+"}\t#{pane_start_command}")
	if err != nil {
		return "", err
	}
	recorded, scripted, oldest := "", "", ""
	listed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) < 3 || fields[0] == "" {
			continue
		}
		window := fields[0]
		listed[window] = true
		recorded = fields[1]
		if scripted == "" && RunsLaunchScript(fields[2], id) {
			scripted = window
		}
		if oldest == "" || WindowNumber(window) < WindowNumber(oldest) {
			oldest = window
		}
	}
	if oldest == "" && strings.TrimSpace(out) != "" {
		return "", fmt.Errorf("tmux list-panes for %s: no window in %q", sessionName(id), firstLine([]byte(out)))
	}
	switch {
	case recorded != "":
		if listed[recorded] {
			return recorded, nil
		}
		return "", nil
	case scripted != "":
		return scripted, nil
	}
	return oldest, nil
}

// WindowNumber orders tmux window ids by when the server made them,
// and puts anything that is not one last.
func WindowNumber(window string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(window, "@"))
	if err != nil {
		return int(^uint(0) >> 1)
	}
	return n
}

// endOwnWindow ends session id's home window and nothing else, when tmux finds
// condition true of target. A session holding only that window goes whole, as
// it always has. One holding more keeps the rest under a name outside the gi_
// prefix: the id is free for a revive, and the board stops reading those
// windows as part of a row that is gone. The check and the kill run as one
// tmux command, so a window opened after ownWindow listed them is never taken
// for the home, and neither is a session revived under id in between.
func (d *Driver) endOwnWindow(id, home, target, condition string) error {
	name := "=" + sessionName(id)
	rename := "rename-session -t " + name + " " + d.freeLeftoverName(id)
	if home == "" {
		_, err := d.run("if-shell", "-F", "-t", target, condition, rename)
		return err
	}
	// The session-wide kill sits at the top level, and target is never the
	// session by name: either way tmux reports the target gone after the
	// kill has succeeded.
	_, err := d.run("if-shell", "-F", "-t", target, "#{&&:"+condition+",#{==:#{session_windows},1}}",
		"kill-session -t "+name,
		`if-shell -F -t `+target+` "`+condition+`" "kill-window -t `+home+` ; `+rename+`"`)
	return err
}

// leftoverName is what a managed session is renamed to once its own window is
// gone and somebody else's are still running in it.
func leftoverName(id string) string {
	return "gi-left-" + id
}

// freeLeftoverName is leftoverName, numbered past any leftover an earlier
// kill under the same id left running: tmux refuses to rename a session onto
// a name in use.
func (d *Driver) freeLeftoverName(id string) string {
	taken := map[string]bool{}
	if out, err := d.run("list-sessions", "-F", "#{session_name}"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			taken[strings.TrimSpace(line)] = true
		}
	}
	name := leftoverName(id)
	for n := 2; taken[name]; n++ {
		name = leftoverName(id) + "-" + strconv.Itoa(n)
	}
	return name
}

// KillAdopted ends a pane the manager never started, the one operation Kill
// will not do. The two are separate methods rather than one method with a
// flag so that the dangerous act is visible where it is called: a reader of
// the call site sees that somebody else's agent is about to die.
//
// The kill is pane-scoped. An adopted target is one pane of a window that may
// hold others belonging to the same person, so kill-session here would take
// down panes the manager never even identified.
//
// The registry entry survives: the pane is gone, but the session is still
// this manager's to show, and its row now reads dead the way a killed managed
// one does. Release is what stops tracking it, and a caller that is dropping
// the session as well calls both.
func (d *Driver) KillAdopted(id string) error {
	target, adopted := d.AdoptedTarget(id)
	if !adopted {
		return fmt.Errorf("%s: not an adopted session, Kill is the way to end it", id)
	}
	if !d.Exists(id) {
		return nil
	}
	// Only this pane's own tree: the window around it is somebody else's.
	tree := d.adoptedPaneTree(id, target.Name)
	if _, err := d.runAt(id, "kill-pane", "-t", target.Name); err != nil {
		return err
	}
	reapTree(tree)
	return nil
}

// adoptedPaneTree is the process tree under one adopted pane, plus what
// escaped it, read before the pane is killed.
func (d *Driver) adoptedPaneTree(id, pane string) []treeProc {
	out, err := d.runAt(id, "display-message", "-p", "-t", pane, "#{pane_pid}")
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return nil
	}
	return withEscaped(id, processTree([]int{pid}))
}

func (d *Driver) KillAdoptedPane(id, pane, processID string) error {
	target, adopted := d.AdoptedTarget(id)
	if !adopted || target.Name != pane {
		return fmt.Errorf("%s: adopted pane identity changed", id)
	}
	pid, err := strconv.Atoi(processID)
	if err != nil || pid <= 0 {
		return fmt.Errorf("%s: invalid pane process identity", id)
	}
	tree := withEscaped(id, processTree([]int{pid}))
	_, err = d.runAt(id, "if-shell", "-F", "-t", pane, "#{==:#{pane_pid},"+processID+"}", "kill-pane -t "+pane)
	if err != nil {
		return err
	}
	if d.Exists(id) {
		return fmt.Errorf("%s: adopted pane process changed before shutdown", id)
	}
	reapTree(tree)
	return nil
}

// Exists reports whether a session's pane is up. A server that did not answer
// within forkTimeout has not said the pane is gone, and callers relaunch,
// wake or sweep a session they are told is gone, so a timeout reads as up.
func (d *Driver) Exists(id string) bool {
	target, adopted := d.AdoptedTarget(id)
	if !adopted {
		// Combined rather than silent so tmux's reason reaches the log:
		// "can't find session" is this call's ordinary no, and only the
		// reason tells it apart from a server that could not be asked.
		// has-session prints nothing else, so the output is that reason.
		_, err := d.combined(d.args("has-session", "-t", sessionName(id)))
		return err == nil || errors.Is(err, ErrTimeout)
	}
	// A pane is not a session, so has-session cannot answer for one. display
	// can, but a pane that has closed is not an error to it: tmux 3.4 prints
	// an empty line and exits 0, which would leave every adopted session
	// looking alive forever. The pane id coming back is the only proof.
	out, err := d.output(d.argsAt(id, "display-message", "-p", "-t", target.Name, "#{pane_id}"))
	if errors.Is(err, ErrTimeout) {
		return true
	}
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// CapturePane returns the visible pane content with ANSI escapes intact
// (-e), so previews keep the session's real colors. Strip before regex use.
func (d *Driver) CapturePane(id string) (string, error) {
	// Never over the pipe: see the note above CaptureScrollback. It takes
	// the direct client where it can and forks otherwise.
	return d.runAt(id, "capture-pane", "-p", "-e", "-t", d.TargetName(id))
}

// CaptureRegion returns a pane's content from start to end, where tmux numbers
// the visible screen from 0 down and history above it with negative lines. A
// scrolled view is just a shifted region.
//
// It never takes the pooled pipe, on any server, adopted pane or one the
// manager started: it goes over the direct client where it can and forks
// otherwise. It used to take the pooled pipe where a server had a client,
// and that is what the paragraph here used to say; captures came off the
// pipe when the retention the server pays for a control client's replies
// turned out to be a leak. See the note above CaptureScrollback for the
// measurement.
func (d *Driver) CaptureRegion(id string, start, end int) (string, error) {
	// Never over the pipe: see the note above CaptureScrollback.
	// runAt returns the region verbatim, which is what this caller needs --
	// ExecShape trims before it appends, dropping a region's last line
	// whenever that line is blank, and a frame short by one line is a frame
	// with the wrong rows in it. A full-pane capture can afford the trim
	// because its trailing blanks are tmux's own padding; a region's are
	// lines the operator asked to see.
	return d.runAt(id, "capture-pane", "-p", "-e", "-t", d.TargetName(id),
		"-S", strconv.Itoa(start), "-E", strconv.Itoa(end))
}

// CaptureJoinedHistory returns a pane's plain text with its last lines of
// history, wrapped lines joined (-J) so a URL the terminal folded reads whole.
func (d *Driver) CaptureJoinedHistory(id string, lines int) (string, error) {
	return d.runAt(id, "capture-pane", "-p", "-J", "-S", "-"+strconv.Itoa(lines), "-t", d.TargetName(id))
}

// capturePlain drops the escapes CapturePane keeps, which an application is
// free to write partway through a line, breaking a match on the text.
func (d *Driver) capturePlain(id string) (string, error) {
	return d.runAt(id, "capture-pane", "-p", "-t", d.TargetName(id))
}

// Resize pins a session's window to the given dimensions so its preview
// capture fills the manager's preview panel. resize-window forces
// window-size to manual, which is what keeps a detached window fixed;
// PrepareAttach flips it back to auto before a client attaches so the
// window fills the terminal instead of leaving a dotted overlay gap.
//
// Adopted panes are sized the same way, on their own server. The board is
// mostly adopted panes, and one left at whatever size its own window has
// paints a band of output across the top of a much taller panel with nothing
// under it -- the taller the terminal, the more of the panel is dead. What
// keeps the pin from being felt as a terminal resized out from under someone
// is PrepareAttach, which hands the window back to automatic sizing before a
// client attaches.
func (d *Driver) Resize(id string, width, height int) error {
	if width <= 0 || height <= 0 {
		return nil
	}
	target := d.TargetFor(id)
	if d.inOwnWindow(target) {
		return nil
	}
	// Ahead of the resize, because resize-window writes "manual" over
	// whatever the window had and a value read afterwards is the manager's
	// own. Release and exit put the recorded one back -- see pin.go.
	d.pinWindow(id, target.Socket, target.Name)
	// The size is recorded whether or not the resize runs. The resize runs
	// only while the window is the board's: a client showing the window that
	// was used more recently than the board -- a phone attached full screen,
	// a desktop typing in the agent's session -- keeps its whole terminal,
	// and the preview crops instead. Once the board is used again, the
	// recorded size no longer matching is what SettlePin reports, and the
	// next poll pass pins it.
	size := fmt.Sprintf("%dx%d", width, height)
	args := []string{"set-window-option", "-t", target.Name, previewSizeOption, size}
	resize := true
	if st, ok := d.readWindowUse(id, target.Name); ok {
		switch d.windowOwner(target, st) {
		case ownerViewer:
			resize = false
		case ownerTie:
			resize = !d.pinYielded(id)
		}
	}
	if resize {
		args = append(args, ";", "resize-window", "-t", target.Name, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
	}
	_, err := d.runAt(id, args...)
	if resize && err == nil {
		d.pinTaken(id)
	}
	return err
}

// OwnPane names the tmux pane the manager itself is drawing in, and the
// server holding it, from the environment tmux sets inside a pane. Both are
// empty when the manager is not running under tmux, which callers read as
// "there is nothing to ask tmux about".
func OwnPane() (pane, socket string) {
	pane = os.Getenv("TMUX_PANE")
	if pane == "" {
		return "", ""
	}
	// $TMUX is "<socket path>,<pid>,<session>"; the server is named by the
	// socket file, which is what -L takes.
	path, _, ok := strings.Cut(os.Getenv("TMUX"), ",")
	if !ok {
		return "", ""
	}
	return pane, filepath.Base(path)
}

// OwnSessionID is the managed session the manager is itself running inside, or
// empty when it is running anywhere else -- outside tmux, on another server, or
// in a pane no session of ours holds.
//
// The name is asked of the server rather than read from $TMUX, which carries a
// numeric session id and names the session the client attached to rather than
// the one holding this pane.
func (d *Driver) OwnSessionID() string {
	pane, socket := OwnPane()
	if pane == "" || socket != d.socket {
		return ""
	}
	out, err := d.output(d.args("display-message", "-p", "-t", pane, "#{session_name}"))
	if err != nil {
		return ""
	}
	id, _ := SessionID(strings.TrimSpace(string(out)))
	return id
}

func (d *Driver) PaneID(id string) (string, error) {
	out, err := d.runAt(id, "display-message", "-p", "-t", d.TargetFor(id).Name, "#{pane_id}")
	return strings.TrimSpace(out), err
}

// KillPane is Kill for a caller that validated one pane: the check and the
// kill run as one tmux command, so a session revived under id after pane
// was read survives, as does a process respawned in the same pane.
// The pane has to be in the session's own window as well,
// so a pane read off a window somebody else opened in it ends nothing.
func (d *Driver) KillPane(id, pane, processID string) error {
	pid, err := strconv.Atoi(processID)
	if err != nil || pid <= 0 {
		return fmt.Errorf("%s: invalid pane process identity", id)
	}
	if err := d.refuseAdopted(id, "kill"); err != nil {
		return err
	}
	d.forgetPin(id)
	if !d.Exists(id) {
		os.Remove(d.launchScriptPath(id))
		return nil
	}
	home, err := d.ownWindow(id)
	if err != nil {
		return err
	}
	if home == "" {
		return fmt.Errorf("%s: pane %s is not in this session's own window", id, pane)
	}
	// The stop path ends the same window Kill does, so it owes the same
	// reap: without it every stopped session left its detached tool calls
	// and sandbox proxies running under init.
	tree := withEscaped(id, d.windowTree(home))
	if err := d.endOwnWindow(id, home, pane,
		"#{&&:#{==:#{pane_pid},"+strconv.Itoa(pid)+"},#{&&:#{==:#{session_name},"+sessionName(id)+"},#{==:#{window_id},"+home+"}}}"); err != nil {
		return err
	}
	if d.Exists(id) {
		return fmt.Errorf("%s: pane %s process or window changed before shutdown", id, pane)
	}
	os.Remove(d.launchScriptPath(id))
	reapTree(tree)
	return nil
}

// ProbeHostSandboxExec asks the server that starts new panes. A sandboxed
// client can reach that server even when it cannot apply another sandbox.
func (d *Driver) ProbeHostSandboxExec() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const success = "gate-inbox-sandbox-exec-available"
	probe := func() ([]byte, error) {
		return d.combinedWithin(ctx, d.args("if-shell",
			"/usr/bin/sandbox-exec -p '(version 1)(allow default)' /usr/bin/true",
			"display-message -p "+success, "display-message -p gate-inbox-sandbox-exec-unavailable"))
	}
	out, err := probe()
	if err != nil {
		// if-shell needs a listening server; on a fresh socket (the first
		// spawn) none exists yet, and the connect error would read as a host
		// failure. Start one -- a no-op when already running, with
		// exit-empty off keeping a just-started server alive for the check --
		// and retry once.
		if _, serr := d.combinedWithin(ctx, d.args("start-server", ";", "set-option", "-g", "exit-empty", "off")); serr == nil {
			out, err = probe()
		}
	}
	if err != nil {
		return fmt.Errorf("checking sandbox-exec on the tmux host: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) != success {
		return errors.New("sandbox-exec cannot apply confinement on the tmux host")
	}
	return nil
}

func (d *Driver) RunOutsidePane(id, command string) error {
	_, err := d.runAt(id, "run-shell", "-b", "-t", d.TargetFor(id).Name, tmuxLiteral(command))
	return err
}

// tmuxLiteral is s spelled so that tmux, which reads a start directory and a
// run-shell command as formats, reads it back as s: each # doubled, so that
// neither a #{} format nor a #() job in a directory name or a quoted value
// is expanded or run.
func tmuxLiteral(s string) string {
	return strings.ReplaceAll(s, "#", "##")
}

// inOwnWindow reports that a target sits in the window the manager is drawing
// in. The scan adopts panes by what is running in them, and the manager is
// often started from a pane an agent already holds, or split beside one, so
// its own window can end up on its own board. resize-window sizes the whole
// window, so sizing any pane in it to the preview panel resizes the terminal
// the manager is painting and pins it at "manual": the board stops following
// its client, and an operator who attaches from a smaller terminal sees the
// top-left corner of a frame drawn for a bigger one.
//
// The exact pane is answered from the environment tmux sets inside a pane. A
// sibling pane needs the server, but Resize only runs for the one previewed
// session once a size has settled, so that is one read per resize.
func (d *Driver) inOwnWindow(target Target) bool {
	pane, socket := OwnPane()
	if pane == "" || socket != resolveSocket(target.Socket) {
		return false
	}
	if target.Name == pane {
		return true
	}
	out, err := d.combined([]string{"-L", socket,
		"display-message", "-p", "-t", target.Name, "#{window_id}", ";",
		"display-message", "-p", "-t", pane, "#{window_id}"})
	if err != nil {
		return false
	}
	ids := strings.Fields(string(out))
	return len(ids) == 2 && ids[0] == ids[1]
}

// UnpinOwnWindow hands the manager's own window back to the server's sizing
// when it was left at "manual". A pinned window keeps the size of whichever
// terminal it last had and ignores every client after it, so the board draws
// a frame larger or smaller than the terminal the operator logs back in from,
// with its cursor off-screen, and nothing the board does can fix it from
// inside. Only "manual" is undone: any other setting the operator chose is
// theirs.
func (d *Driver) UnpinOwnWindow() {
	pane, socket := OwnPane()
	if pane == "" {
		return
	}
	out, err := d.combined([]string{"-L", socket, "show-window-options", "-v", "-t", pane, "window-size"})
	if err != nil || strings.TrimSpace(string(out)) != "manual" {
		return
	}
	logging.Info("unpinning the manager's own window", "socket", socket, "pane", pane)
	d.combined([]string{"-L", socket, "set-window-option", "-u", "-t", pane, "window-size"})
}

// PrepareAttach restores automatic window sizing so the session fills the
// attaching client and tracks terminal resizes while attached. Without it,
// the manual size Resize pinned for the preview would leave the client's
// extra columns painted with tmux's out-of-bounds dotted overlay.
// "latest" needs tmux 3.1 (issue #114, Ubuntu 20.04 ships 3.0a); a server
// that rejects it gets "largest", which sizes to the single attaching
// client the same way. The rejection is the server's own verdict, so this
// stays correct when client binary and running server versions diverge.
//
// An adopted pane's window is pinned by Resize like any other, so it is
// restored like any other, on the server that holds it. Skipping it here
// would leave a person attaching to their own window stuck at the width of
// the manager's preview panel. Adoption also means the servers answering
// are no longer all one version, and the fallback verdict is remembered per
// driver rather than per server: one old server downgrades every session to
// "largest", which is the same size for the one client that is attaching.
func (d *Driver) PrepareAttach(id string) error {
	target := d.TargetName(id)
	if d.attachSizeLargest.Load() {
		_, err := d.runAt(id, "set-window-option", "-t", target, "window-size", "largest")
		return err
	}
	_, err := d.runAt(id, "set-window-option", "-t", target, "window-size", "latest")
	if err != nil && strings.Contains(err.Error(), "unknown value") {
		d.attachSizeLargest.Store(true)
		_, err = d.runAt(id, "set-window-option", "-t", target, "window-size", "largest")
	}
	return err
}

// PrepareAttachWithRestore preserves a preview pin when the attaching process
// cannot invalidate the board's geometry cache after detach.
func (d *Driver) PrepareAttachWithRestore(id string) (func(), error) {
	restore := func() {}
	out, err := d.runAt(id, "display-message", "-p", "-t", d.TargetName(id),
		"#{window_id} #{window_width} #{window_height} #{window-size} preview=#{"+previewSizeOption+"}")
	if err != nil {
		return restore, err
	}
	var window, width, height int
	var sizing, preview string
	if _, err := fmt.Sscanf(out, "@%d %d %d %s %s", &window, &width, &height, &sizing, &preview); err != nil {
		return restore, fmt.Errorf("read attach window size: %w", err)
	}
	err = d.PrepareAttach(id)
	attachSizing := "latest"
	if d.attachSizeLargest.Load() {
		attachSizing = "largest"
	}
	previewSize := fmt.Sprintf("%dx%d", width, height)
	if sizing == "manual" && preview == "preview="+previewSize {
		restore = func() {
			// The board may have released or resized this window during attach.
			_, _ = d.runAt(id, "if-shell", "-F", "-t", fmt.Sprintf("@%d", window),
				"#{&&:#{==:#{window-size},"+attachSizing+"},#{==:#{"+previewSizeOption+"},"+previewSize+"}}",
				fmt.Sprintf("resize-window -t @%d -x %d -y %d", window, width, height))
		}
	}
	return restore, err
}

// Cursor reports where the session's caret sits in its visible pane, in
// cells from the top left. A capture carries no cursor, so a caller that
// has to tell an empty prompt from a half-written line asks tmux for it.
func (d *Driver) Cursor(id string) (int, int, error) {
	out, err := d.runAt(id, "display-message", "-p", "-t", d.TargetName(id), "#{cursor_x},#{cursor_y}")
	if err != nil {
		return 0, 0, err
	}
	column, row, ok := strings.Cut(strings.TrimSpace(out), ",")
	if !ok {
		return 0, 0, fmt.Errorf("tmux reported no cursor for session %s: %q", id, out)
	}
	x, err := strconv.Atoi(column)
	if err != nil {
		return 0, 0, fmt.Errorf("tmux cursor column %q for session %s: %w", column, id, err)
	}
	y, err := strconv.Atoi(row)
	if err != nil {
		return 0, 0, fmt.Errorf("tmux cursor row %q for session %s: %w", row, id, err)
	}
	return x, y, nil
}

// SessionInputAt reports when a client attached to the session last sent
// it a keystroke, and the zero time when none has. tmux stamps
// #{session_activity} from a client's key callback and from an attach:
// pane output, send-keys and paste-buffer all leave it alone, so a recent
// value means a person at a terminal, not the agent drawing or the manager
// typing. The stamp starts out equal to #{session_created}, which is not a
// keystroke and is told apart here. One-second resolution.
//
// A poll pass no longer calls this per session: the same stamps ride back on
// its batched capture (see CaptureState). It stays because the session tools
// run outside that pass and because the capture is allowed to carry no state.
func (d *Driver) SessionInputAt(id string) (time.Time, error) {
	out, err := d.runAt(id, "display-message", "-p", "-t", d.TargetName(id), "#{session_created} #{session_activity}")
	if err != nil {
		return time.Time{}, err
	}
	created, activity, ok := strings.Cut(strings.TrimSpace(out), " ")
	if !ok {
		return time.Time{}, fmt.Errorf("tmux reported no session activity for session %s: %q", id, out)
	}
	at, err := keystrokeAt(created, activity)
	if err != nil {
		return time.Time{}, fmt.Errorf("tmux session activity for session %s: %w", id, err)
	}
	return at, nil
}

// keystrokeAt turns tmux's #{session_created} and #{session_activity} pair
// into when a client last typed into the session, or the zero time when
// none has. One reader for both routes the pair arrives by -- this command
// and the capture chain's state line -- because two copies of the
// created-equals-activity rule would be two chances to read a fresh session
// as one somebody is sitting at.
func keystrokeAt(created, activity string) (time.Time, error) {
	if created == activity {
		return time.Time{}, nil
	}
	seconds, err := strconv.ParseInt(activity, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("session activity %q: %w", activity, err)
	}
	return time.Unix(seconds, 0), nil
}

// PaneStateAt reads one format from an arbitrary pane on a named server,
// for a pane that is not a session on the board at all.
//
// The manager's own pane is the case: it needs to know whether the operator
// is currently looking at it, and its pane is not something it adopted or
// created. The read is over the pooled client for that server where there is
// one, which on the operator's own server there always is.
func (d *Driver) PaneStateAt(socket, pane, format string) (string, error) {
	command := `display-message -p -t ` + pane + ` "` + format + `"`
	if control, err := d.captures.client(d, socket); err == nil && control != nil {
		if out, cmdErr := control.Command(command); cmdErr == nil {
			return out, nil
		}
	}
	out, err := d.combined([]string{"-L", socket, "display-message", "-p", "-t", pane, format})
	if err != nil {
		return "", fmt.Errorf("tmux pane state for %s on %s: %w: %s", pane, socket, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// PaneState reads one format from a session's pane on whichever server
// holds it, over the pooled pipe where there is one and by forking where
// there is not.
func (d *Driver) PaneState(id, format string) (string, error) {
	// Quoted: tmux's own parser reads a bare { as the start of a command
	// block and swallows the argument. The exec path hands the format over
	// as one argv entry and needs no quoting; the pipe is a command line.
	if out, ok := d.pipeCommand(id, `display-message -p -t `+d.TargetName(id)+` "`+format+`"`); ok {
		return out, nil
	}
	return d.runAt(id, "display-message", "-p", "-t", d.TargetName(id), format)
}

// CapturePaneState is CapturePane and PaneState in one command list: the
// pane's text, and format expanded against the same pane straight after it.
//
// The focused pane wants both on every frame -- the text, and the caret and
// mouse claims that go with it -- and asking for them apart cost two round
// trips a frame, one over the direct client and one down the pooled control
// client, about 25 of each a second on a focused pane that keeps repainting.
// Chained, the server runs the second command as part of the same list, so
// it is one connection and no pipe traffic at all, and the state is read
// against the very text it describes rather than a moment later.
//
// format must expand to a single line: display-message prints it last, and
// the line after the capture's own last newline is what comes back as state.
// A list tmux stopped early is an error, as the capture alone would be.
func (d *Driver) CapturePaneState(id, format string) (pane, state string, err error) {
	// Never over the pipe: see the note above CaptureScrollback.
	target := d.TargetName(id)
	out, err := d.runAt(id, "capture-pane", "-p", "-e", "-t", target, ";",
		"display-message", "-p", "-t", target, format)
	if err != nil {
		return "", "", err
	}
	pane, state = splitPaneState(out)
	return pane, state, nil
}

// splitPaneState cuts CapturePaneState's output into the capture, verbatim
// with its trailing newline, and the one line display-message printed after
// it, without its own.
func splitPaneState(out string) (pane, state string) {
	body := strings.TrimSuffix(out, "\n")
	cut := strings.LastIndexByte(body, '\n')
	return out[:cut+1], body[cut+1:]
}

// paneProperty reads one format from a session's pane. list-panes accepts a
// pane id as its target but answers for every pane in that pane's window, so
// an adopted pane is asked about directly instead — otherwise a split window
// hands back a neighbour's pid or working directory.
func (d *Driver) paneProperty(id, format string) (string, error) {
	if target, adopted := d.AdoptedTarget(id); adopted {
		return d.runAt(id, "display-message", "-p", "-t", target.Name, format)
	}
	return d.run("list-panes", "-t", sessionName(id), "-F", format)
}

func (d *Driver) PanePID(id string) (int, error) {
	out, err := d.paneProperty(id, "#{pane_pid}")
	if err != nil {
		return 0, err
	}
	line := strings.TrimSpace(out)
	if line == "" {
		return 0, fmt.Errorf("no pane for session %s", id)
	}
	line = strings.SplitN(line, "\n", 2)[0]
	return strconv.Atoi(line)
}

// LivePaneDir is Exists and PaneCurrentPath in one tmux call: whether the
// session's pane is there, and the directory it sits in when tmux can say.
// The pane id coming back is the proof of life, as it is for Exists on an
// adopted pane, so a pane whose directory cannot be read is still live.
func (d *Driver) LivePaneDir(id string) (dir string, live bool) {
	out, err := d.paneProperty(id, "#{pane_id} #{pane_current_path}")
	if err != nil {
		return "", false
	}
	line := strings.TrimSuffix(strings.SplitN(out, "\n", 2)[0], "\r")
	pane, dir, _ := strings.Cut(line, " ")
	if pane == "" {
		return "", false
	}
	return dir, true
}

// PaneCurrentPath is where the session's pane sits now, which follows any
// cd the shell or the agent made since launch, unlike the directory the
// session was created in.
func (d *Driver) PaneCurrentPath(id string) (string, error) {
	out, err := d.paneProperty(id, "#{pane_current_path}")
	if err != nil {
		return "", err
	}
	// Only the line break is stripped: a trailing space is part of a
	// directory name as much as any other character.
	line := strings.TrimSuffix(strings.SplitN(out, "\n", 2)[0], "\r")
	if line == "" {
		return "", fmt.Errorf("no pane for session %s", id)
	}
	return line, nil
}

// noServer recognizes every message tmux prints when a server has no session
// to answer a listing with. Two of them are the server being down: "no server
// running on <socket>" and, on Linux since 3.4, "error connecting to
// <socket> (No such file or directory)".
//
// The third is a server that is up and empty. tmux resolves a current session
// before it runs a listing, even one like "list-panes -a" that names no
// target and wants every pane on the server, so a server holding zero
// sessions fails that resolution and prints "no current target" rather than
// the empty listing it has. A manager sits on exactly that server between its
// last session exiting and tmux's own exit-empty shutdown, and it wants the
// answer it wants from a server that is down: nothing of mine is here. Read
// as a failure instead, it failed the whole liveness pass -- scanPanes makes
// one unreadable server fatal on purpose, because calling it empty would
// report every session on it gone.
//
// It cannot mask a real not-found. A server that holds sessions names the
// target it could not find ("can't find session: gi_1e261057"); only an empty
// one answers this way.
func noServer(out string) bool {
	return strings.Contains(out, "no server running") ||
		strings.Contains(out, "error connecting to") ||
		strings.Contains(out, "no current target")
}

// PaneScan is one liveness pass. PIDs is the map Panes returns: a session
// with a pane, and its pane pid. Gone is the narrower question a caller has
// to answer before it removes anything — which adopted sessions a server
// answered for and did not name.
//
// The two are not complements. A session absent from PIDs may be gone, or may
// live on a server this pass could not read; Gone holds only the first kind.
type PaneScan struct {
	PIDs map[string]int
	// AdoptedCommands records the foreground command for adopted panes in a
	// regular poll. An adopted agent can be the pane process itself.
	AdoptedCommands map[string]string
	// Paths is where each managed session's pane sits now, as
	// PaneCurrentPath reads it, from the same listing as PIDs. A caller
	// describing every session reads it here rather than asking tmux once
	// per session. Adopted sessions are not in it, and only
	// ScanPanesWithPaths fills it: the board's poll pass scans every two
	// seconds and never reads a directory, so it does not pay for them.
	Paths map[string]string
	// AdoptedPaths is Paths for the adopted sessions whose target names a
	// pane by its id, read in the listing that found the pane. It is kept
	// apart from Paths because a list filtered by directory matches an
	// adopted row on the directory it was adopted in, never on where its
	// pane has gone since; this map is only for showing where it sits.
	//
	// A session-named target is never in it. PaneCurrentPath asks tmux for
	// that session's active pane, and the listing cannot say which pane is
	// active, so its first pane could answer for the wrong one.
	AdoptedPaths map[string]string
	// Gone is the adopted sessions whose pane is proven no longer there:
	// their server produced a pane listing, and the pane was not on it. A
	// server that could not be listed at all fails the whole scan rather
	// than quietly emptying this map, so an entry here is always evidence
	// rather than the absence of it.
	Gone map[string]bool
	// Activity is when each session's window last had output, as tmux's
	// #{window_activity} reports it: whole seconds, and the window's rather
	// than the pane's, so a pane sharing a window is credited with its
	// neighbours' output. Both errors only ever make a pane look busier than
	// it is. The poll pass reads it to leave a resting pane uncaptured while
	// nothing has been written to it (paneQuiet in internal/ui). Only ScanPanes fills it,
	// and a session tmux gave no stamp for is absent.
	Activity map[string]time.Time
}

// Panes returns every session's pane pid, which doubles as a liveness check:
// a session absent from the map has no pane to show. Managed sessions come
// back in a single tmux call; adopted ones cost one listing per foreign
// server. Absent is good enough to read a status off and not good enough to
// delete on — see ScanPanes.
func (d *Driver) Panes() (map[string]int, error) {
	scan, err := d.ScanPanes()
	return scan.PIDs, err
}

// ScanTimeout bounds one whole scan -- the managed listing and every adopted
// server's, together -- because the poll pass this runs in has to end whether
// or not tmux answers. The budget is shared rather than per-call so a board
// with adopted servers on it cannot multiply the stall by the number of them.
//
// Four seconds is the line the measured scans draw themselves. A scan takes
// 5-26ms (p50 7ms) on an idle board; the six slow passes in the rotated logs
// that scan dominated ran 0.8s, 2.0s, 2.1s and 3.1s -- a busy server, still
// answering -- and then 6.4s and 10.8s, which are the two this exists to cap.
// Above everything that answered, below both that did not, and two poll
// intervals, by which point the board is showing stale rows either way.
//
// A pass killed here does no work at all, so the budget is deliberately not
// tuned down towards the interval: a deadline that fires on a server that was
// about to answer costs a whole pass to save a fraction of one.
//
// A scan that overruns it fails. It does not come back short: see serverPanes.
const ScanTimeout = 4 * time.Second

// ScanPanes is Panes with the evidence kept: see PaneScan. A caller that only
// wants liveness wants Panes; a caller about to delete something wants this.
func (d *Driver) ScanPanes() (PaneScan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ScanTimeout)
	defer cancel()
	return d.scanPanes(ctx)
}

// ScanPanesWithPaths is ScanPanes with each pane's directory read in the
// same listing, for a caller about to report every session's. It lists each
// server once: the adopted panes on the manager's own server, by default
// the operator's own, come from the listing the managed panes do.
func (d *Driver) ScanPanesWithPaths() (PaneScan, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ScanTimeout)
	defer cancel()
	return d.scanPanesWithPaths(ctx)
}

func (d *Driver) scanPanes(ctx context.Context) (PaneScan, error) {
	// The liveness scan is the poll pass's, and the activity stamp rides on
	// it so deciding a pane is quiet costs no command of its own.
	out, err := d.listAllPanes(ctx, d.args("list-panes", "-a", "-F", "#{session_name} #{pane_pid} #{window_activity}"), "tmux list-panes")
	if err != nil {
		return PaneScan{}, err
	}
	scan := parsePaneLiveness(out)
	if err := d.adoptedPanes(ctx, scan); err != nil {
		return PaneScan{}, err
	}
	return scan, nil
}

// listAllPanes runs one whole-server pane listing. A server that is not
// running, or is running with no session, has no panes, and it answers that
// with an error that is really an empty listing (see noServer). That holds
// for the manager's own server too: a manager holding only adopted sessions
// never starts one, and failing there left every one of those sessions
// absent from the map, which reads as dead.
//
// A deadline that fired is not an answer about the server, so it is checked
// ahead of that reading: the no-server reading treats silence as "no
// sessions here", which is the reading a timeout must never get.
func (d *Driver) listAllPanes(ctx context.Context, args []string, what string) (string, error) {
	out, err := d.combinedWithin(ctx, args)
	if errors.Is(err, ErrTimeout) {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	if err != nil {
		if noServer(string(out)) {
			return "", nil
		}
		return "", fmt.Errorf("%s: %w: %s", what, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// scanPanesWithPaths reads every pane's pid and directory with one
// list-panes per server. The adopted panes on the manager's own server are
// answered from the listing of its managed ones: listing that server twice
// would cost every session list a second fork.
func (d *Driver) scanPanesWithPaths(ctx context.Context) (PaneScan, error) {
	mark := scanMark()
	out, err := d.listAllPanes(ctx, d.args("list-panes", "-a", "-F", pathListingFormat(mark)), "tmux list-panes")
	if err != nil {
		return PaneScan{}, err
	}
	own := parsePathListing(out, mark)
	scan := managedScan(own)
	scan.AdoptedPaths = map[string]string{}
	listings := map[string]paneIndex{}
	for id, target := range d.adoptedTargets() {
		index, listed := listings[target.Socket]
		if !listed {
			panes := own
			if target.Socket != d.socket {
				if panes, err = d.foreignPathListing(ctx, target.Socket); err != nil {
					return PaneScan{}, err
				}
			}
			index = indexPanes(panes)
			listings[target.Socket] = index
		}
		pane, ok := index[target.Name]
		if !ok {
			scan.Gone[id] = true
			continue
		}
		scan.PIDs[id] = pane.pid
		if pane.path != "" && paneIDPattern.MatchString(target.Name) {
			scan.AdoptedPaths[id] = pane.path
		}
	}
	return scan, nil
}

// foreignPathListing is a path listing of a server the manager does not own.
// See serverPanes for why a server that is not running is an empty listing
// rather than an error.
func (d *Driver) foreignPathListing(ctx context.Context, socket string) ([]listedPane, error) {
	mark := scanMark()
	out, err := d.listAllPanes(ctx, []string{"-L", socket, "list-panes", "-a", "-F", pathListingFormat(mark)}, "tmux list-panes on "+socket)
	if err != nil {
		return nil, err
	}
	return parsePathListing(out, mark), nil
}

// adoptedTargets copies the adoption registry, so a scan does not hold its
// lock across the tmux calls it makes.
func (d *Driver) adoptedTargets() map[string]Target {
	d.adoptedMu.RLock()
	defer d.adoptedMu.RUnlock()
	targets := make(map[string]Target, len(d.adopted))
	for id, target := range d.adopted {
		targets[id] = target
	}
	return targets
}

// parsePaneLiveness reads a listing of session names, pane pids and window
// activity stamps.
func parsePaneLiveness(out string) PaneScan {
	scan := PaneScan{PIDs: map[string]int{}, Gone: map[string]bool{}, Activity: map[string]time.Time{}, AdoptedCommands: map[string]string{}}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, rest, ok := strings.Cut(line, " ")
		if !ok || !managedName(name) {
			continue
		}
		id := strings.TrimPrefix(name, prefix)
		if _, taken := scan.PIDs[id]; taken {
			continue
		}
		pidText, activityText, _ := strings.Cut(rest, " ")
		if pid, err := strconv.Atoi(pidText); err == nil {
			scan.PIDs[id] = pid
			if at, ok := activityStamp(activityText); ok {
				scan.Activity[id] = at
			}
		}
	}
	return scan
}

// activityStamp reads a #{window_activity} value, seconds since the epoch.
// Zero or anything unparseable is no stamp, never "quiet since 1970".
func activityStamp(text string) (time.Time, bool) {
	secs, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

// scanMark is a fresh prefix for every line of one pane listing. A pane's
// directory is whatever its occupant named it, line breaks included, and
// the text after one would otherwise read as a pane line of tmux's own:
// any session's liveness and pid, written by whoever controls a directory
// name. The occupant cannot know the mark before the listing runs.
func scanMark() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:]) + " "
}

// pathListingFormat is one line of a pane listing that reads directories. A
// pane's directory is whatever its occupant named it, so the line opens with
// a mark (see scanMark). The mark also stands between the session name and
// the directory: a session name may hold a space, so no space can say where
// it ends, and nobody naming a session or a directory can know the mark.
func pathListingFormat(mark string) string {
	return mark + "#{pane_id} #{pane_pid} #{session_name} " + mark + "#{pane_current_path}"
}

// listedPane is one pane of a path listing.
type listedPane struct {
	id      string
	pid     int
	session string
	// path is empty when the listing cannot say: tmux had none, or the
	// directory ran onto lines of its own.
	path string
	// whole is a line that carried its second mark. One without it had a
	// session name broken across lines, so only its id and pid are sure.
	whole bool
}

// parsePathListing reads a listing in pathListingFormat. A line without the
// mark is the rest of the directory above, so that directory is dropped, cut
// short as it is; PaneCurrentPath still answers for the pane the way it
// always has.
func parsePathListing(out, mark string) []listedPane {
	var panes []listedPane
	last := -1
	// Only line breaks are trimmed: a trailing space on the last pane's
	// path is part of the directory name.
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		line, marked := strings.CutPrefix(line, mark)
		if !marked {
			if last >= 0 {
				panes[last].path = ""
			}
			continue
		}
		last = -1
		id, rest, _ := strings.Cut(line, " ")
		pidText, rest, _ := strings.Cut(rest, " ")
		pid, err := strconv.Atoi(pidText)
		if err != nil {
			continue
		}
		pane := listedPane{id: id, pid: pid}
		pane.session, pane.path, pane.whole = strings.Cut(rest, " "+mark)
		pane.path = strings.TrimSuffix(pane.path, "\r")
		panes = append(panes, pane)
		last = len(panes) - 1
	}
	return panes
}

// managedScan is the managed sessions of a path listing: each one's first
// pane, and that pane's directory when the listing had it whole.
func managedScan(panes []listedPane) PaneScan {
	scan := PaneScan{PIDs: map[string]int{}, Paths: map[string]string{}, Gone: map[string]bool{}}
	for _, pane := range panes {
		// The manager names its sessions gi_<id>, which holds no space, so a
		// name with one is somebody else's that happens to start gi_.
		if !pane.whole || strings.Contains(pane.session, " ") || !managedName(pane.session) {
			continue
		}
		id := strings.TrimPrefix(pane.session, prefix)
		if _, taken := scan.PIDs[id]; taken {
			continue
		}
		scan.PIDs[id] = pane.pid
		if pane.path != "" {
			scan.Paths[id] = pane.path
		}
	}
	return scan
}

// paneIndex finds an adopted Target's pane in one server's path listing. A
// Target may name a pane id or a session, so both are keys. A session
// answers with its first pane, matching what list-panes -F gives a managed
// session, and a pane id is never shadowed by a session of the same name.
type paneIndex map[string]listedPane

func indexPanes(panes []listedPane) paneIndex {
	index := make(paneIndex, 2*len(panes))
	for _, pane := range panes {
		index[pane.id] = pane
		if _, taken := index[pane.session]; !taken {
			index[pane.session] = pane
		}
	}
	return index
}

// adoptedPanes adds the adopted sessions to the liveness map. They carry no
// gi_ name and mostly sit on another server, so the listing above cannot see
// them at all — and a session missing from that map reads as dead. A pane
// that has since closed is absent from the pids and named in Gone, which is
// the pair of answers wanted.
//
// A listing that fails fails the scan. Reporting it as an empty server would
// make every session on it look gone, and something downstream deletes rows
// on that word.
func (d *Driver) adoptedPanes(ctx context.Context, scan PaneScan) error {
	byServer := map[string]map[string]serverPane{}
	for id, target := range d.adoptedTargets() {
		live, listed := byServer[target.Socket]
		if !listed {
			var err error
			live, err = d.serverPanes(ctx, target.Socket)
			if err != nil {
				return err
			}
			byServer[target.Socket] = live
		}
		if pane, ok := live[target.Name]; ok {
			scan.PIDs[id] = pane.pid
			if scan.AdoptedCommands != nil {
				scan.AdoptedCommands[id] = pane.command
			}
			if !pane.activity.IsZero() && scan.Activity != nil {
				scan.Activity[id] = pane.activity
			}
			continue
		}
		scan.Gone[id] = true
	}
	return nil
}

// serverPanes maps every pane id, and every session name, on one server to a
// pane pid. Both are indexed because a Target may name either.
//
// A server that is not running answers with no panes rather than an error,
// and that is a finding, not a shrug: a pane cannot outlive the server it
// lives on. Holding a row open for one would be worse than dropping it, since
// pane ids restart at %0 on a fresh server and the row would then address
// somebody else's pane.
//
// That reading is exactly why the deadline is checked before it. A killed
// tmux prints nothing, and nothing is not "no server running" -- read as one,
// every adopted session on the socket would land in Gone and be deleted on a
// pass that never reached the server at all.
func (d *Driver) serverPanes(ctx context.Context, socket string) (map[string]serverPane, error) {
	out, err := d.listAllPanes(ctx, []string{"-L", socket, "list-panes", "-a", "-F", "#{pane_id} #{pane_pid} #{window_activity} #{pane_current_command} #{session_name}"}, "tmux list-panes on "+socket)
	if err != nil {
		return nil, err
	}
	return parseServerPanes(out), nil
}

// serverPane is one line of a foreign server's pane listing.
type serverPane struct {
	pid      int
	activity time.Time
	command  string
}

// parseServerPanes reads "pane_id pane_pid window_activity pane_current_command session_name"
// lines. The session name goes last because it is the one field that may
// hold a space.
func parseServerPanes(out string) map[string]serverPane {
	live := map[string]serverPane{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.SplitN(line, " ", 5)
		if len(fields) < 5 {
			continue
		}
		pid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		pane := serverPane{pid: pid, command: fields[3]}
		pane.activity, _ = activityStamp(fields[2])
		live[fields[0]] = pane
		// A session-named target answers with its first pane, matching what
		// list-panes -F gives a managed session.
		if _, taken := live[fields[4]]; !taken {
			live[fields[4]] = pane
		}
	}
	return live
}

// SessionOfPane names the managed session a tmux pane belongs to, for a
// caller that knows which pane it sits in but not which session it is.
// A terminal the manager opens carries no launch command, so it gets no
// launch script and the session id never reaches its environment; the
// pane it runs in still says which session tmux filed it under.
//
// tmuxEnv is the caller's $TMUX, socket,server_pid,session_id. A pane on any
// other server belongs to some other tmux, not to this manager, and answers
// empty. The socket alone cannot tell servers apart: it keeps its path across
// a restart while pane ids start again at %0, so an environment inherited from
// a previous server would name whichever session owns that id now. The pid
// is what differs.
func (d *Driver) SessionOfPane(tmuxEnv, paneID string) (string, error) {
	// tmux resolves a target it cannot parse to the current session and
	// exits 0, which would answer for a session this pane is not in.
	if !paneIDPattern.MatchString(paneID) {
		return "", nil
	}
	socket, pid, ok := socketAndPid(tmuxEnv)
	if !ok {
		return "", nil
	}
	out, err := d.run("display-message", "-p", "-t", paneID, "#{socket_path} #{pid} #{session_name}")
	if err != nil {
		return "", err
	}
	serverSocket, serverPid, name := splitPaneInfo(strings.TrimRight(out, "\n"))
	if resolvedSocket(socket) != resolvedSocket(serverSocket) || pid != serverPid {
		return "", nil
	}
	id, _ := SessionID(name)
	return id, nil
}

// PaneServerStarted reports when this driver's server started, and false
// unless paneID is on it and it is the server tmuxEnv names. Like
// SessionOfPane it compares the resolved socket path, since two servers in
// different socket directories can share a name, and the pid, since one
// restarted at the same path reuses pane ids. A server that does not answer
// within ScanTimeout is no answer, so a CLI command asking falls back rather
// than hanging behind a busy tmux.
func (d *Driver) PaneServerStarted(tmuxEnv, paneID string) (time.Time, bool) {
	if !paneIDPattern.MatchString(paneID) {
		return time.Time{}, false
	}
	socket, pid, ok := socketAndPid(tmuxEnv)
	if !ok {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), ScanTimeout)
	defer cancel()
	out, err := d.combinedWithin(ctx, d.args("display-message", "-p", "-t", paneID, "#{start_time} #{socket_path} #{pid}"))
	if err != nil {
		return time.Time{}, false
	}
	rest, serverPid, _ := cutLast(strings.TrimRight(string(out), "\n"), " ")
	started, serverSocket, _ := strings.Cut(rest, " ")
	if resolvedSocket(socket) != resolvedSocket(serverSocket) || pid != serverPid {
		return time.Time{}, false
	}
	secs, err := strconv.ParseInt(started, 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

var paneIDPattern = regexp.MustCompile(`^%[0-9]+$`)

// SessionOfProcess names the managed session whose pane process is pid or
// one of its ancestors. It serves a process that inherited neither $TMUX nor
// $TMUX_PANE, such as an MCP server a CLI starts with a scrubbed environment.
func (d *Driver) SessionOfProcess(pid int) (string, error) {
	out, err := d.run("list-panes", "-a", "-F", "#{pane_pid} #{session_name}")
	if err != nil {
		return "", err
	}
	sessions := map[int]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		panePID, name, _ := strings.Cut(line, " ")
		id, managed := SessionID(name)
		if pid, err := strconv.Atoi(panePID); err == nil && managed {
			sessions[pid] = id
		}
	}
	parents, err := processParents()
	if err != nil {
		return "", err
	}
	// The step bound stops a parent loop, which a racing ps snapshot can
	// produce when a pid is reused mid-listing.
	for steps := 0; pid > 1 && steps <= len(parents); steps++ {
		if name, ok := sessions[pid]; ok {
			return name, nil
		}
		pid = parents[pid]
	}
	return "", nil
}

func processParents() (map[int]int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	parents := map[int]int{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr == nil && ppidErr == nil {
			parents[pid] = ppid
		}
	}
	return parents, nil
}

// socketAndPid reads $TMUX from the right, since the socket path is the one
// field free to contain a comma.
func socketAndPid(tmuxEnv string) (socket, pid string, ok bool) {
	rest, _, found := cutLast(tmuxEnv, ",")
	if !found {
		return "", "", false
	}
	socket, pid, found = cutLast(rest, ",")
	return socket, pid, found && socket != "" && pid != ""
}

// splitPaneInfo reads the name and the pid off the end, so a socket path
// with spaces in it stays whole. An unknown pane leaves the name empty.
func splitPaneInfo(out string) (socket, pid, name string) {
	rest, name, _ := cutLast(out, " ")
	socket, pid, _ = cutLast(rest, " ")
	return socket, pid, name
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// resolvedSocket puts two socket paths in the same terms before they are
// compared: macOS reports /private/tmp where the other side says /tmp, and
// a temporary directory is routinely a symlink on either platform.
func resolvedSocket(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
