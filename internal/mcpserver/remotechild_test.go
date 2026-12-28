package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// fakeRemoteCommands is a board that can file sessions on workers.
type fakeRemoteCommands struct {
	*fakeSessionCommands
	plan     sessioncmd.RemoteSpawn
	planned  int
	children []store.RemoteChild
	settled  []time.Time
	// confirmErr refuses every launch confirmation; confirmed and released
	// count the confirmations given and handed back.
	confirmErr          error
	confirmed, released int
}

func (f *fakeRemoteCommands) PlanRemoteSpawn(string, sessioncmd.CreateSessionOptions) (sessioncmd.RemoteSpawn, error) {
	f.planned++
	return f.plan, nil
}

func (f *fakeRemoteCommands) ConfirmRemoteLaunch(string, sessioncmd.CreateSessionOptions) (func(), error) {
	if f.confirmErr != nil {
		return func() {}, f.confirmErr
	}
	f.confirmed++
	return func() { f.released++ }, nil
}

func (f *fakeRemoteCommands) RecordRemoteChild(child store.RemoteChild) error {
	f.children = append(f.children, child)
	return nil
}

func (f *fakeRemoteCommands) RemoteChildren(string) ([]store.RemoteChild, error) {
	return f.children, nil
}

func (f *fakeRemoteCommands) SettleRemoteChild(_ store.RemoteChild, at time.Time) error {
	f.settled = append(f.settled, at)
	return nil
}

