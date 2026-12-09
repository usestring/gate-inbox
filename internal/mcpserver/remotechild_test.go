package mcpserver

import (
	"context"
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
