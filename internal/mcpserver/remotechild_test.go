package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
}

func (f *fakeRemoteCommands) PlanRemoteSpawn(string, sessioncmd.CreateSessionOptions) (sessioncmd.RemoteSpawn, error) {
	f.planned++
	return f.plan, nil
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
	for _, tc := range []struct {
		args createSessionArgs
		want string
	}{
		{createSessionArgs{}, ""},
		{createSessionArgs{Model: "opus", Name: "child"}, ""},
		{createSessionArgs{Account: "work"}, "it names an account"},
		{createSessionArgs{Provider: "other"}, "it names a provider"},
		{createSessionArgs{Nest: &detached}, "it is detached"},
		{createSessionArgs{SkipPermissions: &skip}, "it sets skip_permissions"},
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
		wantErr  string
	}{
		{"auto without worker support", createSessionArgs{}, plain, ""},
		{"local", createSessionArgs{Host: "local"}, remote, ""},
		{"explicit without worker support", createSessionArgs{Host: "worker"}, plain, "this server cannot launch on workers"},
		{"auto with no launch hosts", createSessionArgs{}, remote, ""},
		{"auto named", createSessionArgs{Host: " auto "}, remote, ""},
		{"explicit with no grant", createSessionArgs{Host: "worker"}, remote, `host "worker" holds no launch grant`},
		{"explicit with an account", createSessionArgs{Host: "worker", Account: "work"}, remote, "it names an account, which only this machine applies; omit host"},
		{"auto with an account", createSessionArgs{Account: "work"}, remote, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spawn, err := placeSpawn(dir, "f00d", tc.args, tc.sessions)
			if spawn != nil {
				t.Fatalf("placeSpawn chose %s", spawn.name)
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