func TestSpawnLocalReasonNamesWhatOnlyThisBoardGives(t *testing.T) {
	detached, skip := false, true
	tracked, untracked := "fixer", ""
	for _, tc := range []struct {
		args createSessionArgs
		want string
	}{
		{createSessionArgs{}, ""},
		{createSessionArgs{Model: "opus", Name: "child"}, ""},
		{createSessionArgs{Account: "work"}, "it names an account"},
		{createSessionArgs{Provider: "other"}, ""},
		{createSessionArgs{Provider: " none "}, "it names provider none"},
		{createSessionArgs{Nest: &detached}, "it is detached"},
		{createSessionArgs{SkipPermissions: &skip}, "it sets skip_permissions"},
		{createSessionArgs{TrackUsageAs: &tracked}, "its usage is tracked"},
		{createSessionArgs{TrackUsageAs: &untracked}, ""},
	} {
		if got := spawnLocalReason(tc.args); got != tc.want {
			t.Errorf("spawnLocalReason(%+v) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestStartsInRepo(t *testing.T) {
	for _, tc := range []struct {
		asked, callerDir, repo string
		want                   bool
	}{
		{"", "/src/app", "", false},
		{"/src/app", "", "/src/app/", true},
		{"/src/app/web", "", "/src/app", false},
		{"/src/other", "/src/app", "/src/app", false},
		{"", "/src/app/web", "/src/app", true},
		{"", "/src/app", "/src/app", true},
		{"", "/src/application", "/src/app", false},
		{"", "/src", "/src/app", false},
		{"", "", "/src/app", false},
	} {
		if got := startsInRepo(tc.asked, tc.callerDir, tc.repo); got != tc.want {
			t.Errorf("startsInRepo(%q, %q, %q) = %v, want %v", tc.asked, tc.callerDir, tc.repo, got, tc.want)
		}
	}
}

func TestUnsettledDropsChildrenPastTheGrace(t *testing.T) {
	now := time.Now()
	kept := unsettled([]store.RemoteChild{
		{SessionID: "live"},
		{SessionID: "recent", SettledAt: now.Add(-time.Minute)},
		{SessionID: "old", SettledAt: now.Add(-remoteSettledGrace - time.Second)},
	}, now)
	if len(kept) != 2 || kept[0].SessionID != "live" || kept[1].SessionID != "recent" {
		t.Fatalf("unsettled = %+v", kept)
	}
}

func TestPlaceSpawnKeepsAutoHereAndRefusesAnExplicitHost(t *testing.T) {
	dir := t.TempDir()
	plain := &fakeSessionCommands{}
	remote := &fakeRemoteCommands{fakeSessionCommands: plain}
	for _, tc := range []struct {
		name     string
		args     createSessionArgs
		sessions sessionCommands
		// wantBecause is why auto kept the spawn here; an explicit host or
		// local gives none.
		wantBecause, wantErr string
	}{
		{"auto without worker support", createSessionArgs{}, plain, "this server cannot launch on workers", ""},
		{"local", createSessionArgs{Host: "local"}, remote, "", ""},
		{"explicit without worker support", createSessionArgs{Host: "worker"}, plain, "", "this server cannot launch on workers"},
		{"auto with no launch hosts", createSessionArgs{}, remote, "no worker holds a launch grant", ""},
		{"auto named", createSessionArgs{Host: " auto "}, remote, "no worker holds a launch grant", ""},
		{"explicit with no grant", createSessionArgs{Host: "worker"}, remote, "", `host "worker" holds no launch grant`},
		{"explicit with an account", createSessionArgs{Host: "worker", Account: "work"}, remote, "", "it names an account, which only this machine applies; omit host"},
		{"auto with an account", createSessionArgs{Account: "work"}, remote, "it names an account, which only this machine applies", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spawn, because, err := placeSpawn(dir, "f00d", tc.args, tc.sessions)
			if spawn != nil {
				t.Fatalf("placeSpawn chose %s", spawn.name)
			}
			if because != tc.wantBecause {
				t.Fatalf("placeSpawn because = %q, want %q", because, tc.wantBecause)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("placeSpawn error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("placeSpawn error = %v, want %q", err, tc.wantErr)
			}
		})
	}
	if remote.planned != 0 {
		t.Fatalf("planned %d spawns with no launch host to place them on", remote.planned)
	}
}

func TestRemoteChildFindsOnlyTheCallersWorkerSessions(t *testing.T) {
	remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{},
		children: []store.RemoteChild{{ParentID: "f00d", Host: "worker", SessionID: "beef"}}}
	if child, ok := remoteChild(remote, "f00d", " beef "); !ok || child.Host != "worker" {
		t.Fatalf("remoteChild = %+v, %v", child, ok)
	}
	if _, ok := remoteChild(remote, "f00d", "abcd"); ok {
		t.Fatal("a session this board runs was taken for a worker's")
	}
	if _, ok := remoteChild(&fakeSessionCommands{}, "f00d", "beef"); ok {
		t.Fatal("a board that files no worker sessions found one")
	}
}

func TestWaitRemoteLeavesLocalWaitsToTheBoard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	receipt := int64(7)
	none := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}}
	if _, handled, err := waitRemote(ctx, dir, "f00d", waitSessionArgs{Children: true}, nil, none); handled || err != nil {
		t.Fatalf("children wait with no worker children: handled %v, %v", handled, err)
	}
	some := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{},
		children: []store.RemoteChild{{ParentID: "f00d", Host: "worker", SessionID: "beef"}}}
	if _, handled, err := waitRemote(ctx, dir, "f00d", waitSessionArgs{MessageID: &receipt}, nil, some); handled || err != nil {
		t.Fatalf("receipt wait: handled %v, %v", handled, err)
	}
	if _, handled, err := waitRemote(ctx, dir, "f00d", waitSessionArgs{}, []string{"abcd"}, some); handled || err != nil {
		t.Fatalf("wait on a session here: handled %v, %v", handled, err)
	}
	if _, handled, err := waitRemote(ctx, dir, "f00d", waitSessionArgs{Children: true}, []string{"beef"}, some); !handled || err == nil {
		t.Fatalf("children and ids together: handled %v, %v", handled, err)
	}
}

func TestRemoteRowsListOnlyTheCallersOwnChildren(t *testing.T) {
	remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{},
		children: []store.RemoteChild{{ParentID: "f00d", Host: "worker", SessionID: "beef"}}}
	for _, args := range []listSessionsArgs{{}, {Parent: "cafe"}, {Parent: "me", After: "abcd"}} {
		if rows, notice := remoteRows(t.TempDir(), "f00d", args, remote); rows != nil || notice != "" {
			t.Fatalf("remoteRows(%+v) = %+v, %q", args, rows, notice)
		}
	}
}

