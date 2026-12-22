package sessioncmd

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/git"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tmuxtest"
)

var updateListGolden = flag.Bool("update-list-golden", false, "rewrite testdata/list.golden from what list reports now")

// listFixture is a board with every kind of row a list reports on: managed
// panes on the board's own server, panes adopted from that server and from a
// second one, a session-named adopted target, targets whose pane or whole
// server is gone, archived, dead, hibernating and terminal rows, and the
// fields a row carries beside them.
type listFixture struct {
	sessions  *Sessions
	configDir string
	driver    *tmux.Driver
	store     *store.Store
	own       string
	other     string
	root      string
	dirs      map[string]string
	ownPane   string
	otherPane string
}

const (
	goldCaller   = "c0000001"
	goldMoved    = "c0000002"
	goldSpace    = "c0000003"
	goldDead     = "c0000004"
	goldArchived = "c0000005"
	goldOwnAdopt = "c0000006"
	goldFarPane  = "c0000007"
	goldFarNamed = "c0000008"
	goldFarGone  = "c0000009"
	goldNoServer = "c0000010"
	goldTerminal = "c0000011"
	goldHibernal = "c0000012"
	goldDetached = "c0000013"
)

func newListFixture(t *testing.T) *listFixture {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	f := &listFixture{configDir: tmuxtest.ScratchDir(t), dirs: map[string]string{}}
	if err := os.WriteFile(filepath.Join(f.configDir, "config.toml"), []byte(sessionConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	f.own = tmuxtest.Socket(t, "lgold")
	f.other = tmuxtest.Socket(t, "lgoldx")
	driver, err := tmux.NewWithSocket(f.own)
	if err != nil {
		t.Fatal(err)
	}
	f.driver = driver
	t.Cleanup(driver.CloseCaptureClients)
	st, err := store.Open(filepath.Join(f.configDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	f.store = st
	t.Cleanup(func() { st.Close() })
	f.sessions = newSessions(f.configDir, MCPVocabulary(), func(string) (*tmux.Driver, error) { return driver, nil }, git.New)

	// Resolved, because tmux reports a pane's directory with symlinks
	// resolved: on macOS the temp directory sits behind /var or /tmp, which
	// link into /private, and a directory filter naming the link would match
	// no pane that cd'd there.
	f.root = t.TempDir()
	if resolved, err := filepath.EvalSymlinks(f.root); err == nil {
		f.root = resolved
	}
	for _, name := range []string{"a", "b", "with space", "d", "e", "f", "g", "h"} {
		dir := filepath.Join(f.root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		f.dirs[name] = dir
	}
	if err := st.CreateGroup("backend", f.dirs["a"]); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateGroup("zeta", ""); err != nil {
		t.Fatal(err)
	}

	// Panes this board started, on its own server.
	for id, dir := range map[string]string{goldCaller: "a", goldMoved: "a", goldSpace: "with space", goldTerminal: "h"} {
		if err := driver.Create(id, f.dirs[dir], "sh", nil, 80, 24); err != nil {
			t.Fatalf("create pane %s: %v", id, err)
		}
	}
	// Panes the board adopted: one on its own server beside its sessions,
	// two on another server, one of them named by its session.
	f.ownPane = foreignPaneIn(t, f.own, "ownforeign", f.dirs["e"])
	f.otherPane = foreignPaneIn(t, f.other, "farpane", f.dirs["f"])
	foreignPaneIn(t, f.other, "farnamed", f.dirs["g"])
	noServer := tmuxtest.Socket(t, "lgoldn")

	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	rows := []store.Session{
		{ID: goldCaller, Name: "caller", Tool: "echoer", Cwd: f.dirs["a"], Group: "backend", Status: status.Idle, CreatedAt: at(0),
			AgentSessionID: "conv-caller", Model: "m-one", Account: "acct", Provider: "prov", FallbackFrom: "prov-old",
			SkipPermissions: true, ChildrenSkipPermissions: true, Role: "manager", AgentLaunchedAt: at(5)},
		{ID: goldMoved, Name: "moved", Tool: "stoppable", Cwd: f.dirs["a"], Group: "backend", Status: status.Working, CreatedAt: at(1),
			ParentID: goldCaller, SpawnedBy: goldCaller, LaunchPrompt: strings.Repeat("a long launch prompt ", 2000),
			PendingInputs: []string{"queued one", "queued two"}},
		{ID: goldSpace, Name: "spaced", Tool: "echoer", Cwd: f.dirs["with space"], Status: status.Waiting, CreatedAt: at(2), ParentID: goldCaller},
		{ID: goldDead, Name: "dead", Tool: "echoer", Cwd: f.dirs["d"], Group: "zeta", Status: status.Dead, CreatedAt: at(3), ReplacedBy: goldMoved},
		{ID: goldArchived, Name: "filed", Tool: "echoer", Cwd: f.dirs["d"], Group: "zeta", Status: status.Finished, CreatedAt: at(4),
			ParentID: goldCaller, LaunchPrompt: strings.Repeat("archived prompt ", 4000)},
		{ID: goldOwnAdopt, Name: "adopted-own", Tool: "stoppable", Cwd: f.dirs["d"], Status: status.Idle, CreatedAt: at(5),
			TmuxSocket: f.own, TmuxPaneID: f.ownPane},
		{ID: goldFarPane, Name: "adopted-far", Tool: "stoppable", Cwd: f.dirs["d"], Group: "zeta", Status: status.Working, CreatedAt: at(6),
			TmuxSocket: f.other, TmuxPaneID: f.otherPane, ParentID: goldCaller},
		{ID: goldFarNamed, Name: "adopted-named", Tool: "stoppable", Cwd: f.dirs["d"], Group: "zeta", Status: status.Idle, CreatedAt: at(7),
			TmuxSocket: f.other, TmuxPaneID: "farnamed"},
		{ID: goldFarGone, Name: "adopted-gone", Tool: "stoppable", Cwd: f.dirs["d"], Status: status.Idle, CreatedAt: at(8),
			TmuxSocket: f.other, TmuxPaneID: "%9999"},
		{ID: goldNoServer, Name: "adopted-noserver", Tool: "stoppable", Cwd: f.dirs["d"], Status: status.Idle, CreatedAt: at(9),
			TmuxSocket: noServer, TmuxPaneID: "%1"},
		{ID: goldTerminal, Name: "shell", Tool: "terminal", Cwd: f.dirs["h"], Status: status.Idle, CreatedAt: at(10), ParentID: goldCaller},
		{ID: goldHibernal, Name: "resting", Tool: "echoer", Cwd: f.dirs["d"], Status: status.Dead, CreatedAt: at(11)},
		{ID: goldDetached, Name: "detached", Tool: "echoer", Cwd: f.dirs["d"], Status: status.Dead, CreatedAt: at(12), SpawnedBy: goldCaller},
	}
	for _, row := range rows {
		if err := st.CreateSession(row); err != nil {
			t.Fatalf("create row %s: %v", row.ID, err)
		}
	}
	if err := st.SetArchived(goldArchived, true); err != nil {
		t.Fatal(err)
	}
	if err := st.AddHibernated([]string{goldHibernal}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMuted(goldDead, true); err != nil {
		t.Fatal(err)
	}
	for id, dir := range map[string]string{goldCaller: "a", goldMoved: "a", goldSpace: "with space"} {
		waitPanePath(t, f.own, "gi_"+id, f.dirs[dir])
	}
	waitPanePath(t, f.own, f.ownPane, f.dirs["e"])
	waitPanePath(t, f.other, f.otherPane, f.dirs["f"])
	waitPanePath(t, f.other, "farnamed", f.dirs["g"])
	return f
}

// foreignPaneIn starts a shell outside the board, as an operator's own
// session is, and returns its pane id.
func foreignPaneIn(t *testing.T, socket, name, dir string) string {
	t.Helper()
	if out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", name, "-c", dir, "-x", "80", "-y", "24", "sh").CombinedOutput(); err != nil {
		t.Fatalf("new-session %s on %s: %v: %s", name, socket, err, out)
	}
	out, err := exec.Command("tmux", "-L", socket, "list-panes", "-t", name, "-F", "#{pane_id}").Output()
	if err != nil {
		t.Fatalf("list-panes %s: %v", name, err)
	}
	return strings.TrimSpace(string(out))
}

// moveTo has a pane's shell change directory and waits until tmux reports it.
func moveTo(t *testing.T, socket, target, dir string) {
	t.Helper()
	if out, err := exec.Command("tmux", "-L", socket, "send-keys", "-t", target, "cd '"+dir+"'", "Enter").CombinedOutput(); err != nil {
		t.Fatalf("send-keys cd to %s: %v: %s", target, err, out)
	}
	waitPanePath(t, socket, target, dir)
}

func waitPanePath(t *testing.T, socket, target, dir string) {
	t.Helper()
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	got := ""
	for time.Now().Before(deadline) {
		out, err := exec.Command("tmux", "-L", socket, "display-message", "-p", "-t", target, "#{pane_current_path}").Output()
		if got = strings.TrimSuffix(string(out), "\n"); err == nil && got == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pane %s on %s sits in %q, want %q", target, socket, got, want)
}

// render is a list as text with every field a caller can read, the ones the
// tools' JSON leaves out included, and the fixture's temp root and the
// clock-dependent stamps replaced so the text is the same on every run.
func (f *listFixture) render(t *testing.T, name string, list SessionList, err error) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "== %s ==\n", name)
	if err != nil {
		fmt.Fprintf(&b, "error: %v\n", err)
		return b.String()
	}
	fmt.Fprintf(&b, "matched=%d returned=%d truncated=%v cursor=%q\n", list.Matched, list.Returned, list.Truncated, list.Cursor)
	for _, sess := range list.Sessions {
		v := reflect.ValueOf(sess)
		ty := v.Type()
		for i := range ty.NumField() {
			field, value := ty.Field(i), v.Field(i)
			if !field.IsExported() {
				continue
			}
			var text string
			switch x := value.Interface().(type) {
			case time.Time:
				text = ""
				if !x.IsZero() {
					text = x.UTC().Format(time.RFC3339Nano)
				}
				if field.Name == "ArchivedAt" && !x.IsZero() {
					text = "set"
				}
			case string:
				if field.Name == "MutedUntil" && x != "" {
					if parsed, err := time.Parse(time.RFC3339, x); err == nil {
						x = parsed.UTC().Format(time.RFC3339)
					}
				}
				text = fmt.Sprintf("%q", x)
			default:
				text = fmt.Sprintf("%#v", x)
			}
			fmt.Fprintf(&b, "  %s=%s", field.Name, text)
		}
		b.WriteString("\n")
	}
	return strings.ReplaceAll(b.String(), f.root, "$ROOT")
}

// boardSessions is a Sessions with no board listing kept yet, so a board
// read in the golden text does not depend on how old the last one was.
func (f *listFixture) boardSessions() *Sessions {
	driver := f.driver
	return newSessions(f.configDir, MCPVocabulary(), func(string) (*tmux.Driver, error) { return driver, nil }, git.New)
}

// What every list reports -- which rows, in what order, with which fields
// and which directories -- is pinned in testdata/list.golden. Work on what a
// list costs must leave it byte for byte the same.
func TestListOutputIsPinned(t *testing.T) {
	f := newListFixture(t)
	var out strings.Builder
	add := func(name string, list SessionList, err error) { out.WriteString(f.render(t, name, list, err)) }
	list := func(name string, opts ListOptions) SessionList {
		got, err := f.sessions.List(goldCaller, opts)
		add(name, got, err)
		return got
	}
	board := func(name string, s *Sessions, opts ListOptions) {
		got, err := s.BoardList(opts)
		add(name, got, err)
	}

	list("default", ListOptions{})
	list("archived too", ListOptions{IncludeArchived: true, Limit: MaxSessionLimit})
	list("terminals too", ListOptions{IncludeTerminals: true})
	first := list("page one", ListOptions{Limit: 3})
	list("page two", ListOptions{Limit: 3, After: first.Cursor})
	list("own children", ListOptions{Parent: SelfParent})
	children := list("own children page one", ListOptions{Parent: SelfParent, Limit: 2, IncludeArchived: true})
	list("own children page two", ListOptions{Parent: SelfParent, Limit: 2, IncludeArchived: true, After: children.Cursor})
	list("dead and hibernating", ListOptions{Status: []string{status.Dead, status.Hibernating}})
	list("by archived id", ListOptions{ID: goldArchived})
	list("by conversation id", ListOptions{ID: "conv-caller"})
	list("by name", ListOptions{Name: "adopted-far"})
	list("by launch directory", ListOptions{Directory: f.dirs["d"]})
	list("by pane directory", ListOptions{Directory: f.dirs["with space"]})
	list("by adopted pane directory", ListOptions{Directory: f.dirs["f"]})
	fresh := f.boardSessions()
	board("board", fresh, ListOptions{Limit: MaxSessionLimit})
	board("board again on the kept listing", fresh, ListOptions{Limit: MaxSessionLimit})
	board("board with everything", f.boardSessions(), ListOptions{Limit: MaxSessionLimit, IncludeArchived: true, IncludeTerminals: true})

	// Each pane's directory follows a cd: managed, adopted beside them, and
	// adopted on the other server, by pane and by session name.
	moveTo(t, f.own, "gi_"+goldMoved, f.dirs["b"])
	moveTo(t, f.own, f.ownPane, f.dirs["b"])
	moveTo(t, f.other, f.otherPane, f.dirs["with space"])
	moveTo(t, f.other, "farnamed", f.dirs["e"])
	list("after cd", ListOptions{})
	list("after cd by new directory", ListOptions{Directory: f.dirs["b"]})
	board("board after cd", f.boardSessions(), ListOptions{Limit: MaxSessionLimit})

	// A pane that exits between lists: the managed one and the adopted one.
	for _, kill := range [][]string{
		{"-L", f.own, "kill-session", "-t", "gi_" + goldSpace},
		{"-L", f.other, "kill-pane", "-t", f.otherPane},
	} {
		if out, err := exec.Command("tmux", kill...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v: %s", kill, err, out)
		}
	}
	list("after exits", ListOptions{})
	board("board after exits", f.boardSessions(), ListOptions{Limit: MaxSessionLimit})

	golden := filepath.Join("testdata", "list.golden")
	if *updateListGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read %s (run with -update-list-golden on the code to pin): %v", golden, err)
	}
	if got := out.String(); got != string(want) {
		t.Errorf("list output changed from %s:\n%s", golden, lineDiff(string(want), got))
	}
}

// lineDiff is the lines of want and got that differ, in order.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := range max(len(w), len(g)) {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			fmt.Fprintf(&b, "line %d\n- %s\n+ %s\n", i+1, wl, gl)
		}
	}
	return b.String()
}