func TestSettleWritesOnlyWhenTheSettleTimeChanges(t *testing.T) {
	remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}}
	child := &store.RemoteChild{SessionID: "beef"}
	settle(remote, child, sessioncmd.Session{Status: status.Working, Running: true})
	if len(remote.settled) != 0 {
		t.Fatalf("an unsettled child was written: %v", remote.settled)
	}
	settle(remote, child, sessioncmd.Session{Status: status.Finished})
	first := child.SettledAt
	if len(remote.settled) != 1 || first.IsZero() {
		t.Fatalf("finish not recorded: %v, %v", remote.settled, first)
	}
	settle(remote, child, sessioncmd.Session{Status: status.Dead})
	if len(remote.settled) != 1 || !child.SettledAt.Equal(first) {
		t.Fatalf("a settled child was written again: %v", remote.settled)
	}
	settle(remote, child, sessioncmd.Session{Status: status.Working, Running: true})
	if len(remote.settled) != 2 || !remote.settled[1].IsZero() || !child.SettledAt.IsZero() {
		t.Fatalf("a child that moved again kept its settle time: %v", remote.settled)
	}
}

// fakeWorker is a config directory holding a launch grant for host
// "worker", whose ssh is a script answering every request with the reply
// set last, or failing with the refusal set last. requests reads back
// each request's SSH arguments and stdin.
type fakeWorker struct {
	configDir, reply, refusal, log string
}

func newFakeWorker(t *testing.T) *fakeWorker {
	t.Helper()
	w := &fakeWorker{configDir: t.TempDir()}
	tokenDir := filepath.Join(w.configDir, "channel-keys", "remote-launch")
	bin := t.TempDir()
	w.reply, w.refusal, w.log = filepath.Join(bin, "reply"), filepath.Join(bin, "refusal"), filepath.Join(bin, "log")
	script := `#!/bin/sh
printf '%s ' "$@" >> "$TEST_SSH_LOG"
cat >> "$TEST_SSH_LOG"
echo >> "$TEST_SSH_LOG"
if [ -s "$TEST_SSH_REFUSAL" ]; then cat "$TEST_SSH_REFUSAL" >&2; exit 1; fi
cat "$TEST_SSH_REPLY"
`
	for _, err := range []error{
		os.MkdirAll(tokenDir, 0o700),
		os.WriteFile(filepath.Join(tokenDir, "worker-token"), []byte(strings.Repeat("02", 32)+"\n"), 0o600),
		os.WriteFile(filepath.Join(w.configDir, "config.toml"), []byte("[hosts.worker]\nssh = \"worker\"\nlaunch_token_file = \"worker-token\"\n"), 0o644),
		os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_SSH_LOG", w.log)
	t.Setenv("TEST_SSH_REPLY", w.reply)
	t.Setenv("TEST_SSH_REFUSAL", w.refusal)
	return w
}

func (w *fakeWorker) answer(t *testing.T, reply, refusal string) {
	t.Helper()
	for path, body := range map[string]string{w.reply: reply, w.refusal: refusal, w.log: ""} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (w *fakeWorker) requests(t *testing.T) string {
	t.Helper()
	log, err := os.ReadFile(w.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(log)
}

// TestKillAndArchiveReachAChildOnItsWorker is kill_session and
// archive_session on a session a worker launched for the caller: each goes
// to the worker as the caller, an id this board knows stays here, and an
// archive drops the child from the caller's list at once.
func TestKillAndArchiveReachAChildOnItsWorker(t *testing.T) {
	worker := newFakeWorker(t)
	local := &fakeSessionCommands{created: sessioncmd.Session{ID: "cafe", Name: "local-one"}}
	remote := &fakeRemoteCommands{fakeSessionCommands: local, children: []store.RemoteChild{
		{ParentID: "abc123", Host: "worker", SessionID: "beef", Name: "devbox-probe", SettledAt: time.Now().Add(-time.Minute)},
	}}
	session := connectServer(t, newServer(worker.configDir, "abc123", "test", &fakeTerminalCommands{}, remote))

	worker.answer(t, `{"id":"beef","name":"devbox-probe","status":"dead"}`, "")
	text, isError := callText(t, session, "kill_session", map[string]any{"session_id": "beef"})
	sent := worker.requests(t)
	if isError || !strings.Contains(text, "on worker worker: killed") || local.killedID != "" {
		t.Fatalf("kill_session = %q, isError=%v, killed here %q", text, isError, local.killedID)
	}
	for _, want := range []string{"child-kill", `"session":"beef"`, `"parent":"abc123"`} {
		if !strings.Contains(sent, want) {
			t.Fatalf("kill request lacks %s: %s", want, sent)
		}
	}
	if len(remote.settled) != 0 {
		t.Fatalf("a kill settled the child: %v", remote.settled)
	}

	worker.answer(t, "", "only the session that launched beef can archive it from the controller")
	if text, isError := callText(t, session, "archive_session", map[string]any{"session_id": "beef"}); !isError ||
		!strings.Contains(text, "worker worker: only the session that launched") || len(remote.settled) != 0 {
		t.Fatalf("refused archive_session = %q, isError=%v, settled %v", text, isError, remote.settled)
	}

	worker.answer(t, "", "")
	if text, isError := callText(t, session, "archive_session", map[string]any{"session_id": "beef", "archived": false}); !isError ||
		!strings.Contains(text, "only that board can restore it") || worker.requests(t) != "" || local.archivedID != "" {
		t.Fatalf("restore of a worker's child = %q, isError=%v", text, isError)
	}

	worker.answer(t, `{"id":"beef","name":"devbox-probe","status":"dead","archived":true}`, "")
	text, isError = callText(t, session, "archive_session", map[string]any{"session_id": "beef"})
	if isError || !strings.Contains(text, "on worker worker: archived") || !strings.Contains(worker.requests(t), "child-archive") || local.archivedID != "" {
		t.Fatalf("archive_session = %q, isError=%v, archived here %q", text, isError, local.archivedID)
	}
	// A settle keeps its first date, so the earlier one is cleared before
	// the grace is dated over.
	if len(remote.settled) != 2 || !remote.settled[0].IsZero() {
		t.Fatalf("settles = %v", remote.settled)
	}
	remote.children[0].SettledAt = remote.settled[1]
	if left := unsettled(remote.children, time.Now()); len(left) != 0 {
		t.Fatalf("the archived child stayed in the children list: %+v", left)
	}

	if _, isError := callText(t, session, "kill_session", map[string]any{"session_id": "cafe"}); isError || local.killedID != "cafe" {
		t.Fatalf("a session here was not killed here: %q", local.killedID)
	}
}

// TestRemoteRowsFindAChildByIDOrNameWithoutParentMe is list_sessions
// looking a worker's child up as it would one here: by id however long
// ago it settled, asking only its worker, and by name while it is listed.
func TestRemoteRowsFindAChildByIDOrNameWithoutParentMe(t *testing.T) {
	worker := newFakeWorker(t)
	remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}, children: []store.RemoteChild{
		{ParentID: "f00d", Host: "worker", SessionID: "beef", Name: "devbox-probe"},
		{ParentID: "f00d", Host: "gone", SessionID: "dead", Name: "old-probe", SettledAt: time.Now().Add(-time.Hour)},
	}}
	worker.answer(t, `{"sessions":[{"id":"beef","name":"devbox-probe","running":true,"status":"idle"}],"matched":1}`, "")
	for _, args := range []listSessionsArgs{{Name: "devbox-probe"}, {ID: "beef"}, {Parent: "me", Name: "devbox-probe"}} {
		rows, notice := remoteRows(worker.configDir, "f00d", args, remote)
		if len(rows) != 1 || rows[0].ID != "beef" || rows[0].Host != "worker" || rows[0].Status != status.Idle || notice != "" {
			t.Fatalf("remoteRows(%+v) = %+v, %q", args, rows, notice)
		}
	}

	worker.answer(t, "", "")
	if rows, notice := remoteRows(worker.configDir, "f00d", listSessionsArgs{ID: "cafe"}, remote); rows != nil || notice != "" || worker.requests(t) != "" {
		t.Fatalf("lookup of an id no worker holds = %+v, %q, asked %q", rows, notice, worker.requests(t))
	}
	// A name is matched on the worker's row, which a rename there changes,
	// so the listed children are asked for; one settled long ago is not.
	worker.answer(t, `{"sessions":[{"id":"beef","name":"devbox-probe","running":true,"status":"idle"}],"matched":1}`, "")
	rows, notice := remoteRows(worker.configDir, "f00d", listSessionsArgs{Name: "old-probe"}, remote)
	if rows != nil || notice != "" || strings.Contains(worker.requests(t), `"dead"`) {
		t.Fatalf("lookup of a settled child by name = %+v, %q, asked %q", rows, notice, worker.requests(t))
	}
	// Host "gone" has no grant here, so a lookup of its child by id names
	// that worker as unanswered rather than finding nothing.
	if rows, notice := remoteRows(worker.configDir, "f00d", listSessionsArgs{ID: "dead"}, remote); rows != nil || !strings.Contains(notice, "Worker gone") {
		t.Fatalf("lookup of a settled child by id = %+v, %q", rows, notice)
	}
}

// workerOptions is a worker's launch options for claude, less busy than
// the saturated plan placeSpawn's tests run with; providers is its
// providers field, or "" for a worker too old to list any.
func workerOptions(providers string) string {
	options := `{"directory":"/work","tools":["claude"],"live_agents":1,"cpu_percent":10,"steering":true`
	if providers != "" {
		options += `,"providers":` + providers
	}
	return options + "}"
}

// withAutoPlacement sets the board's Auto placement experiment in dir to
// value, as the operator does in Settings, and returns dir.
func withAutoPlacement(t *testing.T, dir, value string) string {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSetting(store.AutoPlacementSetting, value); err != nil {
		t.Fatal(err)
	}
	return dir
}

// While the Auto placement experiment is off — its default — an auto spawn
// starts here without planning the spawn or asking a worker anything, even
// when a worker is less busy. Naming the worker explicitly still launches
// there.
func TestPlaceSpawnAutoStaysHereWhileAutoPlacementIsOff(t *testing.T) {
	worker := newFakeWorker(t)
	withAutoPlacement(t, worker.configDir, "off")
	repo := t.TempDir()
	cfg := fmt.Sprintf("[hosts.worker]\nssh = \"worker\"\nlaunch_token_file = \"worker-token\"\nrepo = %q\n", repo)
	if err := os.WriteFile(filepath.Join(worker.configDir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}, plan: sessioncmd.RemoteSpawn{
		Tool: "claude", CallerDirectory: repo, LiveAgents: 9, LiveKnown: true, CPUPercent: 97, CPUKnown: true,
	}}

	worker.answer(t, workerOptions(""), "")
	spawn, because, err := placeSpawn(worker.configDir, "f00d", createSessionArgs{}, remote)
	if err != nil || spawn != nil || !strings.Contains(because, "auto placement on a worker is off") {
		t.Fatalf("auto placeSpawn while off = spawn %+v, because %q, err %v", spawn, because, err)
	}
	if remote.planned != 0 {
		t.Fatalf("planned %d spawns while automatic placement is off", remote.planned)
	}
	if sent := worker.requests(t); sent != "" {
		t.Fatalf("a worker was asked anything while automatic placement is off: %s", sent)
	}

	worker.answer(t, workerOptions(""), "")
	spawn, _, err = placeSpawn(worker.configDir, "f00d", createSessionArgs{Host: "worker"}, remote)
	if err != nil || spawn == nil || spawn.name != "worker" {
		t.Fatalf("explicit placeSpawn while off = spawn %+v, err %v; want the worker", spawn, err)
	}
}

// A spawn naming a provider goes only to a worker that offers it for the
// CLI: auto passes over one that does not and says why, and a named host
// that does not is an error. One naming none, on a caller's provider, takes
// that provider there when the worker offers it.
func TestPlaceSpawnRoutesAProviderOnlyToAWorkerThatOffersIt(t *testing.T) {
	worker := newFakeWorker(t)
	withAutoPlacement(t, worker.configDir, "on")
	repo := t.TempDir()
	cfg := fmt.Sprintf("[hosts.worker]\nssh = \"worker\"\nlaunch_token_file = \"worker-token\"\nrepo = %q\n", repo)
	if err := os.WriteFile(filepath.Join(worker.configDir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	offers := `{"claude":["proxy"]}`
	for _, tc := range []struct {
		name      string
		args      createSessionArgs
		inherited string
		options   string
		// wantHost is the worker chosen, or "" for here.
		wantHost, wantProvider, wantModel string
		wantBecause, wantErr              string
	}{
		{name: "auto, offered", args: createSessionArgs{Provider: "proxy", Model: "claude-opus-5-5"}, options: offers,
			wantHost: "worker", wantProvider: "proxy", wantModel: "claude-opus-5-5", wantBecause: "worker is less busy"},
		{name: "auto, not offered", args: createSessionArgs{Provider: "other"}, options: offers,
			wantBecause: "no worker could take it (here: cpu 97% (saturated), 9 live agents; worker: cpu 10%, 1 live agents, does not offer provider other for claude)"},
		{name: "auto, a worker too old to list providers", args: createSessionArgs{Provider: "proxy"},
			wantBecause: "does not offer provider proxy for claude"},
		{name: "named host, offered", args: createSessionArgs{Host: "worker", Provider: "proxy"}, options: offers,
			wantHost: "worker", wantProvider: "proxy"},
		{name: "named host, not offered", args: createSessionArgs{Host: "worker", Provider: "other"}, options: offers,
			wantErr: "host worker cannot take this session: it does not offer provider other for claude"},
		{name: "named host, provider none", args: createSessionArgs{Host: "worker", Provider: "none"}, options: offers,
			wantErr: "it names provider none, which only this machine applies"},
		{name: "inherited, offered", inherited: "proxy", options: offers,
			wantHost: "worker", wantProvider: "proxy", wantModel: "claude-sonnet-5-5", wantBecause: "worker is less busy"},
		{name: "inherited, a model named", args: createSessionArgs{Model: "opus"}, inherited: "proxy", options: offers,
			wantHost: "worker", wantModel: "opus", wantBecause: "worker is less busy"},
		{name: "inherited, not offered", inherited: "elsewhere", options: offers,
			wantHost: "worker", wantBecause: "; it does not offer this session's provider elsewhere for claude, so the child runs on its default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each row answers as a different worker; forget the last
			// row's remembered load so this row's answer is asked.
			placement.Invalidate("worker")
			worker.answer(t, workerOptions(tc.options), "")
			remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}, plan: sessioncmd.RemoteSpawn{
				Tool: "claude", CallerDirectory: repo, LiveAgents: 9, LiveKnown: true, CPUPercent: 97, CPUKnown: true,
			}}
			if tc.inherited != "" {
				remote.plan.Provider, remote.plan.Model = tc.inherited, "claude-sonnet-5-5"
			}
			spawn, because, err := placeSpawn(worker.configDir, "f00d", tc.args, remote)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("placeSpawn error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("placeSpawn error = %v", err)
			}
			host := ""
			if spawn != nil {
				host = spawn.name
				if spawn.provider != tc.wantProvider || spawn.model != tc.wantModel {
					t.Fatalf("spawn names provider %q model %q, want %q %q", spawn.provider, spawn.model, tc.wantProvider, tc.wantModel)
				}
			}
			if host != tc.wantHost || !strings.Contains(because, tc.wantBecause) {
				t.Fatalf("placeSpawn = host %q because %q; want host %q because %q", host, because, tc.wantHost, tc.wantBecause)
			}
		})
	}
}

// The launch names the provider only when there is one: an older worker
// refuses the whole request over a field it does not know.
func TestLaunchRemoteNamesTheProviderOnlyWhenItHasOne(t *testing.T) {
	worker := newFakeWorker(t)
	host := config.Host{SSH: "worker", LaunchTokenFile: "worker-token"}
	for _, tc := range []struct {
		provider, want, refused string
	}{
		{"proxy", `"provider":"proxy"`, ""},
		{"", "", `"provider"`},
	} {
		worker.answer(t, `{"id":"beef","name":"probe","status":"starting","running":true}`, "")
		sessions := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}}
		spawn := &remoteSpawn{name: "worker", host: host, plan: sessioncmd.RemoteSpawn{Tool: "claude"}, provider: tc.provider, model: "claude-opus-5-5"}
		created, _, err := launchRemote(worker.configDir, "f00d", "brief", createSessionArgs{}, spawn, sessions)
		if err != nil || created.Provider != tc.provider || created.Model != "claude-opus-5-5" {
			t.Fatalf("launchRemote = %+v, %v", created, err)
		}
		sent := worker.requests(t)
		if !strings.Contains(sent, `"model":"claude-opus-5-5"`) || !strings.Contains(sent, tc.want) ||
			(tc.refused != "" && strings.Contains(sent, tc.refused)) {
			t.Fatalf("launch request for provider %q: %s", tc.provider, sent)
		}
	}
}

// A worker's board asks nothing before it launches, so this board's launch
// gate must answer first: a refusal there never reaches the worker.
func TestLaunchRemoteConfirmsHereBeforeTheWorker(t *testing.T) {
	refused := errors.New("launching a new session needs your user's confirmation")
	sessions := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}, confirmErr: refused}
	spawn := &remoteSpawn{name: "worker", host: config.Host{SSH: "worker.invalid", LaunchTokenFile: "../escape"}}
	_, fallback, err := launchRemote(t.TempDir(), "f00d", "brief", createSessionArgs{}, spawn, sessions)
	if !errors.Is(err, refused) || fallback {
		t.Fatalf("launchRemote = fallback %v, err %v; want the gate's refusal", fallback, err)
	}
}

// A worker that refuses outright started nothing, so the confirmation goes
// back for the spawn here to spend.
func TestLaunchRemoteReleasesTheConfirmationWhenTheWorkerRefuses(t *testing.T) {
	sessions := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}}
	spawn := &remoteSpawn{name: "worker", host: config.Host{SSH: "worker.invalid", LaunchTokenFile: "../escape"}}
	_, fallback, err := launchRemote(t.TempDir(), "f00d", "brief", createSessionArgs{}, spawn, sessions)
	if err == nil || !fallback {
		t.Fatalf("launchRemote = fallback %v, err %v; want a refusal to fall back on", fallback, err)
	}
	if sessions.confirmed != 1 || sessions.released != 1 {
		t.Fatalf("confirmed %d, released %d; want the one confirmation handed back", sessions.confirmed, sessions.released)
	}
}

// create_session's structured result keeps the session's own fields at the
// top level and adds where it was placed.
func TestCreatedSessionNamesItsPlacement(t *testing.T) {
	raw, err := json.Marshal(createdSession{
		Session: sessioncmd.Session{ID: "abcd1234", Name: "probe"}, Placed: hostLocal, PlacedBecause: "no worker holds a launch grant",
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "abcd1234" || got["placed"] != "local" || got["placed_because"] != "no worker holds a launch grant" {
		t.Fatalf("created session JSON = %s", raw)
	}
}

// Each worker's part of the reason says what it read, or why it could not
// take the spawn.
func TestPlacementReadingWordsEachWorker(t *testing.T) {
	read := placementReading{
		names: []string{"a", "b", "c"},
		loads: []placement.Load{
			{Name: "a", LiveAgents: 19, Steering: true, CPUPercent: 74.6, CPUKnown: true},
			{},
			{Name: "c", LiveAgents: 2},
		},
		errs: []error{nil, errors.New("SSH launch options timed out"), nil},
	}
	want := []string{
		"a: cpu 75%, 19 live agents",
		"b: SSH launch options timed out",
		"c: cpu unknown, 2 live agents, too old to steer",
	}
	if got := read.workers(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("workers() = %q, want %q", got, want)
	}
}

// A child a worker started on the CLI's own login carries the worker's
// note into create_session's text and structured warning; a worker that
// sends none, as an older one does, leaves both out.
func TestCreateSessionOnAWorkerReportsItsFallbackWarning(t *testing.T) {
	const warning = "account CAROL3 is unavailable: its secret version is disabled; launched on the CLI's own login"
	worker := newFakeWorker(t)
	for _, want := range []string{warning, ""} {
		// One reply answers both the load probe and the launch.
		reply := `{"id":"beef1234","name":"probe","status":"starting","running":true,` +
			`"directory":"/srv/checkout","tools":["claude"],"live_agents":0,"steering":true`
		if want != "" {
			reply += `,"warning":"` + want + `"`
		}
		worker.answer(t, reply+"}", "")
		remote := &fakeRemoteCommands{fakeSessionCommands: &fakeSessionCommands{}, plan: sessioncmd.RemoteSpawn{Tool: "claude"}}
		session := connectServer(t, newServer(worker.configDir, "abc123", "test", &fakeTerminalCommands{}, remote))
		result := callTool(t, session, "create_session", map[string]any{"name": "probe", "tool": "claude", "prompt": "go", "host": "worker"})
		text := result.Content[0].(*mcp.TextContent).Text
		structured, ok := result.StructuredContent.(map[string]any)
		if result.IsError || !ok || structured["id"] != "beef1234" || structured["placed"] != "worker" {
			t.Fatalf("create_session on the worker = %q, %#v", text, result.StructuredContent)
		}
		got, has := structured["warning"]
		if want == "" {
			if has || strings.Contains(text, "own login") {
				t.Fatalf("a worker that sent no warning reported %q / %q", got, text)
			}
			continue
		}
		if got != want || !strings.Contains(text, "("+want+")") {
			t.Fatalf("warning = %v, text = %q; want %q in both", got, text, want)
		}
	}
}
